/*
Copyright 2024.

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

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	zalandov1 "github.com/zalando/postgres-operator/pkg/apis/acid.zalan.do/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	hyperspikeiov1 "hyperspike.io/gitea-operator/api/v1"
)

var _ = Describe("Gitea Controller", func() {
	ctx := context.Background()
	key := types.NamespacedName{Name: "gitea-test", Namespace: DEFAULT}

	AfterEach(func() {
		cleanup(ctx, &zalandov1.Postgresql{ObjectMeta: metav1.ObjectMeta{Name: key.Name + "-" + key.Name, Namespace: DEFAULT}})
		cleanup(ctx, &hyperspikeiov1.Gitea{ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: DEFAULT}})
	})

	It("ignores a Gitea that no longer exists", func() {
		r := &GiteaReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: events.NewFakeRecorder(100)}
		res, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: key})
		Expect(err).NotTo(HaveOccurred())
		Expect(res.RequeueAfter).To(BeZero())
	})

	It("provisions a Postgresql and waits for it to come up", func() {
		newGitea(ctx, key.Name)

		r := &GiteaReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: events.NewFakeRecorder(100)}
		res, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: key})
		Expect(err).NotTo(HaveOccurred())
		Expect(res.RequeueAfter).To(BeNumerically(">", 0))

		pg := &zalandov1.Postgresql{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: key.Name + "-" + key.Name, Namespace: DEFAULT}, pg)).To(Succeed())
		Expect(metav1.IsControlledBy(pg, mustGetGitea(ctx, key))).To(BeTrue())

		g := mustGetGitea(ctx, key)
		Expect(g.Status.Ready).To(BeFalse())
	})

	// A Gitea being deleted is cleaned up without waiting on, or
	// provisioning, its database: here no Postgresql is ever running.
	Describe("deletion", func() {
		var (
			mock     *mockObjectClient
			recorder *events.FakeRecorder
			r        *GiteaReconciler
		)

		// deleting creates a Gitea holding the object storage finalizer,
		// with spec.objectStorage when storage is set, and deletes it.
		deleting := func(storage *hyperspikeiov1.ObjectSpec) {
			GinkgoHelper()
			g := &hyperspikeiov1.Gitea{
				ObjectMeta: metav1.ObjectMeta{
					Name: key.Name, Namespace: DEFAULT, Finalizers: []string{objectFinalizer},
				},
				Spec: hyperspikeiov1.GiteaSpec{
					Ingress:       hyperspikeiov1.IngressSpec{Host: "git.example.com"},
					ObjectStorage: storage,
				},
			}
			Expect(k8sClient.Create(ctx, g)).To(Succeed())
			Expect(k8sClient.Delete(ctx, g)).To(Succeed())
		}

		BeforeEach(func() {
			mock = newMockObjectClient("aws")
			recorder = events.NewFakeRecorder(100)
			r = &GiteaReconciler{
				Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: recorder,
				NewObjectClient: mock.factory,
			}
		})

		gone := func() bool {
			return apierrors.IsNotFound(k8sClient.Get(ctx, key, &hyperspikeiov1.Gitea{}))
		}
		noPostgresql := func() {
			GinkgoHelper()
			err := k8sClient.Get(ctx, types.NamespacedName{Name: key.Name + "-" + key.Name, Namespace: DEFAULT},
				&zalandov1.Postgresql{})
			Expect(apierrors.IsNotFound(err)).To(BeTrue(), "a Gitea being deleted provisions no database")
		}

		It("deletes the object storage and releases the Gitea without a running database", func() {
			storage := &hyperspikeiov1.ObjectSpec{Type: S3}
			deleting(storage)
			g := &hyperspikeiov1.Gitea{Spec: hyperspikeiov1.GiteaSpec{
				Ingress: hyperspikeiov1.IngressSpec{Host: "git.example.com"}, ObjectStorage: storage,
			}}
			g.Name, g.Namespace = key.Name, DEFAULT

			res, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: key})
			Expect(err).NotTo(HaveOccurred())
			Expect(res.RequeueAfter).To(BeZero())
			Expect(mock.recorded()).To(Equal([]string{
				"DeleteUser " + objectUserName(g),
				"DeleteBucket " + objectBucketName(g),
			}), "nothing is provisioned again before it is deleted")
			Expect(gone()).To(BeTrue())
			noPostgresql()
		})

		It("keeps the finalizer and reports the error when cleanup fails", func() {
			deleting(&hyperspikeiov1.ObjectSpec{Type: S3})
			mock.errs["DeleteBucket"] = errors.New("AccessDenied")

			_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: key})
			Expect(err).To(MatchError("AccessDenied"))
			Expect(mustGetGitea(ctx, key).Finalizers).To(ContainElement(objectFinalizer))
			Expect(recorder.Events).To(Receive(ContainSubstring("ObjectStorageCleanupFailed")))

			delete(mock.errs, "DeleteBucket")
			_, err = r.Reconcile(ctx, reconcile.Request{NamespacedName: key})
			Expect(err).NotTo(HaveOccurred())
			Expect(gone()).To(BeTrue())
			noPostgresql()
		})

		It("releases the finalizer with a warning when spec.objectStorage was removed", func() {
			deleting(nil)

			_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: key})
			Expect(err).NotTo(HaveOccurred())
			Expect(mock.recorded()).To(BeEmpty())
			Expect(recorder.Events).To(Receive(ContainSubstring("ObjectStorageNotCleanedUp")))
			Expect(gone()).To(BeTrue())
		})
	})
})

func mustGetGitea(ctx context.Context, key types.NamespacedName) *hyperspikeiov1.Gitea {
	g := &hyperspikeiov1.Gitea{}
	Expect(k8sClient.Get(ctx, key, g)).To(Succeed())
	return g
}
