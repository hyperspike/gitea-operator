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

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	hyperspikeiov1 "hyperspike.io/gitea-operator/api/v1"
)

var _ = Describe("Gitea connections", func() {
	ctx := context.Background()
	key := types.NamespacedName{Name: "external-org", Namespace: DEFAULT}
	conn := func() *hyperspikeiov1.GiteaConnection {
		return &hyperspikeiov1.GiteaConnection{
			URL: "https://git.example.com",
			TokenSecretRef: corev1.SecretKeySelector{
				LocalObjectReference: corev1.LocalObjectReference{Name: "external-token"}, Key: runnerTokenKey},
		}
	}
	org := func(instance hyperspikeiov1.InstanceType) *hyperspikeiov1.Org {
		return &hyperspikeiov1.Org{
			ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace},
			Spec:       hyperspikeiov1.OrgSpec{Instance: instance},
		}
	}

	AfterEach(func() {
		cleanup(ctx, &hyperspikeiov1.Org{ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace}})
		cleanup(ctx, &hyperspikeiov1.Runner{ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace}})
	})

	It("refers to a Gitea by name or by connection, not both", func() {
		for _, instance := range []hyperspikeiov1.InstanceType{
			{Name: "corp-git", Connection: conn()},
			{Namespace: "corp", Connection: conn()},
		} {
			Expect(k8sClient.Create(ctx, org(instance))).To(MatchError(ContainSubstring("set either name and namespace, or connection")))
		}
	})

	It("keeps Auth and Backup to Giteas the operator deploys", func() {
		auth := &hyperspikeiov1.Auth{
			ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace},
			Spec: hyperspikeiov1.AuthSpec{
				Provider:         "openidConnect",
				ClientID:         corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: "oidc"}, Key: "id"},
				ClientSecret:     corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: "oidc"}, Key: "secret"},
				AutoDiscoveryURL: "https://oidc.example.com/.well-known/openid-configuration",
				Scopes:           []string{"openid"},
				Instance:         hyperspikeiov1.InstanceType{Connection: conn()},
			},
		}
		Expect(k8sClient.Create(ctx, auth)).To(MatchError(ContainSubstring("managed inside the forge's pod")))
		backup := &hyperspikeiov1.Backup{
			ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace},
			Spec:       hyperspikeiov1.BackupSpec{Instance: hyperspikeiov1.InstanceType{Connection: conn()}},
		}
		Expect(k8sClient.Create(ctx, backup)).To(MatchError(ContainSubstring("managed inside the forge's pod")))
	})

	It("needs a name or a connection", func() {
		Expect(k8sClient.Create(ctx, org(hyperspikeiov1.InstanceType{}))).To(MatchError(ContainSubstring("set name or connection")))
	})

	It("waits for a missing token Secret, which is watched", func() {
		Expect(k8sClient.Create(ctx, org(hyperspikeiov1.InstanceType{Connection: conn()}))).To(Succeed())
		r := &OrgReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: events.NewFakeRecorder(10)}
		_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: key})
		Expect(err).NotTo(HaveOccurred())

		got := &hyperspikeiov1.Org{}
		Expect(k8sClient.Get(ctx, key, got)).To(Succeed())
		cond := meta.FindStatusCondition(got.Status.Conditions, conditionReady)
		Expect(cond).NotTo(BeNil())
		Expect(cond.Status).To(Equal(metav1.ConditionFalse))
		Expect(cond.Reason).To(Equal(reasonGiteaNotFound))
		Expect(cond.Message).To(ContainSubstring("external-token"))
		Expect(orgSecretRefs(got)).To(ContainElement("external-token"))
	})

	It("releases a deleted Org whose token Secret is gone, as in a namespace being deleted", func() {
		Expect(k8sClient.Create(ctx, org(hyperspikeiov1.InstanceType{Connection: conn()}))).To(Succeed())
		r := &OrgReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: events.NewFakeRecorder(10)}
		_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: key})
		Expect(err).NotTo(HaveOccurred())
		got := &hyperspikeiov1.Org{}
		Expect(k8sClient.Get(ctx, key, got)).To(Succeed())
		Expect(got.Finalizers).To(ContainElement(orgFinalizer))

		Expect(k8sClient.Delete(ctx, got)).To(Succeed())
		_, err = r.Reconcile(ctx, reconcile.Request{NamespacedName: key})
		Expect(err).NotTo(HaveOccurred())
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, key, got))).To(BeTrue())
	})

	It("counts a repository's owner on a connection without its token as gone", func() {
		owner := repoOwner{instance: instanceKey(hyperspikeiov1.InstanceType{Connection: conn()}, DEFAULT),
			ref: hyperspikeiov1.InstanceType{Connection: conn()}, refNS: DEFAULT}
		missing := apierrors.NewNotFound(corev1.Resource("secrets"), "external-token")
		Expect(ownerOrGiteaGone(ctx, k8sClient, owner, missing)).To(BeTrue())
	})

	It("registers runners instance-wide on a connection", func() {
		runner := &hyperspikeiov1.Runner{
			ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace},
			Spec:       hyperspikeiov1.RunnerSpec{Instance: &hyperspikeiov1.InstanceType{Connection: conn()}},
		}
		Expect(k8sClient.Create(ctx, runner)).To(Succeed())
		Expect(runnerInstance(runner)).NotTo(BeNil())
		Expect(runnerSecretRefs(runner)).To(ConsistOf("external-token"))
	})
})
