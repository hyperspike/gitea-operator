/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controller

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/robfig/cron/v3"

	corev1 "k8s.io/api/core/v1"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	clocktesting "k8s.io/utils/clock/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	hyperv1 "hyperspike.io/forge-operator/api/v1"
)

func TestBackupBucketName(t *testing.T) {
	g := &hyperv1.Forge{ObjectMeta: metav1.ObjectMeta{
		Name: "git", Namespace: "forge", UID: "0b9c4c6e-8f6e-4f0e-9a51-6a3f0c1d2e3f",
	}}
	if got, want := backupBucketName(g), "forge-operator-backup-git-forge-0b9c4c6e8f6e"; got != want {
		t.Errorf("backupBucketName = %q, want %q", got, want)
	}
	g.Name = strings.Repeat("long", 12) + ".dotted"
	got := backupBucketName(g)
	if len(got) > 63 || !bucketNameRE.MatchString(got) || strings.Contains(got, ".") {
		t.Errorf("backupBucketName = %q, not a valid S3 and GCS bucket name", got)
	}
	g.UID = "ffffffff-8f6e-4f0e-9a51-6a3f0c1d2e3f"
	if backupBucketName(g) == got {
		t.Error("a Gitea recreated with the same name got the old instance's backup bucket")
	}
}

