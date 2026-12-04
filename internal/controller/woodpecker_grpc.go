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
	"maps"

	certv1 "github.com/cert-manager/cert-manager/pkg/apis/certmanager/v1"
	corev1 "k8s.io/api/core/v1"
	netv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"
	gwv1b1 "sigs.k8s.io/gateway-api/apis/v1beta1"

	hyperv1 "hyperspike.io/forge-operator/api/v1"
)

// conditionGRPCReady reports whether spec.grpc exposes the server's gRPC
// port.
const conditionGRPCReady = "GRPCReady"

// defaultIngressClass is the IngressClass of the Ingresses the operator
// creates when the spec names none.
const defaultIngressClass = "nginx"

// nginxBackendProtocol is ingress-nginx's annotation for the protocol it
// speaks to the backend.
const nginxBackendProtocol = "nginx.ingress.kubernetes.io/backend-protocol"

// woodpeckerGRPCName names the Ingress or GRPCRoute for spec.grpc.
func woodpeckerGRPCName(wp *hyperv1.Woodpecker) string {
	return wp.Name + "-grpc"
}

// woodpeckerGRPCCertName names the Certificate for spec.grpc.host, and the
// Secret the Ingress serves and Gateways' listeners reference.
func woodpeckerGRPCCertName(wp *hyperv1.Woodpecker) string {
	return wp.Name + "-grpc-tls"
}

// woodpeckerGRPCIngress renders the Ingress for spec.grpc.ingress.
func woodpeckerGRPCIngress(wp *hyperv1.Woodpecker) *netv1.Ingress {
	g := wp.Spec.GRPC
	className := g.Ingress.ClassName
	if className == "" {
		className = defaultIngressClass
	}
	annotations := maps.Clone(g.Ingress.Annotations)
	if className == defaultIngressClass {
		if annotations == nil {
			annotations = map[string]string{}
		}
		if _, ok := annotations[nginxBackendProtocol]; !ok {
			annotations[nginxBackendProtocol] = "GRPC"
		}
	}
	prefix := netv1.PathTypePrefix
	return &netv1.Ingress{
		ObjectMeta: metav1.ObjectMeta{
			Name:        woodpeckerGRPCName(wp),
			Namespace:   wp.Namespace,
			Labels:      woodpeckerLabels(wp.Name),
			Annotations: annotations,
		},
		Spec: netv1.IngressSpec{
			IngressClassName: new(className),
			TLS:              []netv1.IngressTLS{{Hosts: []string{g.Host}, SecretName: woodpeckerGRPCCertName(wp)}},
			Rules: []netv1.IngressRule{{
				Host: g.Host,
				IngressRuleValue: netv1.IngressRuleValue{HTTP: &netv1.HTTPIngressRuleValue{
					Paths: []netv1.HTTPIngressPath{{
						Path:     "/",
						PathType: &prefix,
						Backend: netv1.IngressBackend{Service: &netv1.IngressServiceBackend{
							Name: wp.Name, Port: netv1.ServiceBackendPort{Name: "grpc"},
						}},
					}},
				}},
			}},
		},
	}
}

// woodpeckerGRPCRouteSpec renders the GRPCRoute for spec.grpc.gateway, with
// the fields the API server defaults set so it compares equal to the live
// one.
func woodpeckerGRPCRouteSpec(wp *hyperv1.Woodpecker) gwv1.GRPCRouteSpec {
	g := wp.Spec.GRPC
	parents := make([]gwv1.ParentReference, len(g.Gateway.ParentRefs))
	for i, ref := range g.Gateway.ParentRefs {
		parents[i] = withParentDefaults(ref)
	}
	group, kind := gwv1.Group(""), gwv1.Kind("Service")
	port, weight := gwv1.PortNumber(woodpeckerGRPCPort), int32(1)
	return gwv1.GRPCRouteSpec{
		CommonRouteSpec: gwv1.CommonRouteSpec{ParentRefs: parents},
		Hostnames:       []gwv1.Hostname{gwv1.Hostname(g.Host)},
		Rules: []gwv1.GRPCRouteRule{{
			BackendRefs: []gwv1.GRPCBackendRef{{BackendRef: gwv1.BackendRef{
				BackendObjectReference: gwv1.BackendObjectReference{
					Group: &group, Kind: &kind, Name: gwv1.ObjectName(wp.Name), Port: &port,
				},
				Weight: &weight,
			}}},
		}},
	}
}

