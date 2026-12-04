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
	"fmt"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"
	gwv1a2 "sigs.k8s.io/gateway-api/apis/v1alpha2"

	hyperv1 "hyperspike.io/forge-operator/api/v1"
)

// conditionGatewayReady reports whether the Gateways accepted the routes of
// spec.gateway, and the certificate and BackendTLSPolicy they depend on.
const conditionGatewayReady = "GatewayReady"

// defaultGatewaySSHPort is the port of the Gateways' SSH listener when
// spec.gateway.ssh.port is unset.
const defaultGatewaySSHPort = 22

// The API versions the operator speaks. gateway-api deprecated its
// SchemeGroupVersion vars for metav1.GroupVersion ones, which the RESTMapper
// and scheme don't take.
var (
	gatewayV1       = schema.GroupVersion{Group: gwv1.GroupName, Version: "v1"}
	gatewayV1beta1  = schema.GroupVersion{Group: gwv1.GroupName, Version: "v1beta1"}
	gatewayV1alpha2 = schema.GroupVersion{Group: gwv1a2.GroupName, Version: "v1alpha2"}
	certManagerV1   = schema.GroupVersion{Group: "cert-manager.io", Version: "v1"}
)

// gatewayAPI records which kinds spec.gateway uses the cluster serves.
type gatewayAPI struct {
	// HTTPRoute is set when HTTPRoute v1 is served.
	HTTPRoute bool
	// GRPCRoute is set when GRPCRoute v1 is served.
	GRPCRoute bool
	// TCPRoute is the served TCPRoute version: gatewayV1,
	// gatewayV1alpha2 (Gateway API before v1.5, experimental channel),
	// or empty when TCPRoute isn't installed.
	TCPRoute schema.GroupVersion
	// BackendTLSPolicy is set when BackendTLSPolicy v1 (Gateway API v1.4+)
	// is served.
	BackendTLSPolicy bool
	// ReferenceGrant is the served ReferenceGrant version: gatewayV1 or
	// gatewayV1beta1, or empty.
	ReferenceGrant schema.GroupVersion
	// Certificate is set when cert-manager's Certificate is served.
	Certificate bool
}

// detectGatewayAPI asks the RESTMapper which kinds are served. A dynamic
// mapper rediscovers on a miss, so CRDs installed after the operator started
// are found.
func detectGatewayAPI(mapper meta.RESTMapper) gatewayAPI {
	served := func(gv schema.GroupVersion, kind string) bool {
		_, err := mapper.RESTMapping(gv.WithKind(kind).GroupKind(), gv.Version)
		return err == nil
	}
	api := gatewayAPI{
		HTTPRoute:        served(gatewayV1, "HTTPRoute"),
		GRPCRoute:        served(gatewayV1, "GRPCRoute"),
		BackendTLSPolicy: served(gatewayV1, "BackendTLSPolicy"),
		Certificate:      served(certManagerV1, "Certificate"),
	}
	switch {
	case served(gatewayV1, "TCPRoute"):
		api.TCPRoute = gatewayV1
	case served(gatewayV1alpha2, "TCPRoute"):
		api.TCPRoute = gatewayV1alpha2
	}
	switch {
	case served(gatewayV1, "ReferenceGrant"):
		api.ReferenceGrant = gatewayV1
	case served(gatewayV1beta1, "ReferenceGrant"):
		api.ReferenceGrant = gatewayV1beta1
	}
	return api
}

// gatewaySSHEnabled reports whether spec.gateway asks for a TCPRoute.
func gatewaySSHEnabled(gitea *hyperv1.Forge) bool {
	return gitea.Spec.Gateway != nil && gitea.Spec.Gateway.SSH != nil && gitea.Spec.Gateway.SSH.Enabled
}

// sshPort is the port Gitea advertises in SSH clone URLs.
func sshPort(gitea *hyperv1.Forge) int32 {
	if gatewaySSHEnabled(gitea) && gitea.Spec.Gateway.SSH.Port != 0 {
		return gitea.Spec.Gateway.SSH.Port
	}
	return defaultGatewaySSHPort
}

// externalHost is the hostname Gitea is reached at from outside the cluster.
func externalHost(gitea *hyperv1.Forge) string {
	if gitea.Spec.Gateway != nil && gitea.Spec.Gateway.Host != "" {
		return gitea.Spec.Gateway.Host
	}
	if gitea.Spec.Ingress.Host != "" {
		return gitea.Spec.Ingress.Host
	}
	return "git.example.com"
}

// withParentDefaults fills in the fields the API server defaults on a
// ParentReference, so a desired route compares equal to the live one.
func withParentDefaults(ref gwv1.ParentReference) gwv1.ParentReference {
	ref = *ref.DeepCopy()
	if ref.Group == nil {
		g := gwv1.Group(gwv1.GroupName)
		ref.Group = &g
	}
	if ref.Kind == nil {
		k := gwv1.Kind("Gateway")
		ref.Kind = &k
	}
	return ref
}

