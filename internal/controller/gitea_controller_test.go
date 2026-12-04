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
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	zalandov1 "github.com/zalando/postgres-operator/pkg/apis/acid.zalan.do/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	hyperspikeiov1 "hyperspike.io/forge-operator/api/v1"
	hclient "hyperspike.io/forge-operator/internal/client"
)

var _ = Describe("Gitea Controller", func() {
	ctx := context.Background()
	key := types.NamespacedName{Name: "gitea-test", Namespace: DEFAULT}

	AfterEach(func() {
		cleanup(ctx, &zalandov1.Postgresql{ObjectMeta: metav1.ObjectMeta{Name: key.Name + "-" + key.Name, Namespace: DEFAULT}})
		cleanup(ctx, &hyperspikeiov1.Forge{ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: DEFAULT}})
	})

	It("ignores a Gitea that no longer exists", func() {
		r := &ForgeReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: events.NewFakeRecorder(100)}
		res, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: key})
		Expect(err).NotTo(HaveOccurred())
		Expect(res.RequeueAfter).To(BeZero())
	})

	It("provisions a Postgresql and waits for it to come up", func() {
		newGitea(ctx, key.Name)

		r := &ForgeReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: events.NewFakeRecorder(100)}
		res, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: key})
		Expect(err).NotTo(HaveOccurred())
		Expect(res.RequeueAfter).To(BeNumerically(">", 0))

		pg := &zalandov1.Postgresql{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: key.Name + "-" + key.Name, Namespace: DEFAULT}, pg)).To(Succeed())
		Expect(metav1.IsControlledBy(pg, mustGetGitea(ctx, key))).To(BeTrue())

		g := mustGetGitea(ctx, key)
		Expect(g.Status.Ready).To(BeFalse())
		ready := meta.FindStatusCondition(g.Status.Conditions, conditionReady)
		Expect(ready).NotTo(BeNil())
		Expect(ready.Status).To(Equal(metav1.ConditionFalse))
		Expect(ready.Reason).To(Equal(reasonDatabaseNotReady))
		Expect(ready.ObservedGeneration).To(Equal(g.Generation))
		db := meta.FindStatusCondition(g.Status.Conditions, conditionDatabaseReady)
		Expect(db).NotTo(BeNil())
		Expect(db.Status).To(Equal(metav1.ConditionFalse))
	})

	It("reports an instance that was ready as not ready when its database goes down", func() {
		newGitea(ctx, key.Name)
		g := mustGetGitea(ctx, key)
		g.Status.Ready = true
		meta.SetStatusCondition(&g.Status.Conditions, metav1.Condition{
			Type: conditionReady, Status: metav1.ConditionTrue, Reason: "Available", Message: "up",
		})
		meta.SetStatusCondition(&g.Status.Conditions, metav1.Condition{
			Type: conditionDatabaseReady, Status: metav1.ConditionTrue, Reason: "Running", Message: "up",
		})
		Expect(k8sClient.Status().Update(ctx, g)).To(Succeed())

		r := &ForgeReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: events.NewFakeRecorder(100)}
		_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: key})
		Expect(err).NotTo(HaveOccurred())

		g = mustGetGitea(ctx, key)
		Expect(g.Status.Ready).To(BeFalse())
		Expect(meta.IsStatusConditionFalse(g.Status.Conditions, conditionReady)).To(BeTrue())
		Expect(meta.IsStatusConditionFalse(g.Status.Conditions, conditionDatabaseReady)).To(BeTrue())
	})

	It("emits DatabaseUp once, when the database comes up", func() {
		newGitea(ctx, key.Name)
		recorder := events.NewFakeRecorder(100)
		r := &ForgeReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: recorder}
		_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: key})
		Expect(err).NotTo(HaveOccurred())

		pg := &zalandov1.Postgresql{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: key.Name + "-" + key.Name, Namespace: DEFAULT}, pg)).To(Succeed())
		pg.Status.PostgresClusterStatus = "Running"
		Expect(k8sClient.Status().Update(ctx, pg)).To(Succeed())

		databaseUp := func() int {
			n := 0
			for {
				select {
				case e := <-recorder.Events:
					if strings.Contains(e, "Postgres "+key.Name+"-"+key.Name+" is running") {
						n++
					}
				default:
					return n
				}
			}
		}
		_, err = r.Reconcile(ctx, reconcile.Request{NamespacedName: key})
		Expect(err).NotTo(HaveOccurred())
		Expect(databaseUp()).To(Equal(1))
		_, err = r.Reconcile(ctx, reconcile.Request{NamespacedName: key})
		Expect(err).NotTo(HaveOccurred())
		Expect(databaseUp()).To(BeZero(), "a database that stays up isn't announced again")

		g := mustGetGitea(ctx, key)
		Expect(meta.IsStatusConditionTrue(g.Status.Conditions, conditionDatabaseReady)).To(BeTrue())
		Expect(meta.FindStatusCondition(g.Status.Conditions, conditionReady).Reason).To(Equal(reasonInstanceNotReady))
	})

	It("reports a Postgres provider whose operator isn't installed instead of failing", func() {
		// envtest installs the Zalando CRD but not CloudNativePG's.
		g := &hyperspikeiov1.Forge{
			ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: DEFAULT},
			Spec:       hyperspikeiov1.ForgeSpec{Postgres: hyperspikeiov1.PostgresSpec{Provider: Cnpg}},
		}
		Expect(k8sClient.Create(ctx, g)).To(Succeed())

		recorder := events.NewFakeRecorder(10)
		r := &ForgeReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: recorder}
		res, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: key})
		Expect(err).NotTo(HaveOccurred())
		Expect(res.RequeueAfter).To(Equal(time.Minute))
		Expect(recorder.Events).To(Receive(ContainSubstring(reasonPostgresOperatorMissing)))

		g = mustGetGitea(ctx, key)
		Expect(g.Status.Ready).To(BeFalse())
		for _, t := range []string{conditionReady, conditionDatabaseReady} {
			c := meta.FindStatusCondition(g.Status.Conditions, t)
			Expect(c).NotTo(BeNil(), t)
			Expect(c.Reason).To(Equal(reasonPostgresOperatorMissing), t)
		}
	})

	// A Gitea being deleted is cleaned up without waiting on, or
	// provisioning, its database: here no Postgresql is ever running.
	Describe("deletion", func() {
		var (
			mock     *mockObjectClient
			recorder *events.FakeRecorder
			r        *ForgeReconciler
		)

		// deleting creates a Gitea holding the object storage finalizer,
		// with spec.objectStorage when storage is set, and deletes it.
		// deleting creates a Gitea that was provisioned, with the given name
		// prefix recorded (none, as from before the rename), and deletes it.
		deletingWith := func(storage *hyperspikeiov1.ObjectSpec, prefix string) {
			GinkgoHelper()
			g := &hyperspikeiov1.Forge{
				ObjectMeta: metav1.ObjectMeta{
					Name: key.Name, Namespace: DEFAULT, Finalizers: []string{objectFinalizer},
				},
				Spec: hyperspikeiov1.ForgeSpec{
					Ingress:       hyperspikeiov1.IngressSpec{Host: "git.example.com"},
					ObjectStorage: storage,
				},
			}
			if prefix != "" {
				setObjectPrefix(g, prefix)
			}
			Expect(k8sClient.Create(ctx, g)).To(Succeed())
			Expect(k8sClient.Delete(ctx, g)).To(Succeed())
		}
		deleting := func(storage *hyperspikeiov1.ObjectSpec) {
			GinkgoHelper()
			deletingWith(storage, hclient.NamePrefix)
		}

		BeforeEach(func() {
			mock = newMockObjectClient("aws")
			recorder = events.NewFakeRecorder(100)
			r = &ForgeReconciler{
				Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: recorder,
				NewObjectClient: mock.factory,
			}
		})

		gone := func() bool {
			return apierrors.IsNotFound(k8sClient.Get(ctx, key, &hyperspikeiov1.Forge{}))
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
			g := &hyperspikeiov1.Forge{Spec: hyperspikeiov1.ForgeSpec{
				Ingress: hyperspikeiov1.IngressSpec{Host: "git.example.com"}, ObjectStorage: storage,
			}}
			g.Name, g.Namespace = key.Name, DEFAULT

			res, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: key})
			Expect(err).NotTo(HaveOccurred())
			Expect(res.RequeueAfter).To(BeZero())
			Expect(mock.recorded()).To(Equal([]string{
				"DeleteUser forge-operator-" + key.Name + "-" + DEFAULT,
				"DeleteBucket forge-operator-" + key.Name + "-" + DEFAULT + "-git.example.com",
			}), "nothing is provisioned again before it is deleted")
			Expect(gone()).To(BeTrue())
			noPostgresql()
		})

		It("deletes the gitea-operator-named storage of a Gitea provisioned before the rename", func() {
			deletingWith(&hyperspikeiov1.ObjectSpec{Type: S3}, "")

			_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: key})
			Expect(err).NotTo(HaveOccurred())
			Expect(mock.recorded()).To(Equal([]string{
				"DeleteUser gitea-operator-" + key.Name + "-" + DEFAULT,
				"DeleteBucket gitea-operator-" + key.Name + "-" + DEFAULT + "-git.example.com",
			}))
			Expect(mock.builtWith()).To(ConsistOf(
				HaveField("NamePrefix", hclient.LegacyNamePrefix)))
			Expect(gone()).To(BeTrue())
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

func mustGetGitea(ctx context.Context, key types.NamespacedName) *hyperspikeiov1.Forge {
	g := &hyperspikeiov1.Forge{}
	Expect(k8sClient.Get(ctx, key, g)).To(Succeed())
	return g
}
