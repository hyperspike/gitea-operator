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
	netv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	"k8s.io/utils/ptr"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	hyperspikeiov1 "hyperspike.io/forge-operator/api/v1"
)

// Names shared by the Gateway API specs.
const (
	testGatewayHost  = "git.example.org"
	sharedGateway    = "shared"
	condAccepted     = "Accepted"
	condResolvedRefs = "ResolvedRefs"
)

var _ = Describe("Gitea Gateway API", func() {
	ctx := context.Background()

	gatewaySpec := func() *hyperspikeiov1.GatewaySpec {
		return &hyperspikeiov1.GatewaySpec{
			ParentRefs: []gwv1.ParentReference{{
				Name:        sharedGateway,
				Namespace:   ptr.To(gwv1.Namespace("gateway-system")),
				SectionName: ptr.To(gwv1.SectionName("https")),
			}},
			Host: testGatewayHost,
		}
	}
	withGateway := func(name string) *hyperspikeiov1.Gitea {
		g := &hyperspikeiov1.Gitea{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: DEFAULT}}
		g.Spec.Gateway = gatewaySpec()
		return g
	}

	Describe("desired routes", func() {
		It("routes the host to the Service's http port", func() {
			spec := giteaHTTPRouteSpec(withGateway("gw"))
			Expect(spec.Hostnames).To(ConsistOf(gwv1.Hostname(testGatewayHost)))
			Expect(spec.ParentRefs).To(HaveLen(1))
			Expect(*spec.ParentRefs[0].Kind).To(BeEquivalentTo("Gateway"))
			Expect(*spec.ParentRefs[0].SectionName).To(BeEquivalentTo("https"))
			backend := spec.Rules[0].BackendRefs[0]
			Expect(backend.Name).To(BeEquivalentTo("gw"))
			Expect(*backend.Port).To(BeEquivalentTo(80))
		})

		It("uses the HTTPS port when Gitea serves TLS", func() {
			g := withGateway("gw")
			g.Spec.TLS = true
			Expect(*giteaHTTPRouteSpec(g).Rules[0].BackendRefs[0].Port).To(BeEquivalentTo(443))
		})

		It("attaches SSH to the SSH listener instead of the HTTP one", func() {
			g := withGateway("gw")
			g.Spec.Gateway.SSH = &hyperspikeiov1.GatewaySSHSpec{Enabled: true, SectionName: "ssh"}
			spec := giteaTCPRouteSpec(g)
			Expect(*spec.ParentRefs[0].SectionName).To(BeEquivalentTo("ssh"))
			Expect(*spec.ParentRefs[0].Namespace).To(BeEquivalentTo("gateway-system"))
			Expect(*spec.Rules[0].BackendRefs[0].Port).To(BeEquivalentTo(22))

			g.Spec.Gateway.SSH.SectionName = ""
			Expect(giteaTCPRouteSpec(g).ParentRefs[0].SectionName).To(BeNil())
		})

		It("configures Gitea's URLs from the gateway host and SSH port", func() {
			g := withGateway("gw")
			g.Spec.Gateway.SSH = &hyperspikeiov1.GatewaySSHSpec{Enabled: true, Port: 2222}
			cfg := serverSvc(g)
			Expect(cfg).To(ContainSubstring("ROOT_URL=https://git.example.org\n"))
			Expect(cfg).To(ContainSubstring("SSH_DOMAIN=git.example.org\n"))
			Expect(cfg).To(ContainSubstring("SSH_PORT=2222\n"))

			g.Spec.SSHHostname = "ssh.example.org"
			g.Spec.Gateway.SSH.Enabled = false
			cfg = serverSvc(g)
			Expect(cfg).To(ContainSubstring("SSH_DOMAIN=ssh.example.org\n"))
			Expect(cfg).To(ContainSubstring("SSH_PORT=22\n"))
		})
	})

	Describe("network policy", func() {
		It("has no default Gateway peers, and admits ingressFrom to SSH with a TCPRoute", func() {
			g := withGateway("gw")
			g.Spec.NetworkPolicy = &hyperspikeiov1.NetworkPolicySpec{Enabled: true}
			_, ok := ingressPeers(g)
			Expect(ok).To(BeFalse())

			proxies := namespacePeer("envoy-gateway-system")
			g.Spec.NetworkPolicy.IngressFrom = []netv1.NetworkPolicyPeer{proxies}
			g.Spec.Gateway.SSH = &hyperspikeiov1.GatewaySSHSpec{Enabled: true}
			np := giteaNetworkPolicy(g, "")
			Expect(np.Spec.Ingress[0].From).To(ContainElement(proxies))
			Expect(np.Spec.Ingress[1].From).To(ContainElement(proxies))

			g.Spec.Gateway.SSH.Enabled = false
			np = giteaNetworkPolicy(g, "")
			Expect(np.Spec.Ingress[1].From).NotTo(ContainElement(proxies))
		})
	})

	Describe("route status", func() {
		parent := gwv1.ParentReference{Name: sharedGateway}
		route := func(conds ...metav1.Condition) routeStatus {
			st := routeStatus{kind: "HTTPRoute", name: "gw", generation: 2, parents: []gwv1.ParentReference{parent}}
			if conds != nil {
				st.status.Parents = []gwv1.RouteParentStatus{{
					ParentRef:      withParentDefaults(gwv1.ParentReference{Name: sharedGateway, Namespace: ptr.To(gwv1.Namespace(DEFAULT))}),
					ControllerName: "example.com/gateway",
					Conditions:     conds,
				}}
			}
			return st
		}
		cond := func(t string, s metav1.ConditionStatus, gen int64) metav1.Condition {
			return metav1.Condition{Type: t, Status: s, Reason: "R" + string(s), Message: "m", ObservedGeneration: gen}
		}

		It("is pending until the Gateway reports on the current generation", func() {
			status, reason, _ := routesAccepted(DEFAULT, []routeStatus{route()})
			Expect(status).To(Equal(metav1.ConditionFalse))
			Expect(reason).To(Equal("Pending"))

			status, reason, _ = routesAccepted(DEFAULT, []routeStatus{route(
				cond(condAccepted, metav1.ConditionTrue, 1), cond(condResolvedRefs, metav1.ConditionTrue, 1))})
			Expect(status).To(Equal(metav1.ConditionFalse))
			Expect(reason).To(Equal("Pending"))
		})

		It("reports the Gateway's reason when it rejects the route", func() {
			status, reason, msg := routesAccepted(DEFAULT, []routeStatus{route(
				cond(condAccepted, metav1.ConditionFalse, 2), cond(condResolvedRefs, metav1.ConditionTrue, 2))})
			Expect(status).To(Equal(metav1.ConditionFalse))
			Expect(reason).To(Equal("RFalse"))
			Expect(msg).To(ContainSubstring("HTTPRoute gw"))
		})

		It("is true once every parent accepted the route", func() {
			status, _, _ := routesAccepted(DEFAULT, []routeStatus{route(
				cond(condAccepted, metav1.ConditionTrue, 2), cond(condResolvedRefs, metav1.ConditionTrue, 2))})
			Expect(status).To(Equal(metav1.ConditionTrue))
		})
	})

	Describe("CRD detection", func() {
		mapper := func(gvs ...schema.GroupVersion) meta.RESTMapper {
			m := meta.NewDefaultRESTMapper(nil)
			for _, gv := range gvs {
				m.Add(gv.WithKind("TCPRoute"), meta.RESTScopeNamespace)
				if gv == gatewayV1 {
					m.Add(gv.WithKind("HTTPRoute"), meta.RESTScopeNamespace)
				}
			}
			return m
		}

		It("prefers TCPRoute v1 and falls back to v1alpha2", func() {
			Expect(detectGatewayAPI(mapper())).To(Equal(gatewayAPI{}))
			Expect(detectGatewayAPI(mapper(gatewayV1))).To(
				Equal(gatewayAPI{HTTPRoute: true, TCPRoute: gatewayV1}))
			Expect(detectGatewayAPI(mapper(gatewayV1, gatewayV1alpha2)).TCPRoute).To(
				Equal(gatewayV1))
			m := meta.NewDefaultRESTMapper(nil)
			m.Add(gatewayV1.WithKind("HTTPRoute"), meta.RESTScopeNamespace)
			m.Add(gatewayV1alpha2.WithKind("TCPRoute"), meta.RESTScopeNamespace)
			Expect(detectGatewayAPI(m).TCPRoute).To(Equal(gatewayV1alpha2))
		})
	})

	Describe("validation", func() {
		It("rejects ingress and gateway together", func() {
			g := withGateway("gw-both")
			g.Spec.Ingress.Host = testGatewayHost
			err := k8sClient.Create(ctx, g)
			Expect(apierrors.IsInvalid(err)).To(BeTrue(), "%v", err)
			Expect(err.Error()).To(ContainSubstring("mutually exclusive"))
		})

		It("requires a parentRef and a host", func() {
			g := withGateway("gw-empty")
			g.Spec.Gateway.ParentRefs = nil
			g.Spec.Gateway.Host = ""
			Expect(apierrors.IsInvalid(k8sClient.Create(ctx, g))).To(BeTrue())
		})
	})

	Describe("reconcile", func() {
		const name = "gw-routes"
		key := types.NamespacedName{Name: name, Namespace: DEFAULT}
		sshKey := types.NamespacedName{Name: name + "-ssh", Namespace: DEFAULT}
		var (
			r     *GiteaReconciler
			gitea *hyperspikeiov1.Gitea
		)

		BeforeEach(func() {
			r = &GiteaReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: events.NewFakeRecorder(50)}
			newGitea(ctx, name)
			gitea = &hyperspikeiov1.Gitea{}
			Expect(k8sClient.Get(ctx, key, gitea)).To(Succeed())
		})
		AfterEach(func() {
			cleanup(ctx, &gwv1.HTTPRoute{ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: DEFAULT}})
			cleanup(ctx, &gwv1.TCPRoute{ObjectMeta: metav1.ObjectMeta{Name: sshKey.Name, Namespace: DEFAULT}})
			cleanup(ctx, &netv1.Ingress{ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: DEFAULT}})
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

		It("creates the routes, tracks their acceptance and removes them", func() {
			// An Ingress from before the switch to the Gateway API.
			Expect(r.upsertGiteaIngress(ctx, gitea)).To(Succeed())
			Expect(k8sClient.Get(ctx, key, &netv1.Ingress{})).To(Succeed())

			update(func(g *hyperspikeiov1.Gitea) {
				g.Spec.Gateway = gatewaySpec()
				g.Spec.Gateway.Annotations = map[string]string{"example.com/a": "b"}
				g.Spec.Gateway.SSH = &hyperspikeiov1.GatewaySSHSpec{Enabled: true, SectionName: "ssh"}
			})
			Expect(r.upsertGiteaIngress(ctx, gitea)).To(Succeed())
			Expect(apierrors.IsNotFound(k8sClient.Get(ctx, key, &netv1.Ingress{}))).To(BeTrue())

			Expect(r.upsertGateway(ctx, gitea)).To(Succeed())
			hr := &gwv1.HTTPRoute{}
			Expect(k8sClient.Get(ctx, key, hr)).To(Succeed())
			Expect(metav1.IsControlledBy(hr, gitea)).To(BeTrue())
			Expect(hr.Annotations).To(HaveKeyWithValue("example.com/a", "b"))
			tr := &gwv1.TCPRoute{}
			Expect(k8sClient.Get(ctx, sshKey, tr)).To(Succeed())
			Expect(*tr.Spec.ParentRefs[0].SectionName).To(BeEquivalentTo("ssh"))
			Expect(condition()).NotTo(BeNil())
			Expect(condition().Reason).To(Equal("Pending"))

			// The desired routes carry the API server's defaults: a steady
			// state reconcile doesn't write them.
			hrv, trv := hr.ResourceVersion, tr.ResourceVersion
			Expect(r.upsertGateway(ctx, gitea)).To(Succeed())
			Expect(k8sClient.Get(ctx, key, hr)).To(Succeed())
			Expect(k8sClient.Get(ctx, sshKey, tr)).To(Succeed())
			Expect(hr.ResourceVersion).To(Equal(hrv))
			Expect(tr.ResourceVersion).To(Equal(trv))

			// The Gateway implementation accepts both routes.
			accepted := func(ref gwv1.ParentReference, gen int64) gwv1.RouteParentStatus {
				return gwv1.RouteParentStatus{
					ParentRef:      ref,
					ControllerName: "example.com/gateway",
					Conditions: []metav1.Condition{
						{Type: condAccepted, Status: metav1.ConditionTrue, Reason: condAccepted, ObservedGeneration: gen, LastTransitionTime: metav1.Now()},
						{Type: condResolvedRefs, Status: metav1.ConditionTrue, Reason: condResolvedRefs, ObservedGeneration: gen, LastTransitionTime: metav1.Now()},
					},
				}
			}
			hr.Status.Parents = []gwv1.RouteParentStatus{accepted(hr.Spec.ParentRefs[0], hr.Generation)}
			Expect(k8sClient.Status().Update(ctx, hr)).To(Succeed())
			tr.Status.Parents = []gwv1.RouteParentStatus{accepted(tr.Spec.ParentRefs[0], tr.Generation)}
			Expect(k8sClient.Status().Update(ctx, tr)).To(Succeed())
			Expect(r.upsertGateway(ctx, gitea)).To(Succeed())
			Expect(condition().Status).To(Equal(metav1.ConditionTrue))

			// Disabling SSH removes the TCPRoute; removing the annotation
			// removes it from the HTTPRoute.
			update(func(g *hyperspikeiov1.Gitea) {
				g.Spec.Gateway.SSH.Enabled = false
				g.Spec.Gateway.Annotations = nil
			})
			Expect(r.upsertGateway(ctx, gitea)).To(Succeed())
			Expect(apierrors.IsNotFound(k8sClient.Get(ctx, sshKey, &gwv1.TCPRoute{}))).To(BeTrue())
			Expect(k8sClient.Get(ctx, key, hr)).To(Succeed())
			Expect(hr.Annotations).NotTo(HaveKey("example.com/a"))

			// Removing spec.gateway removes the HTTPRoute and the condition.
			update(func(g *hyperspikeiov1.Gitea) { g.Spec.Gateway = nil })
			Expect(r.upsertGateway(ctx, gitea)).To(Succeed())
			Expect(apierrors.IsNotFound(k8sClient.Get(ctx, key, &gwv1.HTTPRoute{}))).To(BeTrue())
			Expect(condition()).To(BeNil())
		})

		It("leaves routes it didn't create alone", func() {
			foreign := &gwv1.HTTPRoute{
				ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: DEFAULT},
				Spec:       gwv1.HTTPRouteSpec{CommonRouteSpec: gwv1.CommonRouteSpec{ParentRefs: []gwv1.ParentReference{{Name: "other"}}}},
			}
			Expect(k8sClient.Create(ctx, foreign)).To(Succeed())
			Expect(r.upsertGateway(ctx, gitea)).To(Succeed())
			Expect(k8sClient.Get(ctx, key, &gwv1.HTTPRoute{})).To(Succeed())
		})
	})
})