// serviceBackend refers to a port of the Gitea Service, with the fields the
// API server defaults set.
func serviceBackend(gitea *hyperv1.Forge, port int32) gwv1.BackendRef {
	group := gwv1.Group("")
	kind := gwv1.Kind("Service")
	p := port
	weight := int32(1)
	return gwv1.BackendRef{
		BackendObjectReference: gwv1.BackendObjectReference{
			Group: &group,
			Kind:  &kind,
			Name:  gwv1.ObjectName(gitea.Name),
			Port:  &p,
		},
		Weight: &weight,
	}
}

// servicePort returns the port of the Gitea Service with the given name.
func servicePort(gitea *hyperv1.Forge, name string) int32 {
	for _, p := range giteaServicePorts(gitea) {
		if p.Name == name {
			return p.Port
		}
	}
	return 0
}

// giteaHTTPRouteSpec is the desired spec of the HTTPRoute for spec.gateway.
func giteaHTTPRouteSpec(gitea *hyperv1.Forge) gwv1.HTTPRouteSpec {
	gw := gitea.Spec.Gateway
	parents := make([]gwv1.ParentReference, 0, len(gw.ParentRefs))
	for _, ref := range gw.ParentRefs {
		parents = append(parents, withParentDefaults(ref))
	}
	pathType := gwv1.PathMatchPathPrefix
	path := "/"
	return gwv1.HTTPRouteSpec{
		CommonRouteSpec: gwv1.CommonRouteSpec{ParentRefs: parents},
		Hostnames:       []gwv1.Hostname{gwv1.Hostname(gw.Host)},
		Rules: []gwv1.HTTPRouteRule{{
			Matches: []gwv1.HTTPRouteMatch{{Path: &gwv1.HTTPPathMatch{Type: &pathType, Value: &path}}},
			BackendRefs: []gwv1.HTTPBackendRef{{
				BackendRef: serviceBackend(gitea, servicePort(gitea, "http")),
			}},
		}},
	}
}

// giteaTCPRouteSpec is the desired spec of the TCPRoute for
// spec.gateway.ssh. It attaches to the SSH listener of each Gateway in
// parentRefs, so the HTTP listener a parentRef names isn't reused.
func giteaTCPRouteSpec(gitea *hyperv1.Forge) gwv1.TCPRouteSpec {
	gw := gitea.Spec.Gateway
	parents := make([]gwv1.ParentReference, 0, len(gw.ParentRefs))
	for _, ref := range gw.ParentRefs {
		ref = withParentDefaults(ref)
		ref.SectionName = nil
		ref.Port = nil
		if gw.SSH.SectionName != "" {
			s := gwv1.SectionName(gw.SSH.SectionName)
			ref.SectionName = &s
		}
		parents = append(parents, ref)
	}
	return gwv1.TCPRouteSpec{
		CommonRouteSpec: gwv1.CommonRouteSpec{ParentRefs: parents},
		Rules: []gwv1.TCPRouteRule{{
			BackendRefs: []gwv1.BackendRef{serviceBackend(gitea, servicePort(gitea, "ssh"))},
		}},
	}
}

func gatewayRouteName(gitea *hyperv1.Forge) string {
	return gitea.Name
}

// sshRouteName is the TCPRoute's name; it matches the SSH LoadBalancer
// Service, the other way SSH is exposed.
func sshRouteName(gitea *hyperv1.Forge) string {
	return gitea.Name + "-ssh"
}

// newTCPRoute returns an empty TCPRoute object of the served version.
func newTCPRoute(gv schema.GroupVersion, key types.NamespacedName) client.Object {
	objMeta := metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace}
	if gv == gatewayV1alpha2 {
		return &gwv1a2.TCPRoute{ObjectMeta: objMeta}
	}
	return &gwv1.TCPRoute{ObjectMeta: objMeta}
}

// reasonGatewayAPIMissing is the GatewayReady reason when a CRD that
// spec.gateway needs isn't installed.
const reasonGatewayAPIMissing = "GatewayAPIMissing"

// reasonPending is the GatewayReady reason while a Gateway hasn't reported
// on a route or policy yet.
const reasonPending = "Pending"

// gatewayReadiness collects why spec.gateway isn't ready yet. A missing CRD
// is reported before anything that is only pending.
type gatewayReadiness struct {
	missingCRDs []string
	reasons     []string
	messages    []string
}

func (g *gatewayReadiness) missing(message string) {
	g.missingCRDs = append(g.missingCRDs, message)
}

