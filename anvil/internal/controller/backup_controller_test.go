/*
Copyright 2026 Dan Molik.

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
	"errors"
	"io"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"hyperspike.io/forge-operator/anvil/internal/backup"
	hyperv1 "hyperspike.io/forge-operator/api/v1"
)

// fakeStore records what is saved to it.
type fakeStore struct{ saved map[string]int }

func (s *fakeStore) Iterate(func(string, int64, io.Reader) error) error { return nil }

func (s *fakeStore) Open(string) (io.ReadCloser, error) { return nil, io.EOF }

func (s *fakeStore) Save(path string, r io.Reader, _ int64) (int64, error) {
	b, err := io.ReadAll(r)
	s.saved[path] = len(b)
	return int64(len(b)), err
}

// fakeForge is a forge with an empty data directory and no object stores.
type fakeForge struct {
	dataPath string
	dest     *fakeStore
	bucket   string
	prefix   string
	destErr  error
}

func (f *fakeForge) BackupLayout(context.Context) (*backup.Layout, error) {
	return &backup.Layout{Database: "postgres", DataPath: f.dataPath, RepoPath: f.dataPath + "/repos"}, nil
}

func (f *fakeForge) DumpDatabase(_ context.Context, w io.Writer) error {
	_, err := io.WriteString(w, "SQL")
	return err
}

func (f *fakeForge) BackupDestination(_ context.Context, bucket, prefix string) (backup.Store, error) {
	f.bucket, f.prefix = bucket, prefix
	if f.destErr != nil {
		return nil, f.destErr
	}
	return f.dest, nil
}

var _ = Describe("Backup Controller", func() {
	const name = "nightly"
	var (
		forge *fakeForge
		c     client.Client
		r     *BackupReconciler
		now   = time.Date(2026, 12, 2, 3, 0, 0, 0, time.UTC)
	)

	newBackup := func(instance string, phase hyperv1.BackupPhase) *hyperv1.Backup {
		return &hyperv1.Backup{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testNamespace},
			Spec:       hyperv1.BackupSpec{Instance: hyperv1.InstanceType{Name: instance}},
			Status: hyperv1.BackupStatus{
				Phase: phase,
				Destination: &hyperv1.BackupDestination{
					Type: "s3", Bucket: "forge-operator-backup-git", Path: name + "/",
				},
			},
		}
	}
	setup := func(objs ...client.Object) {
		s := runtime.NewScheme()
		Expect(clientgoscheme.AddToScheme(s)).To(Succeed())
		Expect(hyperv1.AddToScheme(s)).To(Succeed())
		c = fake.NewClientBuilder().WithScheme(s).WithObjects(objs...).
			WithStatusSubresource(&hyperv1.Backup{}).Build()
		r = &BackupReconciler{Client: c, Forge: forge, Instance: testInstance, Now: func() time.Time { return now }}
	}
	get := func() *hyperv1.Backup {
		b := &hyperv1.Backup{}
		Expect(c.Get(context.Background(), reqFor(name).NamespacedName, b)).To(Succeed())
		return b
	}

	BeforeEach(func() {
		forge = &fakeForge{dataPath: GinkgoT().TempDir(), dest: &fakeStore{saved: map[string]int{}}}
	})

	It("writes a pending backup to its destination and completes it", func() {
		setup(newBackup(testInstance, hyperv1.BackupPending))
		_, err := r.Reconcile(context.Background(), reqFor(name))
		Expect(err).NotTo(HaveOccurred())

		Expect(forge.bucket).To(Equal("forge-operator-backup-git"))
		Expect(forge.prefix).To(Equal(name + "/"))
		Expect(forge.dest.saved).To(HaveKey(backup.ManifestPart))
		Expect(forge.dest.saved).To(HaveKey(backup.DatabasePart))

		b := get()
		Expect(b.Status.Phase).To(Equal(hyperv1.BackupCompleted))
		Expect(b.Status.Size).To(BeNumerically(">", 0))
		Expect(b.Status.StartedAt.Time).To(BeTemporally("==", now))
		Expect(b.Status.CompletedAt).NotTo(BeNil())
	})

	DescribeTable("waits for the token for an azure backup's bucket, then fails it",
		func(token *corev1.Secret, message string) {
			b := newBackup(testInstance, hyperv1.BackupPending)
			b.Status.Destination.Type = backup.Azure
			b.Status.Destination.Endpoint = "https://gitea0.blob.core.windows.net/gitea"
			objs := []client.Object{b}
			if token != nil {
				objs = append(objs, token)
			}
			setup(objs...)
			start := now
			DeferCleanup(func() { now = start })

			By("waiting while the operator may still be writing the token")
			res, err := r.Reconcile(context.Background(), reqFor(name))
			Expect(err).NotTo(HaveOccurred())
			Expect(res.RequeueAfter).To(Equal(tokenRetry))
			Expect(get().Status.Phase).To(Equal(hyperv1.BackupPending))

			By("failing once it has waited tokenWait")
			now = now.Add(tokenWait)
			res, err = r.Reconcile(context.Background(), reqFor(name))
			Expect(err).NotTo(HaveOccurred())
			Expect(res.RequeueAfter).To(BeZero())

			Expect(forge.bucket).To(BeEmpty(), "an azure backup doesn't go through the forge's storage")
			got := get()
			Expect(got.Status.Phase).To(Equal(hyperv1.BackupFailed))
			Expect(got.Status.Message).To(ContainSubstring(message))
		},
		Entry("no Secret", nil, "not found"),
		Entry("a token for another bucket", &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: testInstance + backupTokenSuffix, Namespace: testNamespace},
			Data:       map[string][]byte{backupTokenKey: []byte("si=backup&sig=x"), backupTokenBucketKey: []byte("elsewhere")},
		}, `for bucket "elsewhere"`),
	)

	It("fails a backup it can't open the bucket for", func() {
		forge.destErr = errors.New("access denied")
		setup(newBackup(testInstance, hyperv1.BackupPending))
		_, err := r.Reconcile(context.Background(), reqFor(name))
		Expect(err).NotTo(HaveOccurred())

		b := get()
		Expect(b.Status.Phase).To(Equal(hyperv1.BackupFailed))
		Expect(b.Status.Message).To(ContainSubstring("access denied"))
		Expect(forge.dest.saved).NotTo(HaveKey(backup.ManifestPart))
	})

	It("fails a backup left running by an earlier anvil", func() {
		setup(newBackup(testInstance, hyperv1.BackupRunning))
		_, err := r.Reconcile(context.Background(), reqFor(name))
		Expect(err).NotTo(HaveOccurred())

		b := get()
		Expect(b.Status.Phase).To(Equal(hyperv1.BackupFailed))
		Expect(b.Status.Message).To(ContainSubstring("interrupted"))
		Expect(forge.dest.saved).To(BeEmpty())
	})

	It("leaves other instances' backups alone", func() {
		setup(newBackup("other", hyperv1.BackupPending))
		_, err := r.Reconcile(context.Background(), reqFor(name))
		Expect(err).NotTo(HaveOccurred())
		Expect(get().Status.Phase).To(Equal(hyperv1.BackupPending))
		Expect(forge.dest.saved).To(BeEmpty())
	})

	It("waits for the operator to accept a backup", func() {
		b := newBackup(testInstance, "")
		b.Status.Destination = nil
		setup(b)
		_, err := r.Reconcile(context.Background(), reqFor(name))
		Expect(err).NotTo(HaveOccurred())
		Expect(get().Status.Phase).To(BeEmpty())
		Expect(forge.bucket).To(BeEmpty())
	})

	It("leaves finished backups alone", func() {
		setup(newBackup(testInstance, hyperv1.BackupCompleted))
		_, err := r.Reconcile(context.Background(), reqFor(name))
		Expect(err).NotTo(HaveOccurred())
		Expect(get().Status.Phase).To(Equal(hyperv1.BackupCompleted))
		Expect(forge.dest.saved).To(BeEmpty())
	})
})
