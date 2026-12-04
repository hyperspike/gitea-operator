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

	corev1 "k8s.io/api/core/v1"
	netv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"

	hyperv1 "hyperspike.io/forge-operator/api/v1"
)

// +kubebuilder:rbac:groups=networking.k8s.io,resources=networkpolicies,verbs=get;list;watch;create;update;patch;delete

// roleLabel marks pods by what they are, where the shared app.kubernetes.io
// labels don't tell Gitea and runner pods apart.
const (
	roleLabel  = "hyperspike.io/role"
	roleRunner = "runner"
)

// Defaults for NetworkPolicySpec peers.
const (
	nginxNamespace           = "ingress-nginx"
	openShiftIngressLabel    = "network.openshift.io/policy-group"
	zalandoOperatorNamespace = "postgres-operator"
	cnpgOperatorNamespace    = "cnpg-system"
	valkeyOperatorNamespace  = "valkey-operator-system"
	namespaceNameLabel       = "kubernetes.io/metadata.name"
)

// Metrics ports of the database and cache exporters.
const (
	postgresMetricsPort = 9187
	valkeyMetricsPort   = 9121
)

func namespacePeer(name string) netv1.NetworkPolicyPeer {
	return netv1.NetworkPolicyPeer{NamespaceSelector: &metav1.LabelSelector{
		MatchLabels: map[string]string{namespaceNameLabel: name},
	}}
}

// giteaPodSelector selects the Gitea pods of an instance. Runner pods share
// the app.kubernetes.io labels, so they are excluded by role.
func giteaPodSelector(gitea *hyperv1.Gitea) metav1.LabelSelector {
	return metav1.LabelSelector{
		MatchLabels: labels(gitea.Name),
		MatchExpressions: []metav1.LabelSelectorRequirement{{
			Key: roleLabel, Operator: metav1.LabelSelectorOpNotIn, Values: []string{roleRunner},
		}},
	}
}

// ingressPeers returns spec.networkPolicy.ingressFrom, or the default for the
// Ingress class; ok is false when the class has no default. Gateway
// implementations run their proxies in no standard place, so spec.gateway
// has no default.
func ingressPeers(gitea *hyperv1.Gitea) (peers []netv1.NetworkPolicyPeer, ok bool) {
	if np := gitea.Spec.NetworkPolicy; len(np.IngressFrom) > 0 {
		return np.IngressFrom, true
	}
	if gitea.Spec.Gateway != nil {
		return nil, false
	}
	switch gitea.Spec.Ingress.ClassName {
	case "", defaultIngressClass:
		return []netv1.NetworkPolicyPeer{namespacePeer(nginxNamespace)}, true
	case openShiftIngressClass:
		return []netv1.NetworkPolicyPeer{{NamespaceSelector: &metav1.LabelSelector{
			MatchLabels: map[string]string{openShiftIngressLabel: "ingress"},
		}}}, true
	}
	return nil, false
}

func metricsPeers(gitea *hyperv1.Gitea) []netv1.NetworkPolicyPeer {
	if np := gitea.Spec.NetworkPolicy; len(np.MetricsFrom) > 0 {
		return np.MetricsFrom
	}
	return []netv1.NetworkPolicyPeer{{NamespaceSelector: &metav1.LabelSelector{}}}
}

func operatorPeers(gitea *hyperv1.Gitea, defaultNamespace string) []netv1.NetworkPolicyPeer {
	if np := gitea.Spec.NetworkPolicy; len(np.OperatorsFrom) > 0 {
		return np.OperatorsFrom
	}
	return []netv1.NetworkPolicyPeer{namespacePeer(defaultNamespace)}
}

func namedPort(name string) []netv1.NetworkPolicyPort {
	tcp := corev1.ProtocolTCP
	p := intstr.FromString(name)
	return []netv1.NetworkPolicyPort{{Protocol: &tcp, Port: &p}}
}

func numberedPort(n int) []netv1.NetworkPolicyPort {
	tcp := corev1.ProtocolTCP
	p := intstr.FromInt(n)
	return []netv1.NetworkPolicyPort{{Protocol: &tcp, Port: &p}}
}

