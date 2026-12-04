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

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	hyperspikeiov1 "hyperspike.io/forge-operator/api/v1"
)

// Waiting on dependencies: what is watched, what is polled, and what is
// retried as an error.
var _ = Describe("Dependency waits", func() {
	ctx := context.Background()
	const (
		giteaName = "wait-test-gitea"
		userName  = "wait-test-user"
		orgName   = "wait-test-org"
		repoName  = "wait-test-repo"
	)
	userKey := types.NamespacedName{Name: userName, Namespace: DEFAULT}
	orgKey := types.NamespacedName{Name: orgName, Namespace: DEFAULT}
	repoKey := types.NamespacedName{Name: repoName, Namespace: DEFAULT}

	markGiteaReady := func(tls bool) {
		g := mustGetGitea(ctx, types.NamespacedName{Name: giteaName, Namespace: DEFAULT})
		g.Spec.TLS = tls
		Expect(k8sClient.Update(ctx, g)).To(Succeed())
		g.Status.Ready = true
		Expect(k8sClient.Status().Update(ctx, g)).To(Succeed())
	}

	AfterEach(func() {
		cleanup(ctx, &hyperspikeiov1.Repo{ObjectMeta: metav1.ObjectMeta{Name: repoName, Namespace: DEFAULT}})
		cleanup(ctx, &hyperspikeiov1.User{ObjectMeta: metav1.ObjectMeta{Name: userName, Namespace: DEFAULT}})
		cleanup(ctx, &hyperspikeiov1.Org{ObjectMeta: metav1.ObjectMeta{Name: orgName, Namespace: DEFAULT}})
		cleanup(ctx, &hyperspikeiov1.Gitea{ObjectMeta: metav1.ObjectMeta{Name: giteaName, Namespace: DEFAULT}})
	})

	It("releases a never-provisioned User whose Gitea isn't ready", func() {
		newGitea(ctx, giteaName)
		newUser(ctx, userName, giteaName)
		r := &UserReconciler{Client: k8sClient, Scheme: k8sClient.Scheme()}
		_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: userKey})
		Expect(err).NotTo(HaveOccurred())
		u := &hyperspikeiov1.User{}
		Expect(k8sClient.Get(ctx, userKey, u)).To(Succeed())
		Expect(u.Finalizers).To(ContainElement(userFinalizer))
		Expect(k8sClient.Delete(ctx, u)).To(Succeed())

		_, err = r.Reconcile(ctx, reconcile.Request{NamespacedName: userKey})
		Expect(err).NotTo(HaveOccurred())
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, userKey, u))).To(BeTrue())
	})

	It("releases a never-provisioned Org whose Gitea isn't ready", func() {
		newGitea(ctx, giteaName)
		newOrg(ctx, orgName, giteaName)
		r := &OrgReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: events.NewFakeRecorder(10)}
		_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: orgKey})
		Expect(err).NotTo(HaveOccurred())
		o := &hyperspikeiov1.Org{}
		Expect(k8sClient.Get(ctx, orgKey, o)).To(Succeed())
		Expect(k8sClient.Delete(ctx, o)).To(Succeed())

		_, err = r.Reconcile(ctx, reconcile.Request{NamespacedName: orgKey})
		Expect(err).NotTo(HaveOccurred())
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, orgKey, o))).To(BeTrue())
	})

	It("polls a ready TLS Gitea whose certificate isn't ready, since certificates aren't watched", func() {
		newGitea(ctx, giteaName)
		markGiteaReady(true)
		newUser(ctx, userName, giteaName)
		r := &UserReconciler{Client: k8sClient, Scheme: k8sClient.Scheme()}
		res, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: userKey})
		Expect(err).NotTo(HaveOccurred())
		Expect(res.RequeueAfter).To(Equal(giteaPollInterval))
	})

	It("retries a Repo whose owner's Gitea has no admin Secret, instead of calling the owner missing", func() {
		newGitea(ctx, giteaName)
		markGiteaReady(false)
		newUser(ctx, userName, giteaName)
		markProvisioned(ctx, &hyperspikeiov1.User{ObjectMeta: metav1.ObjectMeta{Name: userName, Namespace: DEFAULT}})
		repo := &hyperspikeiov1.Repo{
			ObjectMeta: metav1.ObjectMeta{Name: repoName, Namespace: DEFAULT},
			Spec:       hyperspikeiov1.RepoSpec{User: &hyperspikeiov1.UserRef{Name: userName}},
		}
		Expect(k8sClient.Create(ctx, repo)).To(Succeed())

		r := &RepoReconciler{Client: k8sClient, Scheme: k8sClient.Scheme()}
		_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: repoKey})
		Expect(apierrors.IsNotFound(err)).To(BeTrue(), "the missing admin Secret is returned, so the Repo is retried")
		Expect(k8sClient.Get(ctx, repoKey, repo)).To(Succeed())
		cond := meta.FindStatusCondition(repo.Status.Conditions, conditionReady)
		Expect(cond).NotTo(BeNil())
		Expect(cond.Reason).To(Equal(reasonSyncFailed))
	})

	It("polls a Postgres or Valkey kind that is watched only when the Gitea controls the object", func() {
		r := &GiteaReconciler{watched: map[string]bool{kindValkey: true}}
		Expect(r.pollUnlessWatched(kindValkey, true).RequeueAfter).To(BeZero())
		Expect(r.pollUnlessWatched(kindValkey, false).RequeueAfter).To(BeNumerically(">", 0))
		Expect(r.pollUnlessWatched(kindCNPG, true).RequeueAfter).To(BeNumerically(">", 0))
	})
})

var _ = Describe("upsertSecret on a Secret another controller owns", func() {
	ctx := context.Background()
	const giteaName = "foreign-secret-test"
	key := types.NamespacedName{Name: giteaName + "-config", Namespace: DEFAULT}

	AfterEach(func() {
		cleanup(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: DEFAULT}})
		cleanup(ctx, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: giteaName + "-owner", Namespace: DEFAULT}})
		cleanup(ctx, &hyperspikeiov1.Gitea{ObjectMeta: metav1.ObjectMeta{Name: giteaName, Namespace: DEFAULT}})
	})

	It("updates the data and leaves the other owner in place", func() {
		newGitea(ctx, giteaName)
		gitea := mustGetGitea(ctx, types.NamespacedName{Name: giteaName, Namespace: DEFAULT})
		owner := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: giteaName + "-owner", Namespace: DEFAULT}}
		Expect(k8sClient.Create(ctx, owner)).To(Succeed())
		controller := true
		Expect(k8sClient.Create(ctx, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: DEFAULT, OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "v1", Kind: "ConfigMap", Name: owner.Name, UID: owner.UID, Controller: &controller,
			}}},
			Data: map[string][]byte{"a": []byte("before")},
		})).To(Succeed())

		r := &GiteaReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: events.NewFakeRecorder(10)}
		Expect(r.upsertSecret(ctx, gitea, key.Name, map[string]string{"a": "after"}, false)).To(Succeed())
		Expect(r.upsertSecret(ctx, gitea, key.Name, map[string]string{"a": "after"}, false)).To(Succeed())

		s := &corev1.Secret{}
		Expect(k8sClient.Get(ctx, key, s)).To(Succeed())
		Expect(s.Data).To(HaveKeyWithValue("a", []byte("after")))
		Expect(metav1.GetControllerOf(s).UID).To(Equal(owner.UID))
	})
})