func (g *gatewayReadiness) pending(reason, message string) {
	g.reasons = append(g.reasons, reason)
	g.messages = append(g.messages, message)
}

func (g *gatewayReadiness) condition() (metav1.ConditionStatus, string, string) {
	if len(g.missingCRDs) > 0 {
		return metav1.ConditionFalse, reasonGatewayAPIMissing, g.missingCRDs[0]
	}
	if len(g.reasons) > 0 {
		return metav1.ConditionFalse, g.reasons[0], g.messages[0]
	}
	return metav1.ConditionTrue, "Accepted", "the Gateways accepted the routes"
}

// upsertGateway reconciles the objects for spec.gateway (routes, the
// listener's Certificate and ReferenceGrant, the BackendTLSPolicy), deletes
// the ones it no longer wants, and sets the GatewayReady condition.
func (r *ForgeReconciler) upsertGateway(ctx context.Context, gitea *hyperv1.Forge) error {
	gw := gitea.Spec.Gateway
	// The GatewayReady condition marks an instance that had spec.gateway and
	// may still have its objects. It is removed only once they are deleted,
	// so instances that never used the Gateway API skip discovery entirely.
	if gw == nil && meta.FindStatusCondition(gitea.Status.Conditions, conditionGatewayReady) == nil {
		return nil
	}
	api := detectGatewayAPI(r.RESTMapper())
	ready := &gatewayReadiness{}

	if gw == nil {
		if err := r.deleteGatewayRoutes(ctx, gitea, api, true, true); err != nil {
			return err
		}
		if err := r.reconcileBackendTLS(ctx, gitea, api, ready); err != nil {
			return err
		}
		if err := r.reconcileGatewayCertificate(ctx, gitea, api, ready); err != nil {
			return err
		}
		meta.RemoveStatusCondition(&gitea.Status.Conditions, conditionGatewayReady)
		return nil
	}

	if !api.HTTPRoute {
		r.setGatewayCondition(gitea, metav1.ConditionFalse, reasonGatewayAPIMissing,
			"spec.gateway is set but the Gateway API HTTPRoute CRD (gateway.networking.k8s.io/v1) is not installed")
		return nil
	}

	// The certificate and backend TLS come first: they are what the routes'
	// traffic depends on, so their problems are the ones to report.
	if err := r.reconcileGatewayCertificate(ctx, gitea, api, ready); err != nil {
		return err
	}
	if err := r.reconcileBackendTLS(ctx, gitea, api, ready); err != nil {
		return err
	}

	route := &gwv1.HTTPRoute{ObjectMeta: metav1.ObjectMeta{Name: gatewayRouteName(gitea), Namespace: gitea.Namespace}}
	httpSpec := giteaHTTPRouteSpec(gitea)
	if err := r.upsertOwned(ctx, gitea, route, "HTTPRoute", gw.Annotations, func() { route.Spec = httpSpec }); err != nil {
		return err
	}
	statuses := []routeStatus{{kind: "HTTPRoute", name: route.Name, generation: route.Generation,
		parents: route.Spec.ParentRefs, status: route.Status.RouteStatus}}

	switch {
	case !gatewaySSHEnabled(gitea):
		if err := r.deleteGatewayRoutes(ctx, gitea, api, false, true); err != nil {
			return err
		}
	case api.TCPRoute.Empty():
		ready.missing("spec.gateway.ssh is enabled but the Gateway API TCPRoute CRD is not installed")
	default:
		tcp, err := r.upsertTCPRoute(ctx, gitea, api.TCPRoute)
		if err != nil {
			return err
		}
		statuses = append(statuses, tcp)
	}

	if status, reason, message := routesAccepted(gitea.Namespace, statuses); status != metav1.ConditionTrue {
		ready.pending(reason, message)
	}
	status, reason, message := ready.condition()
	r.setGatewayCondition(gitea, status, reason, message)
	return nil
}

// upsertTCPRoute creates or updates the TCPRoute in the served version and
// returns its status.
func (r *ForgeReconciler) upsertTCPRoute(ctx context.Context, gitea *hyperv1.Forge, gv schema.GroupVersion) (routeStatus, error) {
	key := types.NamespacedName{Name: sshRouteName(gitea), Namespace: gitea.Namespace}
	spec := giteaTCPRouteSpec(gitea)
	obj := newTCPRoute(gv, key)
	err := r.upsertOwned(ctx, gitea, obj, "TCPRoute", gitea.Spec.Gateway.Annotations, func() {
		switch route := obj.(type) {
		case *gwv1.TCPRoute:
			route.Spec = spec
		case *gwv1a2.TCPRoute:
			route.Spec = gwv1a2.TCPRouteSpec{CommonRouteSpec: spec.CommonRouteSpec}
			for _, rule := range spec.Rules {
				route.Spec.Rules = append(route.Spec.Rules, gwv1a2.TCPRouteRule(rule))
			}
		}
	})
	if err != nil {
		return routeStatus{}, err
	}
	st := routeStatus{kind: "TCPRoute", name: key.Name, generation: obj.GetGeneration(), parents: spec.ParentRefs}
	switch route := obj.(type) {
	case *gwv1.TCPRoute:
		st.status = route.Status.RouteStatus
	case *gwv1a2.TCPRoute:
		st.status = route.Status.RouteStatus
	}
	return st, nil
}

