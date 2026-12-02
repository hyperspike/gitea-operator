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
	netv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"

	hyperspikeiov1 "hyperspike.io/gitea-operator/api/v1"
)

var _ = Describe("Gitea Ingress", func() {
	ctx := context.Background()
	const backendProtocol = "nginx.ingress.kubernetes.io/backend-protocol"

	gitea := func(class string, tls bool, annotations map[string]string) *hyperspikeiov1.Gitea {
		g := &hyperspikeiov1.Gitea{ObjectMeta: metav1.ObjectMeta{Name: "ing", Namespace: DEFAULT}}
		g.Spec.TLS = tls
		g.Spec.Ingress.Host = "git.example.org"
		g.Spec.Ingress.ClassName = class
		g.Spec.Ingress.Annotations = annotations
		return g
	}

	It("defaults to nginx with a cert-manager TLS section", func() {
		ing := giteaIngress(gitea("", false, nil))
		Expect(*ing.Spec.IngressClassName).To(Equal("nginx"))
		Expect(ing.Spec.TLS).To(ConsistOf(netv1.IngressTLS{Hosts: []string{"git.example.org"}, SecretName: "ing-ingress-tls"}))
		Expect(ing.Annotations).To(BeEmpty())
	})

	It("uses the configured IngressClass", func() {
		Expect(*giteaIngress(gitea("traefik", false, nil)).Spec.IngressClassName).To(Equal("traefik"))
	})

	It("serves openshift-default as an edge Route without a TLS section", func() {
		ing := giteaIngress(gitea(openShiftIngressClass, false, nil))
		Expect(*ing.Spec.IngressClassName).To(Equal(openShiftIngressClass))
		Expect(ing.Spec.TLS).To(BeNil())
		Expect(ing.Annotations).To(HaveKeyWithValue(routeTerminationAnnotation, "edge"))
	})

	It("leaves the termination to the user when Gitea serves TLS, or when they set it", func() {
		Expect(giteaIngress(gitea(openShiftIngressClass, true, nil)).Annotations).NotTo(HaveKey(routeTerminationAnnotation))
		ing := giteaIngress(gitea(openShiftIngressClass, false, map[string]string{routeTerminationAnnotation: "reencrypt"}))
		Expect(ing.Annotations).To(HaveKeyWithValue(routeTerminationAnnotation, "reencrypt"))
	})

	It("doesn't modify the Gitea's annotations", func() {
		own := map[string]string{"a": "b"}
		ing := giteaIngress(gitea("", true, own))
		Expect(ing.Annotations).To(HaveKeyWithValue(backendProtocol, "HTTPS"))
		Expect(own).To(Equal(map[string]string{"a": "b"}))
	})

	It("updates an existing Ingress and keeps annotations others added", func() {
		const name = "ingress-update"
		newGitea(ctx, name)
		g := &hyperspikeiov1.Gitea{}
		key := types.NamespacedName{Name: name, Namespace: DEFAULT}
		Expect(k8sClient.Get(ctx, key, g)).To(Succeed())
		DeferCleanup(func() {
			cleanup(ctx, &netv1.Ingress{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: DEFAULT}})
			cleanup(ctx, g)
		})
		r := &GiteaReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: events.NewFakeRecorder(10)}
		Expect(r.upsertGiteaIngress(ctx, g)).To(Succeed())

		ing := &netv1.Ingress{}
		Expect(k8sClient.Get(ctx, key, ing)).To(Succeed())
		ing.Annotations = map[string]string{"other.example.com/keep": "yes"}
		Expect(k8sClient.Update(ctx, ing)).To(Succeed())

		g.Spec.Ingress.ClassName = openShiftIngressClass
		Expect(r.upsertGiteaIngress(ctx, g)).To(Succeed())
		Expect(k8sClient.Get(ctx, key, ing)).To(Succeed())
		Expect(*ing.Spec.IngressClassName).To(Equal(openShiftIngressClass))
		Expect(ing.Spec.TLS).To(BeEmpty())
		Expect(ing.Annotations).To(HaveKeyWithValue("other.example.com/keep", "yes"))
		Expect(ing.Annotations).To(HaveKeyWithValue(routeTerminationAnnotation, "edge"))

		// Nothing changed: no write.
		rv := ing.ResourceVersion
		Expect(r.upsertGiteaIngress(ctx, g)).To(Succeed())
		Expect(k8sClient.Get(ctx, key, ing)).To(Succeed())
		Expect(ing.ResourceVersion).To(Equal(rv))
	})
})

var _ = Describe("Restricted pods on OpenShift", func() {
	It("leaves the UID, GID and fsGroup to the platform", func() {
		pod := &corev1.PodSpec{Containers: []corev1.Container{{Name: "gitea"}}}
		applyRestricted(pod, true)
		Expect(pod.SecurityContext.RunAsUser).To(BeNil())
		Expect(pod.SecurityContext.RunAsGroup).To(BeNil())
		Expect(pod.SecurityContext.FSGroup).To(BeNil())
		Expect(pod.SecurityContext.RunAsNonRoot).To(HaveValue(BeTrue()))
		Expect(pod.Containers[0].SecurityContext.AllowPrivilegeEscalation).To(HaveValue(BeFalse()))
		Expect(pod.Containers[0].SecurityContext.RunAsUser).To(BeNil())
	})

	It("pins UID 1000 elsewhere", func() {
		pod := &corev1.PodSpec{}
		applyRestricted(pod, false)
		Expect(pod.SecurityContext.RunAsUser).To(HaveValue(BeEquivalentTo(1000)))
		Expect(pod.SecurityContext.FSGroup).To(HaveValue(BeEquivalentTo(1000)))
	})
})
