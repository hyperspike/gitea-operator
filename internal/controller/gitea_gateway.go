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
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"
	gwv1a2 "sigs.k8s.io/gateway-api/apis/v1alpha2"

	hyperv1 "hyperspike.io/gitea-operator/api/v1"
)

// conditionGatewayReady reports whether the Gateways accepted the routes of
// spec.gateway.
const conditionGatewayReady = "GatewayReady"

// defaultGatewaySSHPort is the port of the Gateways' SSH listener when
// spec.gateway.ssh.port is unset.
const defaultGatewaySSHPort = 22

// The Gateway API versions the operator speaks. gateway-api deprecated its
// SchemeGroupVersion vars for metav1.GroupVersion ones, which the RESTMapper
// and scheme don't take.
var (
	gatewayV1       = schema.GroupVersion{Group: gwv1.GroupName, Version: "v1"}
	gatewayV1alpha2 = schema.GroupVersion{Group: gwv1a2.GroupName, Version: "v1alpha2"}
)

// gatewayAPI records which Gateway API route kinds the cluster serves.
type gatewayAPI struct {
	// HTTPRoute is set when HTTPRoute v1 is served.
	HTTPRoute bool
	// TCPRoute is the served TCPRoute version: gatewayV1,
	// gatewayV1alpha2 (Gateway API before v1.5, experimental channel),
	// or empty when TCPRoute isn't installed.
	TCPRoute schema.GroupVersion
}

// detectGatewayAPI asks the RESTMapper which route kinds are served. A
// dynamic mapper rediscovers on a miss, so CRDs installed after the operator
// started are found.
func detectGatewayAPI(mapper meta.RESTMapper) gatewayAPI {
	served := func(gv schema.GroupVersion, kind string) bool {
		_, err := mapper.RESTMapping(gv.WithKind(kind).GroupKind(), gv.Version)
		return err == nil
	}
	api := gatewayAPI{HTTPRoute: served(gatewayV1, "HTTPRoute")}
	switch {
	case served(gatewayV1, "TCPRoute"):
		api.TCPRoute = gatewayV1
	case served(gatewayV1alpha2, "TCPRoute"):
		api.TCPRoute = gatewayV1alpha2
	}
	return api
}

// gatewaySSHEnabled reports whether spec.gateway asks for a TCPRoute.
func gatewaySSHEnabled(gitea *hyperv1.Gitea) bool {
	return gitea.Spec.Gateway != nil && gitea.Spec.Gateway.SSH != nil && gitea.Spec.Gateway.SSH.Enabled
}

// sshPort is the port Gitea advertises in SSH clone URLs.
func sshPort(gitea *hyperv1.Gitea) int32 {
	if gatewaySSHEnabled(gitea) && gitea.Spec.Gateway.SSH.Port != 0 {
		return gitea.Spec.Gateway.SSH.Port
	}
	return defaultGatewaySSHPort
}