// upsertWoodpeckerGRPC keeps what spec.grpc asks for (an Ingress or a
// GRPCRoute, the Certificate and the ReferenceGrant), deletes what it no
// longer asks for, and sets GRPCReady.
func (r *WoodpeckerReconciler) upsertWoodpeckerGRPC(ctx context.Context, wp *hyperv1.Woodpecker, git *hyperv1.Forge) error {
	g := wp.Spec.GRPC
	key := types.NamespacedName{Name: woodpeckerGRPCName(wp), Namespace: wp.Namespace}
	certKey := types.NamespacedName{Name: woodpeckerGRPCCertName(wp), Namespace: wp.Namespace}
	ing := &netv1.Ingress{ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace}}
	route := &gwv1.GRPCRoute{ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace}}
	cert := &certv1.Certificate{ObjectMeta: metav1.ObjectMeta{Name: certKey.Name, Namespace: certKey.Namespace}}
	grants := []client.Object{newReferenceGrant(gatewayV1, certKey), newReferenceGrant(gatewayV1beta1, certKey)}

	// Objects of kinds the cluster doesn't serve are skipped by deleteOwned,
	// so a Woodpecker that never set spec.grpc costs a few Gets.
	if g == nil {
		wp.Status.ExternalGRPCAddress = ""
		meta.RemoveStatusCondition(&wp.Status.Conditions, conditionGRPCReady)
		return r.deleteOwned(ctx, wp, append([]client.Object{ing, route, cert}, grants...)...)
	}
	wp.Status.ExternalGRPCAddress = g.Host + ":443"
	ready := &gatewayReadiness{}
	api := detectGatewayAPI(r.RESTMapper())

	if g.Certificate == nil {
		if err := r.deleteOwned(ctx, wp, cert); err != nil {
			return err
		}
	} else if !api.Certificate {
		ready.missing("spec.grpc.certificate is set but cert-manager's Certificate CRD is not installed")
	} else {
		spec := publicCertificateSpec(git, g.Certificate, g.Host, certKey.Name)
		if _, err := controllerutil.CreateOrUpdate(ctx, r.Client, cert, func() error {
			cert.Labels = woodpeckerLabels(wp.Name)
			cert.Spec = spec
			return controllerutil.SetControllerReference(wp, cert, r.Scheme)
		}); err != nil {
			return fmt.Errorf("gRPC certificate: %w", err)
		}
		if !certificateReady(cert) {
			ready.pending("CertificatePending", fmt.Sprintf("waiting for cert-manager to issue Certificate %s", cert.Name))
		}
	}

	if g.Ingress != nil {
		if err := r.deleteOwned(ctx, wp, append([]client.Object{route}, grants...)...); err != nil {
			return err
		}
		desired := woodpeckerGRPCIngress(wp)
		if _, err := controllerutil.CreateOrUpdate(ctx, r.Client, ing, func() error {
			ing.Labels = desired.Labels
			applyManagedAnnotations(ing, desired.Annotations)
			ing.Spec = desired.Spec
			return controllerutil.SetControllerReference(wp, ing, r.Scheme)
		}); err != nil {
			return fmt.Errorf("gRPC ingress: %w", err)
		}
		r.setGRPCCondition(wp, ready, "the Ingress serves "+wp.Status.ExternalGRPCAddress)
		return nil
	}

	if err := r.deleteOwned(ctx, wp, ing); err != nil {
		return err
	}
	if !api.GRPCRoute {
		ready.missing("spec.grpc.gateway is set but the Gateway API GRPCRoute CRD (gateway.networking.k8s.io/v1) is not installed")
		r.setGRPCCondition(wp, ready, "")
		return nil
	}
	if err := r.reconcileGRPCReferenceGrant(ctx, wp, api, certKey, ready); err != nil {
		return err
	}
	spec := woodpeckerGRPCRouteSpec(wp)
	if _, err := controllerutil.CreateOrUpdate(ctx, r.Client, route, func() error {
		route.Labels = woodpeckerLabels(wp.Name)
		applyManagedAnnotations(route, g.Gateway.Annotations)
		route.Spec = spec
		return controllerutil.SetControllerReference(wp, route, r.Scheme)
	}); err != nil {
		return fmt.Errorf("GRPCRoute: %w", err)
	}
	if status, reason, message := routesAccepted(wp.Namespace, []routeStatus{{kind: "GRPCRoute", name: route.Name,
		generation: route.Generation, parents: route.Spec.ParentRefs, status: route.Status.RouteStatus}}); status != metav1.ConditionTrue {
		ready.pending(reason, message)
	}
	r.setGRPCCondition(wp, ready, "the Gateways accepted the GRPCRoute for "+wp.Status.ExternalGRPCAddress)
	return nil
}

