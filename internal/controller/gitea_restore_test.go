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
	"sync/atomic"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	hyperv1 "hyperspike.io/gitea-operator/api/v1"
)

var restoreGiteaSeq atomic.Int32

var _ = Describe("Gitea restore", func() {
	ctx := context.Background()

	var (
		name   string
		mock   *mockObjectClient
		r      *GiteaReconciler
		source = &hyperv1.BackupDestination{
			Type: S3, Region: "us-east-2", Bucket: "gitea-operator-backup-old-default-0123456789ab", Path: "nightly/",
		}
	)

	newGitea := func(restore *hyperv1.GiteaRestoreSpec) *hyperv1.Gitea {
		GinkgoHelper()
		g := &hyperv1.Gitea{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: DEFAULT},
			Spec: hyperv1.GiteaSpec{
				Ingress:       hyperv1.IngressSpec{Host: "restore.example.com"},
				ObjectStorage: &hyperv1.ObjectSpec{Type: S3, Region: "us-east-2"},
				Restore:       restore,
			},
		}
		Expect(k8sClient.Create(ctx, g)).To(Succeed())
		sa := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: DEFAULT}}
		Expect(k8sClient.Create(ctx, sa)).To(Succeed())
		DeferCleanup(func() {
			fetched := &hyperv1.Gitea{}
			if k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: DEFAULT}, fetched) == nil {
				controllerutil.RemoveFinalizer(fetched, objectFinalizer)
				_ = k8sClient.Update(ctx, fetched)
				_ = k8sClient.Delete(ctx, fetched)
			}
			_ = k8sClient.Delete(ctx, sa)
			_ = k8sClient.Delete(ctx, &appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: DEFAULT}})
		})
		return g
	}

	completedBackup := func(backupName, forge string) {
		GinkgoHelper()
		b := &hyperv1.Backup{
			ObjectMeta: metav1.ObjectMeta{Name: backupName, Namespace: DEFAULT},
			Spec:       hyperv1.BackupSpec{Instance: hyperv1.InstanceType{Name: "previous"}},
		}
		Expect(k8sClient.Create(ctx, b)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, b) })
		b.Status = hyperv1.BackupStatus{Phase: hyperv1.BackupCompleted, Destination: source, Forge: forge}
		Expect(k8sClient.Status().Update(ctx, b)).To(Succeed())
	}

	sa := func() *corev1.ServiceAccount {
		GinkgoHelper()
		s := &corev1.ServiceAccount{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: DEFAULT}, s)).To(Succeed())
		return s
	}

	initContainers := func() []string {
		GinkgoHelper()
		sts := &appsv1.StatefulSet{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: DEFAULT}, sts)).To(Succeed())
		names := make([]string, 0, len(sts.Spec.Template.Spec.InitContainers))
		for _, c := range sts.Spec.Template.Spec.InitContainers {
			names = append(names, c.Name)
		}
		return names
	}

	BeforeEach(func() {
		name = fmt.Sprintf("restore-%d", restoreGiteaSeq.Add(1))
		mock = newMockObjectClient(S3)
		r = &GiteaReconciler{
			Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: events.NewFakeRecorder(50),
			NewObjectClient: mock.factory,
		}
	})

	It("grants read access to a completed Backup and restores before configure-gitea", func() {
		completedBackup(name+"-src", "gitea/gitea:1.27.3")
		g := newGitea(&hyperv1.GiteaRestoreSpec{Backup: name + "-src"})

		_, err := r.upsertObject(ctx, g)
		Expect(err).NotTo(HaveOccurred())
		Expect(mock.recorded()).To(ContainElement("GrantRestore " + objectUserName(g) + " " + source.Bucket))
		Expect(sa().Annotations).To(HaveKeyWithValue(restoreBucketAnnotation, source.Bucket))
		cond := apimeta.FindStatusCondition(g.Status.Conditions, conditionRestored)
		Expect(cond).NotTo(BeNil())
		Expect(cond.Reason).To(Equal("Restoring"))

		Expect(r.upsertGiteaSts(ctx, g, "")).To(Succeed())
		Expect(initContainers()).To(Equal([]string{"init-directories", "init-app-ini", restoreContainer, "configure-gitea"}))
		sts := &appsv1.StatefulSet{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: DEFAULT}, sts)).To(Succeed())
		restore := sts.Spec.Template.Spec.InitContainers[2]
		Expect(restore.Image).To(Equal(anvilImage(g)))
		Expect(restore.Command).To(Equal([]string{"/manager", "restore"}))
		Expect(restore.Env).To(ContainElements(
			corev1.EnvVar{Name: "ANVIL_RESTORE_BUCKET", Value: source.Bucket},
			corev1.EnvVar{Name: "ANVIL_RESTORE_PATH", Value: source.Path},
			corev1.EnvVar{Name: "ANVIL_RESTORE_REGION", Value: source.Region},
		))
		// configure-gitea keeps its database and admin settings.
		Expect(sts.Spec.Template.Spec.InitContainers[3].Env).To(ContainElement(HaveField("Name", "GITEA_ADMIN_USERNAME")))

		By("finishing once the pod is up")
		Expect(r.markRestored(ctx, g)).To(Succeed())
		Expect(apimeta.IsStatusConditionTrue(g.Status.Conditions, conditionRestored)).To(BeTrue())
		mock.calls = nil
		_, err = r.upsertObject(ctx, g)
		Expect(err).NotTo(HaveOccurred())
		Expect(mock.recorded()).To(ContainElement("RevokeRestore " + objectUserName(g) + " " + source.Bucket))
		Expect(sa().Annotations).NotTo(HaveKey(restoreBucketAnnotation))
		Expect(r.upsertGiteaSts(ctx, g, "")).To(Succeed())
		Expect(initContainers()).NotTo(ContainElement(restoreContainer))
	})

	It("restores from a backup's files without its Backup", func() {
		g := newGitea(&hyperv1.GiteaRestoreSpec{Source: source})
		_, err := r.upsertObject(ctx, g)
		Expect(err).NotTo(HaveOccurred())
		Expect(mock.recorded()).To(ContainElement("GrantRestore " + objectUserName(g) + " " + source.Bucket))
	})

	DescribeTable("waits on a backup it can't restore yet",
		func(setup func(), reason string) {
			setup()
			g := newGitea(&hyperv1.GiteaRestoreSpec{Backup: name + "-src"})
			_, err := r.upsertObject(ctx, g)
			Expect(err).To(HaveOccurred())
			cond := apimeta.FindStatusCondition(g.Status.Conditions, conditionRestored)
			Expect(cond).NotTo(BeNil())
			Expect(cond.Status).To(Equal(metav1.ConditionFalse))
			Expect(cond.Reason).To(Equal(reason))
			Expect(mock.recorded()).NotTo(ContainElement(HavePrefix("GrantRestore")))
		},
		Entry("missing", func() {}, "BackupNotFound"),
		Entry("still running", func() {
			b := &hyperv1.Backup{
				ObjectMeta: metav1.ObjectMeta{Name: name + "-src", Namespace: DEFAULT},
				Spec:       hyperv1.BackupSpec{Instance: hyperv1.InstanceType{Name: "previous"}},
			}
			Expect(k8sClient.Create(ctx, b)).To(Succeed())
			DeferCleanup(func() { _ = k8sClient.Delete(ctx, b) })
		}, "BackupNotCompleted"),
		Entry("of the other forge", func() {
			completedBackup(name+"-src", "codeberg.org/forgejo/forgejo:17.0.2")
		}, "ForgeMismatch"),
	)

	It("revokes a restore grant left when the Gitea is deleted", func() {
		g := newGitea(&hyperv1.GiteaRestoreSpec{Source: source})
		_, err := r.upsertObject(ctx, g)
		Expect(err).NotTo(HaveOccurred())
		mock.calls = nil
		Expect(r.deleteObject(ctx, g)).To(Succeed())
		Expect(mock.recorded()).To(ContainElement("RevokeRestore " + objectUserName(g) + " " + source.Bucket))
	})

	Describe("validation", func() {
		base := func() *hyperv1.Gitea {
			return &hyperv1.Gitea{
				ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: DEFAULT},
				Spec: hyperv1.GiteaSpec{
					Ingress:       hyperv1.IngressSpec{Host: "restore.example.com"},
					ObjectStorage: &hyperv1.ObjectSpec{Type: S3},
				},
			}
		}

		It("needs exactly one of backup and source, in the instance's provider", func() {
			g := base()
			g.Spec.Restore = &hyperv1.GiteaRestoreSpec{}
			Expect(k8sClient.Create(ctx, g)).To(MatchError(ContainSubstring("set one of backup or source")))
			g.Spec.Restore = &hyperv1.GiteaRestoreSpec{Source: &hyperv1.BackupDestination{Type: GCS, Bucket: "b", Path: "p/"}}
			Expect(k8sClient.Create(ctx, g)).To(MatchError(ContainSubstring("objectStorage type")))
			g.Spec.ObjectStorage = nil
			g.Spec.Restore = &hyperv1.GiteaRestoreSpec{Backup: "x"}
			Expect(k8sClient.Create(ctx, g)).To(MatchError(ContainSubstring("restore needs objectStorage")))
		})

		It("can't be added or changed after creation, only removed", func() {
			g := newGitea(nil)
			g.Spec.Restore = &hyperv1.GiteaRestoreSpec{Backup: "late"}
			Expect(k8sClient.Update(ctx, g)).To(MatchError(ContainSubstring("only be set when the Gitea is created")))

			name = name + "-b"
			g = newGitea(&hyperv1.GiteaRestoreSpec{Backup: "first"})
			g.Spec.Restore.Backup = "second"
			Expect(k8sClient.Update(ctx, g)).To(MatchError(ContainSubstring("only be set when the Gitea is created")))
			g.Spec.Restore = nil
			Expect(k8sClient.Update(ctx, g)).To(Succeed())
		})
	})
})
