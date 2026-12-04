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
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	hyperspikeiov1 "hyperspike.io/forge-operator/api/v1"
)

var _ = Describe("MigrateRepo Controller", func() {
	ctx := context.Background()
	key := types.NamespacedName{Name: "migraterepo-test", Namespace: DEFAULT}
	const (
		giteaName = "migraterepo-test-gitea"
		orgName   = "migraterepo-test-org"
		userName  = "migraterepo-test-user"
	)
	var recorder *events.FakeRecorder

	BeforeEach(func() {
		recorder = events.NewFakeRecorder(10)
	})

	newMigrateRepo := func(user *hyperspikeiov1.UserRef, org *hyperspikeiov1.OrgRef) {
		repo := &hyperspikeiov1.MigrateRepo{
			ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace},
			Spec:       hyperspikeiov1.MigrateRepoSpec{User: user, Org: org, URL: "https://example.com/src.git"},
		}
		Expect(k8sClient.Create(ctx, repo)).To(Succeed())
	}
	reconcileMigrate := func() (reconcile.Result, error) {
		r := &MigrateRepoReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: recorder}
		return r.Reconcile(ctx, reconcile.Request{NamespacedName: key})
	}
	readyCondition := func() *metav1.Condition {
		repo := &hyperspikeiov1.MigrateRepo{}
		Expect(k8sClient.Get(ctx, key, repo)).To(Succeed())
		return meta.FindStatusCondition(repo.Status.Conditions, conditionReady)
	}

	AfterEach(func() {
		cleanup(ctx, &hyperspikeiov1.MigrateRepo{ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: DEFAULT}})
		cleanup(ctx, &hyperspikeiov1.User{ObjectMeta: metav1.ObjectMeta{Name: userName, Namespace: DEFAULT}})
		cleanup(ctx, &hyperspikeiov1.Org{ObjectMeta: metav1.ObjectMeta{Name: orgName, Namespace: DEFAULT}})
		cleanup(ctx, &hyperspikeiov1.Gitea{ObjectMeta: metav1.ObjectMeta{Name: giteaName, Namespace: DEFAULT}})
	})

	It("marks a repo with no owner as not ready, with a warning event", func() {
		newMigrateRepo(nil, nil)
		res, err := reconcileMigrate()
		Expect(err).NotTo(HaveOccurred())
		Expect(res.RequeueAfter).To(BeZero())

		cond := readyCondition()
		Expect(cond).NotTo(BeNil())
		Expect(cond.Status).To(Equal(metav1.ConditionFalse))
		Expect(cond.Reason).To(Equal("InvalidOwner"))
		Expect(cond.Message).To(Equal(errNoRepoOwner.Error()))
		Expect(recorder.Events).To(Receive(ContainSubstring("Warning InvalidOwner")))
	})

	It("marks a repo with both owners as not ready", func() {
		newMigrateRepo(&hyperspikeiov1.UserRef{Name: userName}, &hyperspikeiov1.OrgRef{Name: orgName})
		_, err := reconcileMigrate()
		Expect(err).NotTo(HaveOccurred())
		Expect(readyCondition().Message).To(Equal(errTwoRepoOwners.Error()))
	})

	It("waits for an owner that does not exist yet, without polling", func() {
		newMigrateRepo(&hyperspikeiov1.UserRef{Name: userName}, nil)
		res, err := reconcileMigrate()
		Expect(err).NotTo(HaveOccurred())
		Expect(res.RequeueAfter).To(BeZero(), "the owner and its Gitea are watched")
		Expect(readyCondition().Reason).To(Equal("OwnerNotFound"))
	})

	It("waits for a user owner that is not provisioned", func() {
		newGitea(ctx, giteaName)
		newUser(ctx, userName, giteaName)
		newMigrateRepo(&hyperspikeiov1.UserRef{Name: userName}, nil)
		res, err := reconcileMigrate()
		Expect(err).NotTo(HaveOccurred())
		Expect(res.RequeueAfter).To(BeZero(), "the owner and its Gitea are watched")

		cond := readyCondition()
		Expect(cond.Reason).To(Equal("OwnerNotReady"))
		Expect(cond.Message).To(ContainSubstring(`user "` + userName + `"`))
	})

	It("waits for an org owner whose Gitea instance is not ready", func() {
		newGitea(ctx, giteaName)
		newOrg(ctx, orgName, giteaName)
		markProvisioned(ctx, &hyperspikeiov1.Org{ObjectMeta: metav1.ObjectMeta{Name: orgName, Namespace: DEFAULT}})
		newMigrateRepo(nil, &hyperspikeiov1.OrgRef{Name: orgName})
		res, err := reconcileMigrate()
		Expect(err).NotTo(HaveOccurred())
		Expect(res.RequeueAfter).To(BeZero(), "the owner and its Gitea are watched")
		Expect(readyCondition().Reason).To(Equal("OwnerNotReady"))
	})

	It("does not rewrite status when nothing changed", func() {
		newMigrateRepo(nil, nil)
		_, err := reconcileMigrate()
		Expect(err).NotTo(HaveOccurred())
		before := &hyperspikeiov1.MigrateRepo{}
		Expect(k8sClient.Get(ctx, key, before)).To(Succeed())

		_, err = reconcileMigrate()
		Expect(err).NotTo(HaveOccurred())
		after := &hyperspikeiov1.MigrateRepo{}
		Expect(k8sClient.Get(ctx, key, after)).To(Succeed())
		Expect(after.ResourceVersion).To(Equal(before.ResourceVersion))
	})

	Describe("authToken", func() {
		const secretName = "migraterepo-test-token"
		tokenRef := &corev1.SecretKeySelector{
			LocalObjectReference: corev1.LocalObjectReference{Name: secretName},
			Key:                  "token",
		}
		withService := func(service string, ref *corev1.SecretKeySelector) *hyperspikeiov1.MigrateRepo {
			return &hyperspikeiov1.MigrateRepo{
				ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace},
				Spec: hyperspikeiov1.MigrateRepoSpec{
					Org:       &hyperspikeiov1.OrgRef{Name: orgName},
					URL:       "https://github.com/example/src.git",
					Service:   service,
					AuthToken: ref,
				},
			}
		}

		AfterEach(func() {
			cleanup(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: secretName, Namespace: DEFAULT}})
		})

		It("is required by the API server for API-based services", func() {
			err := k8sClient.Create(ctx, withService("github", nil))
			Expect(apierrors.IsInvalid(err)).To(BeTrue())
			Expect(err).To(MatchError(ContainSubstring("authToken is required")))
		})

		It("is optional for plain git", func() {
			Expect(k8sClient.Create(ctx, withService("git", nil))).To(Succeed())
		})

		It("is read from the referenced secret", func() {
			Expect(k8sClient.Create(ctx, &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Name: secretName, Namespace: DEFAULT},
				Data:       map[string][]byte{"token": []byte("s3cret")},
			})).To(Succeed())
			r := &MigrateRepoReconciler{Client: k8sClient}
			Expect(r.authToken(ctx, withService("github", tokenRef))).To(Equal("s3cret"))
		})

		It("explains a missing secret or key", func() {
			r := &MigrateRepoReconciler{Client: k8sClient}
			_, err := r.authToken(ctx, withService("github", tokenRef))
			Expect(err).To(MatchError(ContainSubstring(`reading authToken secret "` + secretName + `"`)))

			Expect(k8sClient.Create(ctx, &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Name: secretName, Namespace: DEFAULT},
				Data:       map[string][]byte{"other": []byte("x")},
			})).To(Succeed())
			_, err = r.authToken(ctx, withService("github", tokenRef))
			Expect(err).To(MatchError(ContainSubstring(`has no key "token"`)))
		})
	})

	It("releases its finalizer on deletion once the owner is gone", func() {
		newMigrateRepo(&hyperspikeiov1.UserRef{Name: userName}, nil)
		repo := &hyperspikeiov1.MigrateRepo{}
		Expect(k8sClient.Get(ctx, key, repo)).To(Succeed())
		controllerutil.AddFinalizer(repo, repoFinalizer)
		Expect(k8sClient.Update(ctx, repo)).To(Succeed())
		Expect(k8sClient.Delete(ctx, repo)).To(Succeed())

		_, err := reconcileMigrate()
		Expect(err).NotTo(HaveOccurred())
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, key, repo))).To(BeTrue())
	})
})