// deleteGatewayRoutes deletes the HTTPRoute and/or TCPRoute this Gitea
// controls. Kinds the cluster doesn't serve have nothing to delete.
func (r *ForgeReconciler) deleteGatewayRoutes(ctx context.Context, gitea *hyperv1.Forge, api gatewayAPI, http, tcp bool) error {
	if http && api.HTTPRoute {
		route := &gwv1.HTTPRoute{ObjectMeta: metav1.ObjectMeta{Name: gatewayRouteName(gitea), Namespace: gitea.Namespace}}
		if err := r.deleteControlled(ctx, gitea, route, "HTTPRoute"); err != nil {
			return err
		}
	}
	if tcp && !api.TCPRoute.Empty() {
		route := newTCPRoute(api.TCPRoute, types.NamespacedName{Name: sshRouteName(gitea), Namespace: gitea.Namespace})
		if err := r.deleteControlled(ctx, gitea, route, "TCPRoute"); err != nil {
			return err
		}
	}
	return nil
}

// setGatewayCondition sets GatewayReady, with an event when its status or
// reason changes.
func (r *ForgeReconciler) setGatewayCondition(gitea *hyperv1.Forge,
	status metav1.ConditionStatus, reason, message string) {
	prev := meta.FindStatusCondition(gitea.Status.Conditions, conditionGatewayReady)
	if prev == nil || prev.Status != status || prev.Reason != reason {
		eventType := corev1.EventTypeNormal
		if status != metav1.ConditionTrue {
			eventType = corev1.EventTypeWarning
		}
		r.Recorder.Eventf(gitea, nil, eventType, reason, "GatewayStatus", "%s", message)
	}
	markGitea(gitea, conditionGatewayReady, status, reason, message)
}

// routeStatus is what routesAccepted needs from an HTTPRoute or TCPRoute.
type routeStatus struct {
	kind       string
	name       string
	generation int64
	parents    []gwv1.ParentReference
	status     gwv1.RouteStatus
}

// parentKey identifies a parentRef, with the route's namespace filled in.
func parentKey(ref gwv1.ParentReference, routeNamespace string) string {
	ref = withParentDefaults(ref)
	ns := routeNamespace
	if ref.Namespace != nil {
		ns = string(*ref.Namespace)
	}
	section, port := "", ""
	if ref.SectionName != nil {
		section = string(*ref.SectionName)
	}
	if ref.Port != nil {
		port = fmt.Sprint(*ref.Port)
	}
	return fmt.Sprintf("%s/%s/%s/%s/%s/%s", *ref.Group, *ref.Kind, ns, ref.Name, section, port)
}

// routesAccepted reduces the routes' status to the GatewayReady condition:
// True once every parentRef of every route is Accepted with its references
// resolved, for the route's current generation.
func routesAccepted(namespace string, routes []routeStatus) (metav1.ConditionStatus, string, string) {
	for _, rt := range routes {
		reported := map[string]gwv1.RouteParentStatus{}
		for _, p := range rt.status.Parents {
			reported[parentKey(p.ParentRef, namespace)] = p
		}
		for _, ref := range rt.parents {
			p, ok := reported[parentKey(ref, namespace)]
			if !ok {
				return metav1.ConditionFalse, reasonPending, fmt.Sprintf(
					"%s %s: waiting for Gateway %s to report on the route", rt.kind, rt.name, ref.Name)
			}
			for _, t := range []string{string(gwv1.RouteConditionAccepted), string(gwv1.RouteConditionResolvedRefs)} {
				c := meta.FindStatusCondition(p.Conditions, t)
				if c == nil || c.ObservedGeneration < rt.generation {
					return metav1.ConditionFalse, reasonPending, fmt.Sprintf(
						"%s %s: waiting for Gateway %s to report %s", rt.kind, rt.name, ref.Name, t)
				}
				if c.Status != metav1.ConditionTrue {
					reason := c.Reason
					if reason == "" {
						reason = "Not" + t
					}
					return metav1.ConditionFalse, reason, fmt.Sprintf(
						"%s %s: Gateway %s: %s", rt.kind, rt.name, ref.Name, c.Message)
				}
			}
		}
	}
	return metav1.ConditionTrue, "Accepted", "the Gateways accepted the routes"
}