// externalHost is the hostname Gitea is reached at from outside the cluster.
func externalHost(gitea *hyperv1.Gitea) string {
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
func serviceBackend(gitea *hyperv1.Gitea, port int32) gwv1.BackendRef {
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
func servicePort(gitea *hyperv1.Gitea, name string) int32 {
	for _, p := range giteaServicePorts(gitea) {
		if p.Name == name {
			return p.Port
		}
	}
	return 0
}

// giteaHTTPRouteSpec is the desired spec of the HTTPRoute for spec.gateway.
func giteaHTTPRouteSpec(gitea *hyperv1.Gitea) gwv1.HTTPRouteSpec {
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
func giteaTCPRouteSpec(gitea *hyperv1.Gitea) gwv1.TCPRouteSpec {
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

func gatewayRouteName(gitea *hyperv1.Gitea) string {
	return gitea.Name
}

// sshRouteName is the TCPRoute's name; it matches the SSH LoadBalancer
// Service, the other way SSH is exposed.
func sshRouteName(gitea *hyperv1.Gitea) string {
	return gitea.Name + "-ssh"
}

// newTCPRoute returns an empty TCPRoute object of the served version.
func newTCPRoute(gv schema.GroupVersion, key types.NamespacedName) client.Object {
	meta := metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace}
	if gv == gatewayV1alpha2 {
		return &gwv1a2.TCPRoute{ObjectMeta: meta}
	}
	return &gwv1.TCPRoute{ObjectMeta: meta}
}

// upsertGateway reconciles the routes for spec.gateway, deletes the ones it
// no longer wants, and sets the GatewayReady condition.
func (r *GiteaReconciler) upsertGateway(ctx context.Context, gitea *hyperv1.Gitea) error {
	gw := gitea.Spec.Gateway
	// The GatewayReady condition marks an instance that had spec.gateway and
	// may still have routes. It is removed only once they are deleted, so
	// instances that never used the Gateway API skip discovery entirely.
	if gw == nil && meta.FindStatusCondition(gitea.Status.Conditions, conditionGatewayReady) == nil {
		return nil
	}
	api := detectGatewayAPI(r.RESTMapper())

	if gw == nil {
		if err := r.deleteGatewayRoutes(ctx, gitea, api, true, true); err != nil {
			return err
		}
		meta.RemoveStatusCondition(&gitea.Status.Conditions, conditionGatewayReady)
		return r.Status().Update(ctx, gitea)
	}

	if !api.HTTPRoute {
		return r.setGatewayCondition(ctx, gitea, metav1.ConditionFalse, "GatewayAPIMissing",
			"spec.gateway is set but the Gateway API HTTPRoute CRD (gateway.networking.k8s.io/v1) is not installed")
	}
	if gatewaySSHEnabled(gitea) && api.TCPRoute.Empty() {
		if _, err := r.upsertHTTPRoute(ctx, gitea); err != nil {
			return err
		}
		return r.setGatewayCondition(ctx, gitea, metav1.ConditionFalse, "GatewayAPIMissing",
			"spec.gateway.ssh is enabled but the Gateway API TCPRoute CRD is not installed")
	}

	route, err := r.upsertHTTPRoute(ctx, gitea)
	if err != nil {
		return err
	}
	statuses := []routeStatus{{kind: "HTTPRoute", name: route.Name, generation: route.Generation,
		parents: route.Spec.ParentRefs, status: route.Status.RouteStatus}}

	if gatewaySSHEnabled(gitea) {
		tcp, err := r.upsertTCPRoute(ctx, gitea, api.TCPRoute)
		if err != nil {
			return err
		}
		statuses = append(statuses, tcp)
	} else if err := r.deleteGatewayRoutes(ctx, gitea, api, false, true); err != nil {
		return err
	}

	status, reason, message := routesAccepted(gitea.Namespace, statuses)
	return r.setGatewayCondition(ctx, gitea, status, reason, message)
}

// upsertHTTPRoute creates or updates the HTTPRoute and returns the live
// object.
func (r *GiteaReconciler) upsertHTTPRoute(ctx context.Context, gitea *hyperv1.Gitea) (*gwv1.HTTPRoute, error) {
	route := &gwv1.HTTPRoute{ObjectMeta: metav1.ObjectMeta{Name: gatewayRouteName(gitea), Namespace: gitea.Namespace}}
	op, err := controllerutil.CreateOrUpdate(ctx, r.Client, route, func() error {
		mutateRouteMeta(gitea, route)
		route.Spec = giteaHTTPRouteSpec(gitea)
		return controllerutil.SetControllerReference(gitea, route, r.Scheme)
	})
	if err != nil {
		return nil, err
	}
	if op != controllerutil.OperationResultNone {
		r.Recorder.Eventf(gitea, nil, corev1.EventTypeNormal, string(op),
			"HTTPRouteUpsert", "HTTPRoute %s %s", route.Name, op)
	}
	return route, nil
}

// upsertTCPRoute creates or updates the TCPRoute in the served version and
// returns its status.
func (r *GiteaReconciler) upsertTCPRoute(ctx context.Context, gitea *hyperv1.Gitea, gv schema.GroupVersion) (routeStatus, error) {
	key := types.NamespacedName{Name: sshRouteName(gitea), Namespace: gitea.Namespace}
	spec := giteaTCPRouteSpec(gitea)
	obj := newTCPRoute(gv, key)
	op, err := controllerutil.CreateOrUpdate(ctx, r.Client, obj, func() error {
		mutateRouteMeta(gitea, obj)
		switch route := obj.(type) {
		case *gwv1.TCPRoute:
			route.Spec = spec
		case *gwv1a2.TCPRoute:
			route.Spec = gwv1a2.TCPRouteSpec{CommonRouteSpec: spec.CommonRouteSpec}
			for _, rule := range spec.Rules {
				route.Spec.Rules = append(route.Spec.Rules, gwv1a2.TCPRouteRule(rule))
			}
		}
		return controllerutil.SetControllerReference(gitea, obj, r.Scheme)
	})
	if err != nil {
		return routeStatus{}, err
	}
	if op != controllerutil.OperationResultNone {
		r.Recorder.Eventf(gitea, nil, corev1.EventTypeNormal, string(op),
			"TCPRouteUpsert", "TCPRoute %s %s", key.Name, op)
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

// mutateRouteMeta sets the labels and spec.gateway.annotations on a route,
// keeping labels and annotations others add.
func mutateRouteMeta(gitea *hyperv1.Gitea, obj client.Object) {
	l := obj.GetLabels()
	if l == nil {
		l = map[string]string{}
	}
	for k, v := range labels(gitea.Name) {
		l[k] = v
	}
	obj.SetLabels(l)
	applyManagedAnnotations(obj, gitea.Spec.Gateway.Annotations)
}

// deleteGatewayRoutes deletes the HTTPRoute and/or TCPRoute this Gitea
// controls. Kinds the cluster doesn't serve have nothing to delete.
func (r *GiteaReconciler) deleteGatewayRoutes(ctx context.Context, gitea *hyperv1.Gitea, api gatewayAPI, http, tcp bool) error {
	var objs []client.Object
	if http && api.HTTPRoute {
		objs = append(objs, &gwv1.HTTPRoute{ObjectMeta: metav1.ObjectMeta{Name: gatewayRouteName(gitea), Namespace: gitea.Namespace}})
	}
	if tcp && !api.TCPRoute.Empty() {
		objs = append(objs, newTCPRoute(api.TCPRoute, types.NamespacedName{Name: sshRouteName(gitea), Namespace: gitea.Namespace}))
	}
	for _, obj := range objs {
		err := r.Get(ctx, client.ObjectKeyFromObject(obj), obj)
		if apierrors.IsNotFound(err) || meta.IsNoMatchError(err) {
			continue
		}
		if err != nil {
			return err
		}
		// Never delete a route with this name that the operator didn't create.
		if !metav1.IsControlledBy(obj, gitea) {
			continue
		}
		if err := client.IgnoreNotFound(r.Delete(ctx, obj)); err != nil {
			return err
		}
		kind := "HTTPRoute"
		if _, ok := obj.(*gwv1.HTTPRoute); !ok {
			kind = "TCPRoute"
		}
		r.Recorder.Eventf(gitea, nil, corev1.EventTypeNormal, "Deleted",
			kind+"Delete", "%s %s deleted, it is no longer in spec.gateway", kind, obj.GetName())
	}
	return nil
}

// setGatewayCondition sets GatewayReady, with an event when its status or
// reason changes.
func (r *GiteaReconciler) setGatewayCondition(ctx context.Context, gitea *hyperv1.Gitea,
	status metav1.ConditionStatus, reason, message string) error {
	prev := meta.FindStatusCondition(gitea.Status.Conditions, conditionGatewayReady)
	if prev == nil || prev.Status != status || prev.Reason != reason {
		eventType := corev1.EventTypeNormal
		if status != metav1.ConditionTrue {
			eventType = corev1.EventTypeWarning
		}
		r.Recorder.Eventf(gitea, nil, eventType, reason, "GatewayRoutes", "%s", message)
	}
	return setCondition(ctx, r.Client, gitea, &gitea.Status.Conditions, conditionGatewayReady, status, reason, message)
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
				return metav1.ConditionFalse, "Pending", fmt.Sprintf(
					"%s %s: waiting for Gateway %s to report on the route", rt.kind, rt.name, ref.Name)
			}
			for _, t := range []string{string(gwv1.RouteConditionAccepted), string(gwv1.RouteConditionResolvedRefs)} {
				c := meta.FindStatusCondition(p.Conditions, t)
				if c == nil || c.ObservedGeneration < rt.generation {
					return metav1.ConditionFalse, "Pending", fmt.Sprintf(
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
