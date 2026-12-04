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

	certv1 "github.com/cert-manager/cert-manager/pkg/apis/certmanager/v1"
	cmetav1 "github.com/cert-manager/cert-manager/pkg/apis/meta/v1"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"

	hyperspikeiov1 "hyperspike.io/forge-operator/api/v1"
)

var _ = Describe("Ingress certificate", func() {
	ctx := context.Background()
	const name = "ingress-cert-test"
	certKey := types.NamespacedName{Name: name + "-ingress-tls", Namespace: DEFAULT}
	var (
		r     *GiteaReconciler
		gitea *hyperspikeiov1.Gitea
	)

	BeforeEach(func() {
		r = &GiteaReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: events.NewFakeRecorder(20)}
		newGitea(ctx, name)
		gitea = &hyperspikeiov1.Gitea{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: DEFAULT}, gitea)).To(Succeed())
		gitea.Spec.Ingress.Host = "forge.example.org"
		gitea.Spec.CertIssuer = "acme-issuer"
	})
	AfterEach(func() {
		cleanup(ctx, &certv1.Certificate{ObjectMeta: metav1.ObjectMeta{Name: certKey.Name, Namespace: DEFAULT}})
		cleanup(ctx, &hyperspikeiov1.Gitea{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: DEFAULT}})
	})

	It("issues the Secret the Ingress serves, from spec.certIssuer by default", func() {
		gitea.Spec.Ingress.Certificate = &hyperspikeiov1.CertificateIssuerSpec{}
		Expect(r.reconcileIngressCertificate(ctx, gitea)).To(Succeed())

		cert := &certv1.Certificate{}
		Expect(k8sClient.Get(ctx, certKey, cert)).To(Succeed())
		Expect(cert.Spec.SecretName).To(Equal(name + "-ingress-tls"))
		Expect(cert.Spec.DNSNames).To(Equal([]string{"forge.example.org"}))
		Expect(cert.Spec.IssuerRef).To(Equal(cmetav1.IssuerReference{Name: "acme-issuer", Kind: "ClusterIssuer"}))
		Expect(metav1.IsControlledBy(cert, gitea)).To(BeTrue())
		Expect(giteaIngress(gitea).Spec.TLS[0].SecretName).To(Equal(cert.Spec.SecretName))
	})

	It("deletes its Certificate when certificate is unset, but not one it didn't make", func() {
		gitea.Spec.Ingress.Certificate = &hyperspikeiov1.CertificateIssuerSpec{Issuer: "alt-issuer", IssuerKind: "Issuer"}
		Expect(r.reconcileIngressCertificate(ctx, gitea)).To(Succeed())
		gitea.Spec.Ingress.Certificate = nil
		Expect(r.reconcileIngressCertificate(ctx, gitea)).To(Succeed())
		err := k8sClient.Get(ctx, certKey, &certv1.Certificate{})
		Expect(apierrors.IsNotFound(err)).To(BeTrue())

		// One cert-manager's ingress-shim made isn't the Gitea's.
		shim := &certv1.Certificate{
			ObjectMeta: metav1.ObjectMeta{Name: certKey.Name, Namespace: DEFAULT},
			Spec: certv1.CertificateSpec{SecretName: certKey.Name, DNSNames: []string{"forge.example.org"},
				IssuerRef: cmetav1.IssuerReference{Name: "acme-issuer"}},
		}
		Expect(k8sClient.Create(ctx, shim)).To(Succeed())
		Expect(r.reconcileIngressCertificate(ctx, gitea)).To(Succeed())
		Expect(k8sClient.Get(ctx, certKey, &certv1.Certificate{})).To(Succeed())
	})
})

var _ = Describe("status.host", func() {
	It("reports the Gateway's or the Ingress's host", func() {
		g := &hyperspikeiov1.Gitea{}
		Expect(statusHost(g)).To(BeEmpty())
		g.Spec.Ingress.Host = "forge.example.org"
		Expect(statusHost(g)).To(Equal("forge.example.org"))
		g.Spec.Ingress = hyperspikeiov1.IngressSpec{}
		g.Spec.Gateway = &hyperspikeiov1.GatewaySpec{Host: "gw.example.org"}
		Expect(statusHost(g)).To(Equal("gw.example.org"))
	})
})
