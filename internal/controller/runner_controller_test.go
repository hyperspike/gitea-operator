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
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	hyperspikeiov1 "hyperspike.io/gitea-operator/api/v1"
)

var _ = Describe("Runner Controller", func() {
	ctx := context.Background()
	key := types.NamespacedName{Name: "runner-test", Namespace: DEFAULT}
	const (
		giteaName = "runner-test-gitea"
		orgName   = "runner-test-org"
	)

	newRunnerSpec := func(spec hyperspikeiov1.RunnerSpec) {
		GinkgoHelper()
		runner := &hyperspikeiov1.Runner{
			ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace},
			Spec:       spec,
		}
		Expect(k8sClient.Create(ctx, runner)).To(Succeed())
	}
	newRunner := func(org *hyperspikeiov1.OrgRef) {
		GinkgoHelper()
		newRunnerSpec(hyperspikeiov1.RunnerSpec{Org: org})
	}
	tokenRef := corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: "runner-test-token"}, Key: runnerTokenKey}
	caRef := &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: "runner-test-ca"}, Key: "ca.pem"}
	remote := &hyperspikeiov1.RunnerRemote{URL: "https://git.example.com", RegistrationTokenSecretRef: tokenRef, CASecretRef: caRef}
	newSecret := func(name, k, v string) {
		GinkgoHelper()
		Expect(k8sClient.Create(ctx, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: DEFAULT},
			Data:       map[string][]byte{k: []byte(v)},
		})).To(Succeed())
	}
	reconciler := func() *RunnerReconciler {
		return &RunnerReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: events.NewFakeRecorder(100)}
	}

	AfterEach(func() {
		cleanup(ctx, &hyperspikeiov1.Runner{ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: DEFAULT}})
		cleanup(ctx, &hyperspikeiov1.Org{ObjectMeta: metav1.ObjectMeta{Name: orgName, Namespace: DEFAULT}})
		cleanup(ctx, &hyperspikeiov1.Gitea{ObjectMeta: metav1.ObjectMeta{Name: giteaName, Namespace: DEFAULT}})
		cleanup(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: tokenRef.Name, Namespace: DEFAULT}})
		cleanup(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: caRef.Name, Namespace: DEFAULT}})
		cleanup(ctx, &appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: DEFAULT}})
	})

	It("needs exactly one of org, instance and remote", func() {
		for _, spec := range []hyperspikeiov1.RunnerSpec{
			{},
			{Instance: &hyperspikeiov1.InstanceType{}},
			{Org: &hyperspikeiov1.OrgRef{Name: orgName}, Instance: &hyperspikeiov1.InstanceType{Name: giteaName}},
			{Org: &hyperspikeiov1.OrgRef{Name: orgName}, Remote: remote},
		} {
			err := k8sClient.Create(ctx, &hyperspikeiov1.Runner{
				ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace},
				Spec:       spec,
			})
			Expect(err).To(MatchError(ContainSubstring("set exactly one of org, instance and remote")))
		}
	})

	It("treats an instance with no name as unset", func() {
		// Runners written before spec.instance was read carry an empty one.
		newRunnerSpec(hyperspikeiov1.RunnerSpec{Org: &hyperspikeiov1.OrgRef{Name: orgName}, Instance: &hyperspikeiov1.InstanceType{}})
		res, err := reconciler().Reconcile(ctx, reconcile.Request{NamespacedName: key})
		runner := &hyperspikeiov1.Runner{}
		Expect(k8sClient.Get(ctx, key, runner)).To(Succeed())
		expectWaiting(res, err, runner.Status.Conditions, "OrgNotFound")
	})

	It("waits while an instance-wide runner's Gitea is not ready", func() {
		newGitea(ctx, giteaName)
		newRunnerSpec(hyperspikeiov1.RunnerSpec{Instance: &hyperspikeiov1.InstanceType{Name: giteaName}})
		res, err := reconciler().Reconcile(ctx, reconcile.Request{NamespacedName: key})
		runner := &hyperspikeiov1.Runner{}
		Expect(k8sClient.Get(ctx, key, runner)).To(Succeed())
		expectWaiting(res, err, runner.Status.Conditions, reasonGiteaNotReady)
	})

	It("waits for an instance-wide runner's Gitea that does not exist", func() {
		newRunnerSpec(hyperspikeiov1.RunnerSpec{Instance: &hyperspikeiov1.InstanceType{Name: giteaName}})
		res, err := reconciler().Reconcile(ctx, reconcile.Request{NamespacedName: key})
		runner := &hyperspikeiov1.Runner{}
		Expect(k8sClient.Get(ctx, key, runner)).To(Succeed())
		expectWaiting(res, err, runner.Status.Conditions, reasonGiteaNotFound)
	})

	It("waits for a remote runner's token Secret", func() {
		newRunnerSpec(hyperspikeiov1.RunnerSpec{Remote: remote})
		res, err := reconciler().Reconcile(ctx, reconcile.Request{NamespacedName: key})
		runner := &hyperspikeiov1.Runner{}
		Expect(k8sClient.Get(ctx, key, runner)).To(Succeed())
		expectWaiting(res, err, runner.Status.Conditions, "SecretNotFound")

		newSecret(tokenRef.Name, tokenRef.Key, "t0k3n")
		newSecret(caRef.Name, "other", "x")
		res, err = reconciler().Reconcile(ctx, reconcile.Request{NamespacedName: key})
		Expect(k8sClient.Get(ctx, key, runner)).To(Succeed())
		expectWaiting(res, err, runner.Status.Conditions, "SecretKeyNotFound")
	})

	It("runs remote runners with the given token and CA, and no API calls", func() {
		newSecret(tokenRef.Name, tokenRef.Key, "t0k3n")
		newSecret(caRef.Name, caRef.Key, "-----BEGIN CERTIFICATE-----")
		newRunnerSpec(hyperspikeiov1.RunnerSpec{Remote: remote})
		_, err := reconciler().Reconcile(ctx, reconcile.Request{NamespacedName: key})
		Expect(err).NotTo(HaveOccurred())

		runner := &hyperspikeiov1.Runner{}
		Expect(k8sClient.Get(ctx, key, runner)).To(Succeed())
		Expect(runner.Status.URL).To(Equal(remote.URL))
		Expect(runner.Status.TLS).To(BeTrue())
		Expect(meta.IsStatusConditionTrue(runner.Status.Conditions, conditionReady)).To(BeTrue())

		sts := &appsv1.StatefulSet{}
		Expect(k8sClient.Get(ctx, key, sts)).To(Succeed())
		tmpl := sts.Spec.Template
		c := tmpl.Spec.Containers[0]
		Expect(c.Env).To(ContainElement(corev1.EnvVar{Name: "GITEA_INSTANCE_URL", Value: remote.URL}))
		Expect(c.Env).To(ContainElement(corev1.EnvVar{Name: "GITEA_RUNNER_REGISTRATION_TOKEN",
			ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &tokenRef}}))
		Expect(tmpl.Annotations).To(HaveKey(runnerCAHash))
		Expect(tmpl.Spec.Volumes).To(ContainElement(corev1.Volume{Name: runnerCAVol, VolumeSource: corev1.VolumeSource{
			Secret: &corev1.SecretVolumeSource{SecretName: caRef.Name, Items: []corev1.KeyToPath{{Key: caRef.Key, Path: runnerCAKey}},
				DefaultMode: new(int32(0o644))}}}))

		// It keeps no token of its own.
		err = k8sClient.Get(ctx, key, &corev1.Secret{})
		Expect(apierrors.IsNotFound(err)).To(BeTrue())

		// A new CA rolls the pods.
		before := tmpl.Annotations[runnerCAHash]
		ca := &corev1.Secret{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: caRef.Name, Namespace: DEFAULT}, ca)).To(Succeed())
		ca.Data[caRef.Key] = []byte("-----BEGIN CERTIFICATE----- rotated")
		Expect(k8sClient.Update(ctx, ca)).To(Succeed())
		_, err = reconciler().Reconcile(ctx, reconcile.Request{NamespacedName: key})
		Expect(err).NotTo(HaveOccurred())
		Expect(k8sClient.Get(ctx, key, sts)).To(Succeed())
		Expect(sts.Spec.Template.Annotations[runnerCAHash]).NotTo(Equal(before))
	})

	It("fetches the registration token again only when runners are about to register", func() {
		r := reconciler()
		newRunnerSpec(hyperspikeiov1.RunnerSpec{Org: &hyperspikeiov1.OrgRef{Name: orgName}, Replicas: new(int32(2))})
		runner := &hyperspikeiov1.Runner{}
		Expect(k8sClient.Get(ctx, key, runner)).To(Succeed())

		registering, err := r.runnersRegistering(ctx, runner)
		Expect(err).NotTo(HaveOccurred())
		Expect(registering).To(BeTrue(), "no StatefulSet yet")

		Expect(r.upsertRunnerSts(ctx, runner, testTarget("http://git"))).To(Succeed())
		registering, err = r.runnersRegistering(ctx, runner)
		Expect(err).NotTo(HaveOccurred())
		Expect(registering).To(BeFalse())

		runner.Spec.Replicas = new(int32(3))
		registering, err = r.runnersRegistering(ctx, runner)
		Expect(err).NotTo(HaveOccurred())
		Expect(registering).To(BeTrue(), "scaling up")
	})

	It("waits while the Gitea instance is not ready", func() {
		newGitea(ctx, giteaName)
		newOrg(ctx, orgName, giteaName)
		newRunner(&hyperspikeiov1.OrgRef{Name: orgName})
		res, err := reconciler().Reconcile(ctx, reconcile.Request{NamespacedName: key})
		runner := &hyperspikeiov1.Runner{}
		Expect(k8sClient.Get(ctx, key, runner)).To(Succeed())
		expectWaiting(res, err, runner.Status.Conditions, reasonGiteaNotReady)
	})

	It("waits for an org that does not exist", func() {
		newRunner(&hyperspikeiov1.OrgRef{Name: orgName})
		res, err := reconciler().Reconcile(ctx, reconcile.Request{NamespacedName: key})
		runner := &hyperspikeiov1.Runner{}
		Expect(k8sClient.Get(ctx, key, runner)).To(Succeed())
		expectWaiting(res, err, runner.Status.Conditions, "OrgNotFound")
	})
})
