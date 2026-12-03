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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"

	hyperspikeiov1 "hyperspike.io/gitea-operator/api/v1"
)

var _ = Describe("NetworkPolicies", func() {
	ctx := context.Background()
	const opNS = "gitea-operator-system"

	instance := func() *hyperspikeiov1.Gitea {
		g := &hyperspikeiov1.Gitea{ObjectMeta: metav1.ObjectMeta{Name: "np", Namespace: DEFAULT}}
		g.Spec.NetworkPolicy = &hyperspikeiov1.NetworkPolicySpec{Enabled: true}
		return g
	}
	nsPeer := func(name string) netv1.NetworkPolicyPeer { return namespacePeer(name) }
	ruleFor := func(p *netv1.NetworkPolicy, port string) []netv1.NetworkPolicyIngressRule {
		var out []netv1.NetworkPolicyIngressRule
		for _, r := range p.Spec.Ingress {
			for _, pp := range r.Ports {
				if pp.Port.String() == port {
					out = append(out, r)
				}
			}
		}
		return out
	}

	It("creates nothing when disabled", func() {
		g := instance()
		g.Spec.NetworkPolicy.Enabled = false
		Expect(desiredNetworkPolicies(g, opNS)).To(BeEmpty())
		g.Spec.NetworkPolicy = nil
		Expect(desiredNetworkPolicies(g, opNS)).To(BeEmpty())
	})

	It("admits the ingress controller, runners and the operator to Gitea's HTTP port", func() {
		p := desiredNetworkPolicies(instance(), opNS)["np"]
		Expect(p.Spec.PolicyTypes).To(Equal([]netv1.PolicyType{netv1.PolicyTypeIngress}), "egress stays open")
		Expect(p.Spec.PodSelector.MatchExpressions).To(ContainElement(HaveField("Key", roleLabel)), "runner pods excluded")

		http := ruleFor(p, "http")
		Expect(http).To(HaveLen(1))
		Expect(http[0].From).To(ContainElements(nsPeer(nginxNamespace), nsPeer(opNS)))
		Expect(http[0].From).To(ContainElement(HaveField("PodSelector.MatchLabels", HaveKeyWithValue(roleLabel, roleRunner))))

		ssh := ruleFor(p, "ssh")
		Expect(ssh).To(HaveLen(1))
		Expect(ssh[0].From).To(HaveLen(1), "only runners by default")
	})

	It("opens SSH to everyone with externalSSH", func() {
		g := instance()
		g.Spec.ExternalSSH = true
		ssh := ruleFor(desiredNetworkPolicies(g, opNS)["np"], "ssh")
		Expect(ssh).To(HaveLen(1))
		Expect(ssh[0].From).To(BeEmpty())
	})

	It("defaults the ingress controller by class, and uses ingressFrom and clientsFrom", func() {
		g := instance()
		g.Spec.Ingress.ClassName = openShiftIngressClass
		peers, ok := ingressPeers(g)
		Expect(ok).To(BeTrue())
		Expect(peers[0].NamespaceSelector.MatchLabels).To(HaveKeyWithValue(openShiftIngressLabel, "ingress"))

		g.Spec.Ingress.ClassName = "traefik"
		_, ok = ingressPeers(g)
		Expect(ok).To(BeFalse())

		g.Spec.NetworkPolicy.IngressFrom = []netv1.NetworkPolicyPeer{nsPeer("traefik")}
		g.Spec.NetworkPolicy.ClientsFrom = []netv1.NetworkPolicyPeer{nsPeer("woodpecker")}
		p := desiredNetworkPolicies(g, opNS)["np"]
		Expect(ruleFor(p, "http")[0].From).To(ContainElements(nsPeer("traefik"), nsPeer("woodpecker")))
		Expect(ruleFor(p, "ssh")[0].From).To(ContainElement(nsPeer("woodpecker")))
	})

	It("admits Gitea, the cluster's own pods and its operator to the database", func() {
		p := desiredNetworkPolicies(instance(), opNS)["np-db"]
		Expect(p.Spec.PodSelector.MatchLabels).To(Equal(map[string]string{"cluster-name": "np-np", "application": "spilo"}))
		from := p.Spec.Ingress[0].From
		Expect(p.Spec.Ingress[0].Ports).To(BeEmpty(), "all ports, for replication and the operator")
		Expect(from).To(ContainElement(nsPeer(zalandoOperatorNamespace)))
		Expect(from).To(ContainElement(HaveField("PodSelector.MatchLabels", HaveKeyWithValue("cluster-name", "np-np"))))
		Expect(from).To(ContainElement(HaveField("PodSelector.MatchLabels", HaveKeyWithValue("app.kubernetes.io/instance", "np"))))

		g := instance()
		g.Spec.Postgres.Provider = "cnpg"
		cnpg := desiredNetworkPolicies(g, opNS)["np-db"]
		Expect(cnpg.Spec.PodSelector.MatchLabels).To(Equal(map[string]string{"cnpg.io/cluster": "np-db"}))
		Expect(cnpg.Spec.Ingress[0].From).To(ContainElement(nsPeer(cnpgOperatorNamespace)))
	})

	It("covers Valkey only when enabled, and metrics only with prometheus", func() {
		g := instance()
		Expect(desiredNetworkPolicies(g, opNS)).NotTo(HaveKey("np-valkey"))
		g.Spec.Valkey = true
		g.Spec.Prometheus = true
		g.Spec.NetworkPolicy.OperatorsFrom = []netv1.NetworkPolicyPeer{nsPeer("operators")}
		all := desiredNetworkPolicies(g, opNS)
		Expect(all).To(HaveKey("np-valkey"))
		Expect(all["np-valkey"].Spec.Ingress[0].From).To(ContainElement(nsPeer("operators")))
		Expect(all["np-valkey"].Spec.Ingress[0].From).NotTo(ContainElement(nsPeer(valkeyOperatorNamespace)))
		Expect(ruleFor(all["np-valkey"], "9121")).To(HaveLen(1))
		Expect(ruleFor(all["np-db"], "9187")).To(HaveLen(1))
		Expect(ruleFor(all["np"], "http")).To(HaveLen(2), "ingress rule and metrics rule")
	})

	It("labels runner pods with their role, outside the immutable selector", func() {
		runner := &hyperspikeiov1.Runner{ObjectMeta: metav1.ObjectMeta{Name: "r", Namespace: DEFAULT}, Spec: hyperspikeiov1.RunnerSpec{Replicas: new(int32(1))}}
		sts := runnerStatefulSet(runner, testTarget("http://git"))
		Expect(sts.Spec.Template.Labels).To(HaveKeyWithValue(roleLabel, roleRunner))
		Expect(sts.Spec.Selector.MatchLabels).NotTo(HaveKey(roleLabel))
	})

	It("creates, updates and deletes the policies", func() {
		const name = "np-reconcile"
		newGitea(ctx, name)
		g := &hyperspikeiov1.Gitea{}
		key := types.NamespacedName{Name: name, Namespace: DEFAULT}
		Expect(k8sClient.Get(ctx, key, g)).To(Succeed())
		DeferCleanup(func() {
			for _, n := range networkPolicyNames(g) {
				cleanup(ctx, &netv1.NetworkPolicy{ObjectMeta: metav1.ObjectMeta{Name: n, Namespace: DEFAULT}})
			}
			cleanup(ctx, g)
		})
		r := &GiteaReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: events.NewFakeRecorder(20), OperatorNamespace: opNS}

		g.Spec.NetworkPolicy = &hyperspikeiov1.NetworkPolicySpec{Enabled: true}
		Expect(r.upsertNetworkPolicies(ctx, g)).To(Succeed())
		p := &netv1.NetworkPolicy{}
		Expect(k8sClient.Get(ctx, key, p)).To(Succeed())
		Expect(metav1.IsControlledBy(p, g)).To(BeTrue())
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name + "-db", Namespace: DEFAULT}, &netv1.NetworkPolicy{})).To(Succeed())

		g.Spec.ExternalSSH = true
		Expect(r.upsertNetworkPolicies(ctx, g)).To(Succeed())
		Expect(k8sClient.Get(ctx, key, p)).To(Succeed())
		Expect(ruleFor(p, "ssh")[0].From).To(BeEmpty())

		rv := p.ResourceVersion
		Expect(r.upsertNetworkPolicies(ctx, g)).To(Succeed())
		Expect(k8sClient.Get(ctx, key, p)).To(Succeed())
		Expect(p.ResourceVersion).To(Equal(rv), "no write when unchanged")

		g.Spec.NetworkPolicy.Enabled = false
		Expect(r.upsertNetworkPolicies(ctx, g)).To(Succeed())
		Expect(k8sClient.Get(ctx, key, &netv1.NetworkPolicy{})).NotTo(Succeed())
	})
})