func TestLatestRun(t *testing.T) {
	daily, err := cron.ParseStandard("0 3 * * *")
	if err != nil {
		t.Fatal(err)
	}
	at := func(s string) time.Time {
		v, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	for name, tc := range map[string]struct {
		sched     cron.Schedule
		last, now string
		want      string
	}{
		"not due yet":              {daily, "2026-12-02T03:00:00Z", "2026-12-02T12:00:00Z", ""},
		"due":                      {daily, "2026-12-02T03:00:00Z", "2026-12-03T03:00:30Z", "2026-12-03T03:00:00Z"},
		"missed runs":              {daily, "2026-11-28T03:00:00Z", "2026-12-03T04:00:00Z", "2026-12-03T03:00:00Z"},
		"first run":                {daily, "2026-12-02T12:00:00Z", "2026-12-03T05:00:00Z", "2026-12-03T03:00:00Z"},
		"far behind, every minute": {cron.Every(time.Minute), "2026-12-01T00:00:00Z", "2026-12-02T00:00:30Z", "2026-12-02T00:00:00Z"},
	} {
		t.Run(name, func(t *testing.T) {
			got := latestRun(tc.sched, at(tc.last), at(tc.now))
			if tc.want == "" {
				if !got.IsZero() {
					t.Errorf("latestRun = %v, want none", got)
				}
				return
			}
			if !got.Equal(at(tc.want)) {
				t.Errorf("latestRun = %v, want %s", got, tc.want)
			}
		})
	}
}

// backupGiteaSeq names each spec's Gitea uniquely.
var backupGiteaSeq atomic.Int32

var _ = Describe("Gitea backups", func() {
	ctx := context.Background()

	var (
		name  string
		mock  *mockObjectClient
		r     *ForgeReconciler
		clock *clocktesting.FakePassiveClock
	)

	newGitea := func(backup *hyperv1.GiteaBackupSpec) *hyperv1.Forge {
		GinkgoHelper()
		g := &hyperv1.Forge{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: DEFAULT},
			Spec: hyperv1.ForgeSpec{
				Ingress:       hyperv1.IngressSpec{Host: "backup.example.com"},
				ObjectStorage: &hyperv1.ObjectSpec{Type: S3, Region: "us-east-2"},
				Backup:        backup,
			},
		}
		Expect(k8sClient.Create(ctx, g)).To(Succeed())
		sa := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: DEFAULT}}
		Expect(k8sClient.Create(ctx, sa)).To(Succeed())
		DeferCleanup(func() {
			fetched := &hyperv1.Forge{}
			if k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: DEFAULT}, fetched) == nil {
				controllerutil.RemoveFinalizer(fetched, objectFinalizer)
				_ = k8sClient.Update(ctx, fetched)
				_ = k8sClient.Delete(ctx, fetched)
			}
			_ = k8sClient.Delete(ctx, sa)
			_ = k8sClient.Delete(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name + "-object", Namespace: DEFAULT}})
		})
		return g
	}

	getSa := func() *corev1.ServiceAccount {
		GinkgoHelper()
		sa := &corev1.ServiceAccount{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: DEFAULT}, sa)).To(Succeed())
		return sa
	}

	// backupsOf lists the Gitea's Backups, removing each one's finalizer at
	// the end of the spec so envtest can delete it.
	backupsOf := func() []hyperv1.Backup {
		GinkgoHelper()
		list := &hyperv1.BackupList{}
		Expect(k8sClient.List(ctx, list, client.InNamespace(DEFAULT), client.MatchingLabels{backupInstanceLabel: name})).To(Succeed())
		return list.Items
	}

	newBackup := func(backupName string, scheduled bool, phase hyperv1.BackupPhase) {
		GinkgoHelper()
		b := &hyperv1.Backup{
			ObjectMeta: metav1.ObjectMeta{
				Name: backupName, Namespace: DEFAULT,
				Labels:     map[string]string{backupInstanceLabel: name},
				Finalizers: []string{backupFinalizer},
			},
			Spec: hyperv1.BackupSpec{Instance: hyperv1.InstanceType{Name: name}},
		}
		if scheduled {
			b.Labels[backupScheduledLabel] = "true"
		}
		Expect(k8sClient.Create(ctx, b)).To(Succeed())
		b.Status.Phase = phase
		if phase == hyperv1.BackupCompleted {
			b.Status.CompletedAt = &metav1.Time{Time: time.Now()}
		}
		Expect(k8sClient.Status().Update(ctx, b)).To(Succeed())
	}

	AfterEach(func() {
		list := &hyperv1.BackupList{}
		Expect(k8sClient.List(ctx, list, client.InNamespace(DEFAULT))).To(Succeed())
		for i := range list.Items {
			b := &list.Items[i]
			controllerutil.RemoveFinalizer(b, backupFinalizer)
			_ = k8sClient.Update(ctx, b)
			_ = k8sClient.Delete(ctx, b)
		}
	})

	BeforeEach(func() {
		name = fmt.Sprintf("backup-%d", backupGiteaSeq.Add(1))
		mock = newMockObjectClient("aws")
		clock = clocktesting.NewFakePassiveClock(time.Now())
		r = &ForgeReconciler{
			Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: events.NewFakeRecorder(50),
			NewObjectClient: mock.factory, Clock: clock,
		}
		unsetEnv("AWS_REGION")
	})

	It("creates the backup bucket and grants Gitea's user it once", func() {
		g := newGitea(&hyperv1.GiteaBackupSpec{})
		_, err := r.upsertObject(ctx, g)
		Expect(err).NotTo(HaveOccurred())

		bucket := backupBucketName(g)
		user := objectUserName(g)
		Expect(mock.recorded()).To(ContainElements("CreateBucket "+bucket, "GrantBackup "+user+" "+bucket))
		Expect(getSa().Annotations).To(HaveKeyWithValue(backupBucketAnnotation, bucket))
		Expect(g.Status.Backup).NotTo(BeNil())
		Expect(g.Status.Backup.Bucket).To(Equal(bucket))

		mock.calls = nil
		_, err = r.upsertObject(ctx, g)
		Expect(err).NotTo(HaveOccurred())
		Expect(mock.recorded()).NotTo(ContainElement(HavePrefix("GrantBackup")), "an unchanged grant costs no cloud calls")
		Expect(mock.recorded()).NotTo(ContainElement(HavePrefix("CreateBucket " + bucket)))
	})

	It("grants the role with workload identity, and leaves a role the user supplied to them", func() {
		g := newGitea(&hyperv1.GiteaBackupSpec{})
		g.Spec.ObjectStorage.Credentials = credentialsIRSA
		Expect(k8sClient.Update(ctx, g)).To(Succeed())
		Expect(r.upsertBackupStorage(ctx, g, mock, nil)).To(Succeed())
		Expect(mock.recorded()).To(ContainElement("GrantBackup " + objectUserName(g) + " " + backupBucketName(g)))

		mock.calls = nil
		g.Spec.ObjectStorage.RoleARN = "arn:aws:iam::123456789012:role/mine"
		Expect(k8sClient.Update(ctx, g)).To(Succeed())
		Expect(r.upsertBackupStorage(ctx, g, mock, []string{backupBucketName(g)})).To(Succeed())
		Expect(mock.recorded()).NotTo(ContainElement(HavePrefix("GrantBackup")))
		var recorded []string
		for ch := r.Recorder.(*events.FakeRecorder).Events; len(ch) > 0; {
			recorded = append(recorded, <-ch)
		}
		Expect(recorded).To(ContainElement(ContainSubstring("Grant role arn:aws:iam::123456789012:role/mine")))
	})

	It("revokes the grant but keeps the bucket when backups are turned off", func() {
		g := newGitea(&hyperv1.GiteaBackupSpec{})
		_, err := r.upsertObject(ctx, g)
		Expect(err).NotTo(HaveOccurred())
		bucket := backupBucketName(g)

		mock.calls = nil
		g.Spec.Backup = nil
		_, err = r.upsertObject(ctx, g)
		Expect(err).NotTo(HaveOccurred())
		Expect(mock.recorded()).To(ContainElement("RevokeBackup " + objectUserName(g) + " " + bucket))
		Expect(mock.recorded()).NotTo(ContainElement("DeleteBucket " + bucket))
		Expect(getSa().Annotations).NotTo(HaveKey(backupBucketAnnotation))
	})

	It("revokes the grant, keeping the backup bucket, when the Gitea is deleted", func() {
		g := newGitea(&hyperv1.GiteaBackupSpec{})
		_, err := r.upsertObject(ctx, g)
		Expect(err).NotTo(HaveOccurred())
		bucket := backupBucketName(g)

		mock.calls = nil
		Expect(r.deleteObject(ctx, g)).To(Succeed())
		calls := mock.recorded()
		Expect(calls).To(ContainElement("RevokeBackup " + objectUserName(g) + " " + bucket))
		Expect(calls).To(ContainElement("DeleteBucket " + objectBucketName(g)))
		Expect(calls).NotTo(ContainElement("DeleteBucket " + bucket))
	})

	It("creates the scheduled Backup once when it's due", func() {
		g := newGitea(&hyperv1.GiteaBackupSpec{Schedule: "0 3 * * *", Keep: 7})
		g.Status.Backup = &hyperv1.GiteaBackupStatus{Bucket: backupBucketName(g)}
		Expect(k8sClient.Status().Update(ctx, g)).To(Succeed())

		created := g.CreationTimestamp.UTC()
		due := time.Date(created.Year(), created.Month(), created.Day()+1, 3, 0, 0, 0, time.UTC)
		clock.SetTime(due.Add(90 * time.Second))
		requeue, err := r.scheduleBackups(ctx, g)
		Expect(err).NotTo(HaveOccurred())
		Expect(requeue).To(BeNumerically("~", 24*time.Hour-90*time.Second, time.Second))

		backups := backupsOf()
		Expect(backups).To(HaveLen(1))
		Expect(backups[0].Name).To(Equal(name + "-" + due.Format("20060102-1504")))
		Expect(backups[0].Labels).To(HaveKeyWithValue(backupScheduledLabel, "true"))
		Expect(backups[0].OwnerReferences).To(BeEmpty(), "deleting the Gitea mustn't delete its backups")
		Expect(g.Status.Backup.LastScheduleTime.Time).To(BeTemporally("==", due))

		_, err = r.scheduleBackups(ctx, g)
		Expect(err).NotTo(HaveOccurred())
		Expect(backupsOf()).To(HaveLen(1))
	})

	It("doesn't schedule while suspended, and reports a bad schedule", func() {
		g := newGitea(&hyperv1.GiteaBackupSpec{Schedule: "0 3 * * *", Suspend: true})
		g.Status.Backup = &hyperv1.GiteaBackupStatus{Bucket: backupBucketName(g)}
		Expect(k8sClient.Status().Update(ctx, g)).To(Succeed())
		clock.SetTime(time.Now().Add(48 * time.Hour))
		_, err := r.scheduleBackups(ctx, g)
		Expect(err).NotTo(HaveOccurred())
		Expect(backupsOf()).To(BeEmpty())

		g.Spec.Backup.Schedule = "every night"
		_, err = r.scheduleBackups(ctx, g)
		Expect(err).NotTo(HaveOccurred())
		cond := apimeta.FindStatusCondition(g.Status.Conditions, conditionBackupScheduled)
		Expect(cond).NotTo(BeNil())
		Expect(cond.Status).To(Equal(metav1.ConditionFalse))
		Expect(cond.Reason).To(Equal("InvalidSchedule"))
	})

	It("keeps the newest scheduled Backups and every manual one", func() {
		g := newGitea(&hyperv1.GiteaBackupSpec{Keep: 2})
		g.Status.Backup = &hyperv1.GiteaBackupStatus{Bucket: backupBucketName(g)}
		Expect(k8sClient.Status().Update(ctx, g)).To(Succeed())
		newBackup(name+"-20261201-0300", true, hyperv1.BackupCompleted)
		newBackup(name+"-20261202-0300", true, hyperv1.BackupFailed)
		newBackup(name+"-20261203-0300", true, hyperv1.BackupCompleted)
		newBackup(name+"-20261204-0300", true, hyperv1.BackupCompleted)
		newBackup(name+"-20261205-0300", true, hyperv1.BackupRunning)
		newBackup(name+"-manual", false, hyperv1.BackupCompleted)

		_, err := r.scheduleBackups(ctx, g)
		Expect(err).NotTo(HaveOccurred())

		deleting := map[string]bool{}
		for _, b := range backupsOf() {
			deleting[b.Name] = !b.DeletionTimestamp.IsZero()
		}
		Expect(deleting).To(Equal(map[string]bool{
			name + "-20261201-0300": true,
			name + "-20261202-0300": true,
			name + "-20261203-0300": false,
			name + "-20261204-0300": false,
			name + "-20261205-0300": false,
			name + "-manual":        false,
		}))
		Expect(g.Status.Backup.LastSuccessfulBackup).NotTo(BeEmpty())
	})

	Describe("Backup reconciler", func() {
		var br *BackupReconciler

		BeforeEach(func() {
			br = &BackupReconciler{
				Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: events.NewFakeRecorder(20),
				NewObjectClient: mock.factory,
			}
		})

		reconcileBackup := func(backupName string) (reconcile.Result, *hyperv1.Backup) {
			GinkgoHelper()
			req := reconcile.Request{NamespacedName: types.NamespacedName{Name: backupName, Namespace: DEFAULT}}
			res, err := br.Reconcile(ctx, req)
			Expect(err).NotTo(HaveOccurred())
			b := &hyperv1.Backup{}
			if err := k8sClient.Get(ctx, req.NamespacedName, b); err != nil {
				return res, nil
			}
			return res, b
		}

		createBackup := func(backupName, instance string) {
			GinkgoHelper()
			Expect(k8sClient.Create(ctx, &hyperv1.Backup{
				ObjectMeta: metav1.ObjectMeta{Name: backupName, Namespace: DEFAULT},
				Spec:       hyperv1.BackupSpec{Instance: hyperv1.InstanceType{Name: instance}},
			})).To(Succeed())
		}

		It("accepts a Backup, choosing its destination", func() {
			g := newGitea(&hyperv1.GiteaBackupSpec{})
			g.Status.Backup = &hyperv1.GiteaBackupStatus{Bucket: backupBucketName(g)}
			Expect(k8sClient.Status().Update(ctx, g)).To(Succeed())
			createBackup(name+"-now", name)

			_, b := reconcileBackup(name + "-now")
			Expect(b.Finalizers).To(ContainElement(backupFinalizer))
			Expect(b.Labels).To(HaveKeyWithValue(backupInstanceLabel, name))
			Expect(b.Status.Phase).To(Equal(hyperv1.BackupPending))
			Expect(b.Status.Forge).To(Equal(forgeImage(g)))
			Expect(b.Status.Destination).To(Equal(&hyperv1.BackupDestination{
				Type: S3, Region: "us-east-2", Bucket: backupBucketName(g), Path: name + "-now/",
			}))
		})

		It("records a pre-upgrade Backup's source image over the Forge's", func() {
			g := newGitea(&hyperv1.GiteaBackupSpec{})
			// The guard seeded status.image in memory, and the Forge's
			// status write hasn't landed: the stored Forge has none.
			g.Status.Backup = &hyperv1.GiteaBackupStatus{Bucket: backupBucketName(g)}
			Expect(k8sClient.Status().Update(ctx, g)).To(Succeed())
			Expect(k8sClient.Create(ctx, &hyperv1.Backup{
				ObjectMeta: metav1.ObjectMeta{Name: name + "-pre", Namespace: DEFAULT,
					Annotations: map[string]string{upgradeFromAnnotation: "gitea/gitea:1.20.0"}},
				Spec: hyperv1.BackupSpec{Instance: hyperv1.InstanceType{Name: name}},
			})).To(Succeed())

			_, b := reconcileBackup(name + "-pre")
			Expect(b.Status.Forge).To(Equal("gitea/gitea:1.20.0"))
		})

		It("waits for the backup bucket", func() {
			newGitea(&hyperv1.GiteaBackupSpec{})
			createBackup(name+"-early", name)
			res, b := reconcileBackup(name + "-early")
			Expect(res.RequeueAfter).To(Equal(backupRetry))
			Expect(b.Status.Phase).To(BeEmpty())
		})

		It("fails a Backup of a Gitea without backups", func() {
			newGitea(nil)
			createBackup(name+"-off", name)
			_, b := reconcileBackup(name + "-off")
			Expect(b.Status.Phase).To(Equal(hyperv1.BackupFailed))
			Expect(b.Status.Message).To(ContainSubstring("spec.backup"))

			createBackup(name+"-missing", "no-such-gitea")
			_, b = reconcileBackup(name + "-missing")
			Expect(b.Status.Phase).To(Equal(hyperv1.BackupFailed))
			Expect(b.Status.Message).To(ContainSubstring("not found"))
		})

		It("deletes a deleted Backup's files", func() {
			g := newGitea(&hyperv1.GiteaBackupSpec{})
			g.Status.Backup = &hyperv1.GiteaBackupStatus{Bucket: backupBucketName(g)}
			Expect(k8sClient.Status().Update(ctx, g)).To(Succeed())
			createBackup(name+"-old", name)
			reconcileBackup(name + "-old")

			b := &hyperv1.Backup{}
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name + "-old", Namespace: DEFAULT}, b)).To(Succeed())
			Expect(k8sClient.Delete(ctx, b)).To(Succeed())
			_, b = reconcileBackup(name + "-old")
			Expect(b).To(BeNil(), "the finalizer is released once the files are deleted")
			Expect(mock.recorded()).To(ContainElement("DeletePrefix " + backupBucketName(g) + " " + name + "-old/"))
		})

		It("waits for a running backup before deleting its files", func() {
			g := newGitea(&hyperv1.GiteaBackupSpec{})
			g.Status.Backup = &hyperv1.GiteaBackupStatus{Bucket: backupBucketName(g)}
			Expect(k8sClient.Status().Update(ctx, g)).To(Succeed())
			createBackup(name+"-busy", name)
			_, b := reconcileBackup(name + "-busy")
			b.Status.Phase = hyperv1.BackupRunning
			Expect(k8sClient.Status().Update(ctx, b)).To(Succeed())

			Expect(k8sClient.Delete(ctx, b)).To(Succeed())
			res, b := reconcileBackup(name + "-busy")
			Expect(res.RequeueAfter).To(Equal(backupRetry))
			Expect(b).NotTo(BeNil())
			Expect(mock.recorded()).NotTo(ContainElement(HavePrefix("DeletePrefix")))
		})
	})
})

func TestParseScheduleUTC(t *testing.T) {
	t.Setenv("TZ", "America/New_York")
	sched, err := parseSchedule("0 3 * * *")
	if err != nil {
		t.Fatal(err)
	}
	from := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	if got, want := sched.Next(from), time.Date(2026, 12, 2, 3, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Errorf("Next = %v, want %v: schedules are UTC", got, want)
	}
	sched, err = parseSchedule("CRON_TZ=Europe/Berlin 0 3 * * *")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := sched.Next(from), time.Date(2026, 12, 2, 2, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Errorf("Next = %v, want %v in CRON_TZ", got, want)
	}
}