// reconcileGRPCReferenceGrant lets Gateways in other namespaces read the
// certificate the operator requested, and removes the grant otherwise.
func (r *WoodpeckerReconciler) reconcileGRPCReferenceGrant(ctx context.Context, wp *hyperv1.Woodpecker,
	api gatewayAPI, certKey types.NamespacedName, ready *gatewayReadiness) error {
	grant, needed := secretReferenceGrantSpec(wp.Spec.GRPC.Gateway.ParentRefs, wp.Namespace, certKey.Name)
	needed = needed && wp.Spec.GRPC.Certificate != nil
	switch {
	case !needed:
		return r.deleteOwned(ctx, wp, newReferenceGrant(gatewayV1, certKey), newReferenceGrant(gatewayV1beta1, certKey))
	case api.ReferenceGrant.Empty():
		ready.missing("Gateways in other namespaces need a ReferenceGrant for the certificate, but the Gateway API ReferenceGrant CRD is not installed")
		return nil
	}
	obj := newReferenceGrant(api.ReferenceGrant, certKey)
	_, err := controllerutil.CreateOrUpdate(ctx, r.Client, obj, func() error {
		obj.SetLabels(woodpeckerLabels(wp.Name))
		switch g := obj.(type) {
		case *gwv1.ReferenceGrant:
			g.Spec = grant
		case *gwv1b1.ReferenceGrant:
			g.Spec = grant
		}
		return controllerutil.SetControllerReference(wp, obj, r.Scheme)
	})
	if err != nil {
		return fmt.Errorf("ReferenceGrant: %w", err)
	}
	return nil
}

// setGRPCCondition sets GRPCReady from ready, with okMessage once nothing
// is missing or pending, and records an event when it changes.
func (r *WoodpeckerReconciler) setGRPCCondition(wp *hyperv1.Woodpecker, ready *gatewayReadiness, okMessage string) {
	status, reason, message := ready.condition()
	if status == metav1.ConditionTrue {
		reason, message = reasonSynced, okMessage
	}
	// Compare before marking: the condition found points into the slice
	// that markCondition updates in place.
	prev := meta.FindStatusCondition(wp.Status.Conditions, conditionGRPCReady)
	if prev == nil || prev.Status != status || prev.Reason != reason {
		kind := corev1.EventTypeNormal
		if status != metav1.ConditionTrue {
			kind = corev1.EventTypeWarning
		}
		r.Recorder.Eventf(wp, nil, kind, reason, "Reconcile", "%s", message)
	}
	markCondition(wp, &wp.Status.Conditions, conditionGRPCReady, status, reason, message)
}