// giteaNetworkPolicy admits the clients of Gitea's HTTP and SSH ports.
func giteaNetworkPolicy(gitea *hyperv1.Gitea, operatorNamespace string) *netv1.NetworkPolicy {
	np := gitea.Spec.NetworkPolicy
	runners := netv1.NetworkPolicyPeer{
		NamespaceSelector: &metav1.LabelSelector{},
		PodSelector:       &metav1.LabelSelector{MatchLabels: map[string]string{roleLabel: roleRunner}},
	}
	ingress, _ := ingressPeers(gitea)

	httpFrom := append([]netv1.NetworkPolicyPeer{}, ingress...)
	httpFrom = append(httpFrom, runners, woodpeckerPeer())
	if operatorNamespace != "" {
		httpFrom = append(httpFrom, namespacePeer(operatorNamespace))
	}
	httpFrom = append(httpFrom, np.ClientsFrom...)
	rules := []netv1.NetworkPolicyIngressRule{{Ports: namedPort("http"), From: httpFrom}}

	if gitea.Spec.ExternalSSH {
		// The LoadBalancer's clients are outside the cluster: allow all.
		rules = append(rules, netv1.NetworkPolicyIngressRule{Ports: namedPort("ssh")})
	} else {
		sshFrom := append([]netv1.NetworkPolicyPeer{runners}, np.ClientsFrom...)
		if gatewaySSHEnabled(gitea) {
			// The Gateway's proxies forward SSH through the TCPRoute.
			sshFrom = append(sshFrom, ingress...)
		}
		rules = append(rules, netv1.NetworkPolicyIngressRule{Ports: namedPort("ssh"), From: sshFrom})
	}
	if gitea.Spec.Prometheus {
		// Gitea serves /metrics on its HTTP port.
		rules = append(rules, netv1.NetworkPolicyIngressRule{Ports: namedPort("http"), From: metricsPeers(gitea)})
	}
	return &netv1.NetworkPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: gitea.Name, Namespace: gitea.Namespace, Labels: labels(gitea.Name)},
		Spec: netv1.NetworkPolicySpec{
			PodSelector: giteaPodSelector(gitea),
			PolicyTypes: []netv1.PolicyType{netv1.PolicyTypeIngress},
			Ingress:     rules,
		},
	}
}

// woodpeckerPeer is the Woodpecker servers, in any namespace, which call
// Gitea's API and keep their database on its Postgres cluster.
func woodpeckerPeer() netv1.NetworkPolicyPeer {
	return netv1.NetworkPolicyPeer{
		NamespaceSelector: &metav1.LabelSelector{},
		PodSelector:       &metav1.LabelSelector{MatchLabels: map[string]string{roleLabel: roleWoodpecker}},
	}
}

// backendNetworkPolicy admits Gitea, the backend's own pods (replication)
// and the operator managing it to a database or cache, plus Prometheus on
// its metrics port. extra are further clients.
func backendNetworkPolicy(gitea *hyperv1.Gitea, name string, pods map[string]string,
	operatorNamespace string, metricsPort int, extra ...netv1.NetworkPolicyPeer) *netv1.NetworkPolicy {
	gp := giteaPodSelector(gitea)
	operators := operatorPeers(gitea, operatorNamespace)
	from := make([]netv1.NetworkPolicyPeer, 0, 2+len(operators)+len(extra))
	from = append(from,
		netv1.NetworkPolicyPeer{PodSelector: &gp},
		netv1.NetworkPolicyPeer{PodSelector: &metav1.LabelSelector{MatchLabels: pods}},
	)
	from = append(from, operators...)
	from = append(from, extra...)
	rules := []netv1.NetworkPolicyIngressRule{{From: from}}
	if gitea.Spec.Prometheus {
		rules = append(rules, netv1.NetworkPolicyIngressRule{Ports: numberedPort(metricsPort), From: metricsPeers(gitea)})
	}
	return &netv1.NetworkPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: gitea.Namespace, Labels: labels(gitea.Name)},
		Spec: netv1.NetworkPolicySpec{
			PodSelector: metav1.LabelSelector{MatchLabels: pods},
			PolicyTypes: []netv1.PolicyType{netv1.PolicyTypeIngress},
			Ingress:     rules,
		},
	}
}

