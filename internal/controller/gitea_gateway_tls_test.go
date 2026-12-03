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
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	"k8s.io/utils/ptr"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"
	gwv1b1 "sigs.k8s.io/gateway-api/apis/v1beta1"

	hyperspikeiov1 "hyperspike.io/gitea-operator/api/v1"
)

var _ = Describe("Gitea Gateway API TLS", func() {
	ctx := context.Background()

	withGateway := func(name string, parents ...gwv1.ParentReference) *hyperspikeiov1.Gitea {
		g := &hyperspikeiov1.Gitea{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: DEFAULT}}
		if len(parents) == 0 {
			parents = []gwv1.ParentReference{{Name: sharedGateway, Namespace: ptr.To(gwv1.Namespace("gateway-system"))}}
		}
		g.Spec.Gateway = &hyperspikeiov1.GatewaySpec{ParentRefs: parents, Host: testGatewayHost}
		return g
	}

	Describe("listener certificate", func() {
		It("defaults the issuer to spec.certIssuer", func() {
			g := withGateway("gw")
			g.Spec.CertIssuer = "internal-ca"
			g.Spec.Gateway.Certificate = &hyperspikeiov1.GatewayCertificateSpec{}
			spec := giteaGatewayCertificateSpec(g)
			Expect(spec.SecretName).To(Equal("gw-gateway-tls"))
			Expect(spec.DNSNames).To(ConsistOf(testGatewayHost))
			Expect(spec.IssuerRef).To(Equal(cmetav1.IssuerReference{Name: "internal-ca", Kind: "ClusterIssuer"}))

			g.Spec.Gateway.Certificate = &hyperspikeiov1.GatewayCertificateSpec{Issuer: "letsencrypt", IssuerKind: "Issuer"}
			Expect(giteaGatewayCertificateSpec(g).IssuerRef).To(Equal(cmetav1.IssuerReference{Name: "letsencrypt", Kind: "Issuer"}))
		})

		It("grants each other namespace's Gateways the Secret, once", func() {
			g := withGateway("gw",
				gwv1.ParentReference{Name: "a", Namespace: ptr.To(gwv1.Namespace("gateway-system"))},
				gwv1.ParentReference{Name: "b", Namespace: ptr.To(gwv1.Namespace("gateway-system")), SectionName: ptr.To(gwv1.SectionName("https"))},
				gwv1.ParentReference{Name: "local"},
				gwv1.ParentReference{Name: "same", Namespace: ptr.To(gwv1.Namespace(DEFAULT))},
			)
			spec, ok := giteaReferenceGrantSpec(g)
			Expect(ok).To(BeTrue())
			Expect(spec.From).To(ConsistOf(gwv1.ReferenceGrantFrom{Group: gwv1.GroupName, Kind: "Gateway", Namespace: "gateway-system"}))
			Expect(spec.To).To(ConsistOf(gwv1.ReferenceGrantTo{Kind: "Secret", Name: ptr.To(gwv1.ObjectName("gw-gateway-tls"))}))

			_, ok = giteaReferenceGrantSpec(withGateway("gw", gwv1.ParentReference{Name: "local"}))
			Expect(ok).To(BeFalse())
		})

		It("needs an issuer", func() {
			g := withGateway("gw-noissuer")
			g.Spec.Gateway.Certificate = &hyperspikeiov1.GatewayCertificateSpec{}
			err := k8sClient.Create(ctx, g)
			Expect(apierrors.IsInvalid(err)).To(BeTrue(), "%v", err)
			Expect(err.Error()).To(ContainSubstring("needs an issuer"))
		})
	})

	Describe("backend TLS", func() {
		It("targets the http port and verifies the in-cluster name against the copied CA", func() {
			spec := giteaBackendTLSPolicySpec(withGateway("gw"))
			Expect(spec.TargetRefs).To(HaveLen(1))
			Expect(spec.TargetRefs[0].Kind).To(BeEquivalentTo("Service"))
			Expect(spec.TargetRefs[0].Name).To(BeEquivalentTo("gw"))
			Expect(*spec.TargetRefs[0].SectionName).To(BeEquivalentTo("http"))
			Expect(spec.Validation.Hostname).To(BeEquivalentTo("gw.default.svc"))
			Expect(spec.Validation.CACertificateRefs).To(ConsistOf(gwv1.LocalObjectReference{Kind: "ConfigMap", Name: "gw-gateway-ca"}))
		})

		It("is accepted once every Gateway accepts the current generation", func() {
			policy := &gwv1.BackendTLSPolicy{ObjectMeta: metav1.ObjectMeta{Name: "gw", Generation: 2}}
			_, _, ok := policyAccepted(policy)
			Expect(ok).To(BeFalse())

			ancestor := func(conds ...metav1.Condition) gwv1.PolicyAncestorStatus {
				return gwv1.PolicyAncestorStatus{AncestorRef: gwv1.ParentReference{Name: sharedGateway}, ControllerName: "example.com/gw", Conditions: conds}
			}
			accepted := metav1.Condition{Type: condAccepted, Status: metav1.ConditionTrue, ObservedGeneration: 2}
			policy.Status.Ancestors = []gwv1.PolicyAncestorStatus{ancestor(accepted)}
			_, _, ok = policyAccepted(policy)
			Expect(ok).To(BeTrue(), "ResolvedRefs is optional for older implementations")

			policy.Status.Ancestors = []gwv1.PolicyAncestorStatus{ancestor(accepted, metav1.Condition{
				Type: condResolvedRefs, Status: metav1.ConditionFalse, Reason: "InvalidCACertificateRef", Message: "bad", ObservedGeneration: 2})}
			reason, msg, ok := policyAccepted(policy)
			Expect(ok).To(BeFalse())
			Expect(reason).To(Equal("InvalidCACertificateRef"))
			Expect(msg).To(ContainSubstring("bad"))

			accepted.ObservedGeneration = 1
			policy.Status.Ancestors = []gwv1.PolicyAncestorStatus{ancestor(accepted)}
			reason, _, ok = policyAccepted(policy)
			Expect(ok).To(BeFalse())
			Expect(reason).To(Equal("Pending"))
		})
	})

	Describe("CRD detection", func() {
		It("finds BackendTLSPolicy, ReferenceGrant and Certificate", func() {
			api := detectGatewayAPI(k8sClient.RESTMapper())
			Expect(api.BackendTLSPolicy).To(BeTrue())
			Expect(api.ReferenceGrant).To(Equal(gatewayV1))
			Expect(api.Certificate).To(BeTrue())

			m := meta.NewDefaultRESTMapper(nil)
			m.Add(gatewayV1beta1.WithKind("ReferenceGrant"), meta.RESTScopeNamespace)
			Expect(detectGatewayAPI(m).ReferenceGrant).To(Equal(gatewayV1beta1))
		})
	})

	Describe("reconcile", func() {
		const name = "gw-tls"
		key := types.NamespacedName{Name: name, Namespace: DEFAULT}
		certKey := types.NamespacedName{Name: name + "-gateway-tls", Namespace: DEFAULT}
		caKey := types.NamespacedName{Name: name + "-gateway-ca", Namespace: DEFAULT}
		var (
			r     *GiteaReconciler
			gitea *hyperspikeiov1.Gitea
		)

		BeforeEach(func() {
			r = &GiteaReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: events.NewFakeRecorder(100)}
			g := withGateway(name)
			g.Spec.CertIssuer = "ca"
			Expect(k8sClient.Create(ctx, g)).To(Succeed())
			gitea = &hyperspikeiov1.Gitea{}
			Expect(k8sClient.Get(ctx, key, gitea)).To(Succeed())
		})
		AfterEach(func() {
			cleanup(ctx, &gwv1.HTTPRoute{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: DEFAULT}})
			cleanup(ctx, &gwv1.BackendTLSPolicy{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: DEFAULT}})
			cleanup(ctx, &gwv1.ReferenceGrant{ObjectMeta: metav1.ObjectMeta{Name: certKey.Name, Namespace: DEFAULT}})
			cleanup(ctx, &certv1.Certificate{ObjectMeta: metav1.ObjectMeta{Name: certKey.Name, Namespace: DEFAULT}})
			cleanup(ctx, &certv1.Certificate{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: DEFAULT}})
			cleanup(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name + "-tls", Namespace: DEFAULT}})
			cleanup(ctx, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: caKey.Name, Namespace: DEFAULT}})
			cleanup(ctx, &hyperspikeiov1.Gitea{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: DEFAULT}})
		})

		// update changes the spec, keeping the status built in memory, as a
		// reconcile would.
		update := func(mutate func(g *hyperspikeiov1.Gitea)) {
			status := gitea.Status.DeepCopy()
			Expect(k8sClient.Get(ctx, key, gitea)).To(Succeed())
			mutate(gitea)
			Expect(k8sClient.Update(ctx, gitea)).To(Succeed())
			gitea.Status = *status
		}
		condition := func() *metav1.Condition {
			return meta.FindStatusCondition(gitea.Status.Conditions, conditionGatewayReady)
		}
		markReady := func(k types.NamespacedName) {
			c := &certv1.Certificate{}
			Expect(k8sClient.Get(ctx, k, c)).To(Succeed())
			c.Status.Conditions = []certv1.CertificateCondition{{
				Type: certv1.CertificateConditionReady, Status: cmetav1.ConditionTrue, ObservedGeneration: c.Generation,
			}}
			Expect(k8sClient.Status().Update(ctx, c)).To(Succeed())
		}

		It("requests the listener certificate and grants it to the Gateway's namespace", func() {
			update(func(g *hyperspikeiov1.Gitea) {
				g.Spec.Gateway.Certificate = &hyperspikeiov1.GatewayCertificateSpec{Issuer: "letsencrypt"}
			})
			Expect(r.upsertGateway(ctx, gitea)).To(Succeed())

			cert := &certv1.Certificate{}
			Expect(k8sClient.Get(ctx, certKey, cert)).To(Succeed())
			Expect(metav1.IsControlledBy(cert, gitea)).To(BeTrue())
			Expect(cert.Spec.IssuerRef.Name).To(Equal("letsencrypt"))
			grant := &gwv1.ReferenceGrant{}
			Expect(k8sClient.Get(ctx, certKey, grant)).To(Succeed())
			Expect(grant.Spec.From).To(ConsistOf(gwv1.ReferenceGrantFrom{Group: gwv1.GroupName, Kind: "Gateway", Namespace: "gateway-system"}))
			Expect(condition().Reason).To(Equal("CertificatePending"))

			// Steady state: no writes.
			crv, grv := cert.ResourceVersion, grant.ResourceVersion
			Expect(r.upsertGateway(ctx, gitea)).To(Succeed())
			Expect(k8sClient.Get(ctx, certKey, cert)).To(Succeed())
			Expect(k8sClient.Get(ctx, certKey, grant)).To(Succeed())
			Expect(cert.ResourceVersion).To(Equal(crv))
			Expect(grant.ResourceVersion).To(Equal(grv))

			// Issued: the routes are what's pending now.
			markReady(certKey)
			Expect(r.upsertGateway(ctx, gitea)).To(Succeed())
			Expect(condition().Reason).To(Equal("Pending"))

			// A Gateway in Gitea's namespace needs no grant.
			update(func(g *hyperspikeiov1.Gitea) {
				g.Spec.Gateway.ParentRefs = []gwv1.ParentReference{{Name: "local"}}
			})
			Expect(r.upsertGateway(ctx, gitea)).To(Succeed())
			Expect(apierrors.IsNotFound(k8sClient.Get(ctx, certKey, &gwv1.ReferenceGrant{}))).To(BeTrue())

			// Unset, the Certificate goes too.
			update(func(g *hyperspikeiov1.Gitea) { g.Spec.Gateway.Certificate = nil })
			Expect(r.upsertGateway(ctx, gitea)).To(Succeed())
			Expect(apierrors.IsNotFound(k8sClient.Get(ctx, certKey, &certv1.Certificate{}))).To(BeTrue())
		})

		It("creates a BackendTLSPolicy with the CA of Gitea's certificate once it is issued", func() {
			update(func(g *hyperspikeiov1.Gitea) { g.Spec.TLS = true })

			// No in-cluster certificate yet.
			Expect(r.upsertGateway(ctx, gitea)).To(Succeed())
			Expect(condition().Reason).To(Equal("CAPending"))
			Expect(apierrors.IsNotFound(k8sClient.Get(ctx, key, &gwv1.BackendTLSPolicy{}))).To(BeTrue())

			Expect(r.upsertCertificate(ctx, gitea)).To(Succeed())
			markReady(key)
			Expect(k8sClient.Create(ctx, &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Name: name + "-tls", Namespace: DEFAULT},
				Data:       map[string][]byte{"ca.crt": []byte("CA1")},
			})).To(Succeed())
			Expect(r.upsertGateway(ctx, gitea)).To(Succeed())

			ca := &corev1.ConfigMap{}
			Expect(k8sClient.Get(ctx, caKey, ca)).To(Succeed())
			Expect(ca.Data).To(HaveKeyWithValue("ca.crt", "CA1"))
			policy := &gwv1.BackendTLSPolicy{}
			Expect(k8sClient.Get(ctx, key, policy)).To(Succeed())
			Expect(metav1.IsControlledBy(policy, gitea)).To(BeTrue())
			Expect(condition().Message).To(ContainSubstring("BackendTLSPolicy"))

			// Steady state: no writes.
			prv := policy.ResourceVersion
			Expect(r.upsertGateway(ctx, gitea)).To(Succeed())
			Expect(k8sClient.Get(ctx, key, policy)).To(Succeed())
			Expect(policy.ResourceVersion).To(Equal(prv))

			// A rotated CA is copied over.
			s := &corev1.Secret{}
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name + "-tls", Namespace: DEFAULT}, s)).To(Succeed())
			s.Data["ca.crt"] = []byte("CA2")
			Expect(k8sClient.Update(ctx, s)).To(Succeed())
			Expect(r.upsertGateway(ctx, gitea)).To(Succeed())
			Expect(k8sClient.Get(ctx, caKey, ca)).To(Succeed())
			Expect(ca.Data).To(HaveKeyWithValue("ca.crt", "CA2"))

			// The Gateway accepts the policy and the route: ready.
			policy.Status.Ancestors = []gwv1.PolicyAncestorStatus{{
				AncestorRef:    gwv1.ParentReference{Name: sharedGateway, Namespace: ptr.To(gwv1.Namespace("gateway-system"))},
				ControllerName: "example.com/gateway",
				Conditions: []metav1.Condition{{Type: condAccepted, Status: metav1.ConditionTrue, Reason: condAccepted,
					ObservedGeneration: policy.Generation, LastTransitionTime: metav1.Now()}},
			}}
			Expect(k8sClient.Status().Update(ctx, policy)).To(Succeed())
			hr := &gwv1.HTTPRoute{}
			Expect(k8sClient.Get(ctx, key, hr)).To(Succeed())
			hr.Status.Parents = []gwv1.RouteParentStatus{{
				ParentRef:      hr.Spec.ParentRefs[0],
				ControllerName: "example.com/gateway",
				Conditions: []metav1.Condition{
					{Type: condAccepted, Status: metav1.ConditionTrue, Reason: condAccepted, ObservedGeneration: hr.Generation, LastTransitionTime: metav1.Now()},
					{Type: condResolvedRefs, Status: metav1.ConditionTrue, Reason: condResolvedRefs, ObservedGeneration: hr.Generation, LastTransitionTime: metav1.Now()},
				},
			}}
			Expect(k8sClient.Status().Update(ctx, hr)).To(Succeed())
			Expect(r.upsertGateway(ctx, gitea)).To(Succeed())
			Expect(condition().Status).To(Equal(metav1.ConditionTrue))

			// Without spec.tls the policy and CA go.
			update(func(g *hyperspikeiov1.Gitea) { g.Spec.TLS = false })
			Expect(r.upsertGateway(ctx, gitea)).To(Succeed())
			Expect(apierrors.IsNotFound(k8sClient.Get(ctx, key, &gwv1.BackendTLSPolicy{}))).To(BeTrue())
			Expect(apierrors.IsNotFound(k8sClient.Get(ctx, caKey, &corev1.ConfigMap{}))).To(BeTrue())
		})

		It("watches the in-cluster certificate's Secret for the CA", func() {
			Expect(giteaSecretRefs(gitea)).To(BeEmpty())
			gitea.Spec.TLS = true
			Expect(giteaSecretRefs(gitea)).To(ConsistOf(name + "-tls"))
		})
	})

	It("supports v1beta1 ReferenceGrants", func() {
		obj := newReferenceGrant(gatewayV1beta1, types.NamespacedName{Name: "x", Namespace: DEFAULT})
		Expect(obj).To(BeAssignableToTypeOf(&gwv1b1.ReferenceGrant{}))
	})
})
