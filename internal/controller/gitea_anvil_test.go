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
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"

	hyperspikeiov1 "hyperspike.io/forge-operator/api/v1"
)

var _ = Describe("anvil sidecar", func() {
	ctx := context.Background()
	const name = "anvil-test"
	key := types.NamespacedName{Name: name, Namespace: DEFAULT}
	var (
		r     *GiteaReconciler
		gitea *hyperspikeiov1.Gitea
	)

	BeforeEach(func() {
		r = &GiteaReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: events.NewFakeRecorder(20)}
		newGitea(ctx, name)
		gitea = &hyperspikeiov1.Gitea{}
		Expect(k8sClient.Get(ctx, key, gitea)).To(Succeed())
	})
	AfterEach(func() {
		cleanup(ctx, &rbacv1.Role{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: DEFAULT}})
		cleanup(ctx, &appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: DEFAULT}})
		cleanup(ctx, &hyperspikeiov1.Gitea{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: DEFAULT}})
	})

	It("lets the sidecar update Auths to manage its finalizer", func() {
		Expect(r.upsertGiteaRole(ctx, gitea)).To(Succeed())
		role := &rbacv1.Role{}
		Expect(k8sClient.Get(ctx, key, role)).To(Succeed())
		Expect(role.Rules).To(ContainElement(rbacv1.PolicyRule{
			APIGroups: []string{"hyperspike.io"},
			Resources: []string{"auths"},
			Verbs:     []string{"get", "list", "watch", "update", "patch"},
		}))
		Expect(metav1.IsControlledBy(role, gitea)).To(BeTrue())
	})

	It("lets the sidecar delete only its own pod, to restart Gitea", func() {
		Expect(r.upsertGiteaRole(ctx, gitea)).To(Succeed())
		role := &rbacv1.Role{}
		Expect(k8sClient.Get(ctx, key, role)).To(Succeed())
		Expect(role.Rules).To(ContainElement(rbacv1.PolicyRule{
			APIGroups:     []string{""},
			Resources:     []string{"pods"},
			Verbs:         []string{"delete"},
			ResourceNames: []string{name + "-0"},
		}))
	})

	It("mounts the admin password into the sidecar, so a changed Secret applies without a restart", func() {
		Expect(r.upsertGiteaSts(ctx, gitea, "aaaa")).To(Succeed())
		sts := &appsv1.StatefulSet{}
		Expect(k8sClient.Get(ctx, key, sts)).To(Succeed())
		var sidecar *corev1.Container
		for i := range sts.Spec.Template.Spec.Containers {
			if sts.Spec.Template.Spec.Containers[i].Name == anvilContainer {
				sidecar = &sts.Spec.Template.Spec.Containers[i]
			}
		}
		Expect(sidecar).NotTo(BeNil())
		Expect(sidecar.Env).To(ContainElement(corev1.EnvVar{Name: "GITEA_ADMIN_PASSWORD_FILE", Value: "/etc/anvil/admin/password"}))
		Expect(sidecar.VolumeMounts).To(ContainElement(corev1.VolumeMount{Name: "admin", MountPath: "/etc/anvil/admin", ReadOnly: true}))
		Expect(sts.Spec.Template.Spec.Volumes).To(ContainElement(HaveField("VolumeSource.Secret.SecretName", name+"-admin")))
	})

	It("passes the admin account's ID to anvil, optional until the operator records it", func() {
		Expect(r.upsertGiteaSts(ctx, gitea, "aaaa")).To(Succeed())
		sts := &appsv1.StatefulSet{}
		Expect(k8sClient.Get(ctx, key, sts)).To(Succeed())
		id := corev1.EnvVar{Name: "GITEA_ADMIN_ID", ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{
			LocalObjectReference: corev1.LocalObjectReference{Name: name + "-admin"},
			Key:                  "id",
			Optional:             new(true),
		}}}
		Expect(containerNamed(sts.Spec.Template.Spec.Containers, anvilContainer).Env).To(ContainElement(id))
		Expect(containerNamed(sts.Spec.Template.Spec.InitContainers, configureContainer).Env).To(ContainElement(id))
	})

	It("brings a Role from an earlier release up to date", func() {
		Expect(r.upsertGiteaRole(ctx, gitea)).To(Succeed())
		role := &rbacv1.Role{}
		Expect(k8sClient.Get(ctx, key, role)).To(Succeed())
		role.Rules[0].Verbs = []string{"get", "list", "watch"}
		Expect(k8sClient.Update(ctx, role)).To(Succeed())

		Expect(r.upsertGiteaRole(ctx, gitea)).To(Succeed())
		Expect(k8sClient.Get(ctx, key, role)).To(Succeed())
		Expect(role.Rules).To(Equal(giteaRoleRules(gitea)))
	})

	It("tells the sidecar its instance and namespace", func() {
		Expect(r.upsertGiteaSts(ctx, gitea, "")).To(Succeed())
		sts := &appsv1.StatefulSet{}
		Expect(k8sClient.Get(ctx, key, sts)).To(Succeed())
		var sidecar *corev1.Container
		for i := range sts.Spec.Template.Spec.Containers {
			if sts.Spec.Template.Spec.Containers[i].Name == anvilContainer {
				sidecar = &sts.Spec.Template.Spec.Containers[i]
			}
		}
		Expect(sidecar).NotTo(BeNil())
		Expect(sidecar.Env).To(ContainElements(
			corev1.EnvVar{Name: "ANVIL_INSTANCE", Value: name},
			corev1.EnvVar{Name: "POD_NAMESPACE", Value: DEFAULT},
		))
		Expect(sidecar.Env).To(ContainElement(corev1.EnvVar{Name: "POD_NAME", ValueFrom: &corev1.EnvVarSource{
			FieldRef: &corev1.ObjectFieldSelector{APIVersion: "v1", FieldPath: "metadata.name"},
		}}))
	})
})