// databasePods selects the Postgres pods of the instance's database.
func databasePods(gitea *hyperv1.Gitea) (map[string]string, string) {
	if gitea.Spec.Postgres.Provider == "cnpg" {
		return map[string]string{"cnpg.io/cluster": gitea.Name + "-db"}, cnpgOperatorNamespace
	}
	return map[string]string{"cluster-name": gitea.Name + "-" + gitea.Name, "application": "spilo"}, zalandoOperatorNamespace
}

// desiredNetworkPolicies returns the policies for the instance, keyed by name.
// Disabled, it returns none.
func desiredNetworkPolicies(gitea *hyperv1.Gitea, operatorNamespace string) map[string]*netv1.NetworkPolicy {
	out := map[string]*netv1.NetworkPolicy{}
	if gitea.Spec.NetworkPolicy == nil || !gitea.Spec.NetworkPolicy.Enabled {
		return out
	}
	add := func(p *netv1.NetworkPolicy) { out[p.Name] = p }
	add(giteaNetworkPolicy(gitea, operatorNamespace))
	pods, opNS := databasePods(gitea)
	add(backendNetworkPolicy(gitea, gitea.Name+"-db", pods, opNS, postgresMetricsPort, woodpeckerPeer()))
	if gitea.Spec.Valkey {
		add(backendNetworkPolicy(gitea, gitea.Name+"-valkey", map[string]string{
			"app.kubernetes.io/name":     "valkey",
			"app.kubernetes.io/instance": gitea.Name + "-valkey",
		}, valkeyOperatorNamespace, valkeyMetricsPort))
	}
	return out
}

// networkPolicyNames are every policy the operator may create for an
// instance, so disabled ones can be deleted.
func networkPolicyNames(gitea *hyperv1.Gitea) []string {
	return []string{gitea.Name, gitea.Name + "-db", gitea.Name + "-valkey"}
}

// upsertNetworkPolicies creates or updates the instance's NetworkPolicies and
// deletes the ones it no longer wants (all of them when disabled).
func (r *GiteaReconciler) upsertNetworkPolicies(ctx context.Context, gitea *hyperv1.Gitea) error {
	logger := log.FromContext(ctx)
	want := desiredNetworkPolicies(gitea, r.OperatorNamespace)
	if np := gitea.Spec.NetworkPolicy; np != nil && np.Enabled {
		if _, ok := ingressPeers(gitea); !ok {
			if gitea.Spec.Gateway != nil {
				r.Recorder.Eventf(gitea, nil, corev1.EventTypeWarning, "NetworkPolicyIngress", "Reconcile",
					"no default selector for the Gateway's proxies; set spec.networkPolicy.ingressFrom or the Gateway can't reach Gitea")
			} else {
				r.Recorder.Eventf(gitea, nil, corev1.EventTypeWarning, "NetworkPolicyIngress", "Reconcile",
					"no default ingress controller selector for IngressClass %q; set spec.networkPolicy.ingressFrom or the Ingress can't reach Gitea",
					gitea.Spec.Ingress.ClassName)
			}
		}
	}
	for _, name := range networkPolicyNames(gitea) {
		key := types.NamespacedName{Name: name, Namespace: gitea.Namespace}
		existing := &netv1.NetworkPolicy{}
		err := r.Get(ctx, key, existing)
		if err != nil && !apierrors.IsNotFound(err) {
			return err
		}
		found := err == nil
		desired, wanted := want[name]
		switch {
		case !wanted && found:
			// Only delete policies this instance owns.
			if metav1.IsControlledBy(existing, gitea) {
				if err := client.IgnoreNotFound(r.Delete(ctx, existing)); err != nil {
					return err
				}
				logger.Info("deleted network policy", "name", name)
			}
		case wanted && !found:
			if err := controllerutil.SetControllerReference(gitea, desired, r.Scheme); err != nil {
				return err
			}
			if err := r.Create(ctx, desired); err != nil {
				return err
			}
			r.Recorder.Eventf(gitea, nil, corev1.EventTypeNormal, "Created", "NetworkPolicyCreate",
				"NetworkPolicy %s created", name)
		case wanted && found:
			if equality.Semantic.DeepEqual(existing.Spec, desired.Spec) {
				continue
			}
			existing.Spec = desired.Spec
			if err := r.Update(ctx, existing); err != nil {
				return err
			}
			logger.Info("updated network policy", "name", name)
		}
	}
	return nil
}
