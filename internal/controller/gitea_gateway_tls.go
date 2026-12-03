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
	"slices"

	certv1 "github.com/cert-manager/cert-manager/pkg/apis/certmanager/v1"
	cmetav1 "github.com/cert-manager/cert-manager/pkg/apis/meta/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"
	gwv1b1 "sigs.k8s.io/gateway-api/apis/v1beta1"

	hyperv1 "hyperspike.io/gitea-operator/api/v1"
)

// caCertKey is the ConfigMap key BackendTLSPolicy reads a CA bundle from.
const caCertKey = "ca.crt"

// gatewayCertName names the Certificate, and the Secret it writes, for the
// Gateway listener.
func gatewayCertName(gitea *hyperv1.Gitea) string {
	return gitea.Name + "-gateway-tls"
}

// gatewayCAName names the ConfigMap holding the CA that signed Gitea's
// in-cluster certificate, for the BackendTLSPolicy.
func gatewayCAName(gitea *hyperv1.Gitea) string {
	return gitea.Name + "-gateway-ca"
}

// backendTLSHostname is the name the Gateway verifies Gitea's certificate
// against: the certificate's common name, also one of its DNS names.
func backendTLSHostname(gitea *hyperv1.Gitea) string {
	return gitea.Name + "." + gitea.Namespace + ".svc"
}

// giteaGatewayCertificateSpec is the desired spec of the listener's
// Certificate.
func giteaGatewayCertificateSpec(gitea *hyperv1.Gitea) certv1.CertificateSpec {
	return publicCertificateSpec(gitea, gitea.Spec.Gateway.Certificate, gitea.Spec.Gateway.Host, gatewayCertName(gitea))
}

// publicCertificateSpec is the spec of a Certificate for host from the
// issuer c names, defaulting to spec.certIssuer, written to secret.
func publicCertificateSpec(gitea *hyperv1.Gitea, c *hyperv1.CertificateIssuerSpec, host, secret string) certv1.CertificateSpec {
	issuer, kind := c.Issuer, c.IssuerKind
	if issuer == "" {
		issuer = gitea.Spec.CertIssuer
	}
	if kind == "" {
		kind = gitea.Spec.CertIssuerType
	}
	if kind == "" {
		kind = "ClusterIssuer"
	}
	return certv1.CertificateSpec{
		SecretName: secret,
		DNSNames:   []string{host},
		IssuerRef:  cmetav1.IssuerReference{Name: issuer, Kind: kind},
	}
}

// giteaReferenceGrantSpec lets the parentRefs' Gateways outside Gitea's
// namespace read the listener certificate's Secret. ok is false when every
// Gateway is in Gitea's namespace and no grant is needed.
func giteaReferenceGrantSpec(gitea *hyperv1.Gitea) (spec gwv1.ReferenceGrantSpec, ok bool) {
	return secretReferenceGrantSpec(gitea.Spec.Gateway.ParentRefs, gitea.Namespace, gatewayCertName(gitea))
}

// secretReferenceGrantSpec lets the Gateways in parentRefs outside
// namespace read the Secret secret there. ok is false when every Gateway is
// in namespace and no grant is needed.
func secretReferenceGrantSpec(parentRefs []gwv1.ParentReference, namespace, secret string) (spec gwv1.ReferenceGrantSpec, ok bool) {
	for _, ref := range parentRefs {
		ref = withParentDefaults(ref)
		if ref.Namespace == nil || string(*ref.Namespace) == namespace {
			continue
		}
		from := gwv1.ReferenceGrantFrom{Group: *ref.Group, Kind: *ref.Kind, Namespace: *ref.Namespace}
		if !slices.Contains(spec.From, from) {
			spec.From = append(spec.From, from)
		}
	}
	if len(spec.From) == 0 {
		return spec, false
	}
	name := gwv1.ObjectName(secret)
	spec.To = []gwv1.ReferenceGrantTo{{Group: "", Kind: "Secret", Name: &name}}
	return spec, true
}

// giteaBackendTLSPolicySpec is the desired spec of the BackendTLSPolicy that
// makes the Gateway speak TLS to Gitea's http port and verify its
// certificate.
func giteaBackendTLSPolicySpec(gitea *hyperv1.Gitea) gwv1.BackendTLSPolicySpec {
	section := gwv1.SectionName("http")
	return gwv1.BackendTLSPolicySpec{
		TargetRefs: []gwv1.LocalPolicyTargetReferenceWithSectionName{{
			LocalPolicyTargetReference: gwv1.LocalPolicyTargetReference{
				Group: "", Kind: "Service", Name: gwv1.ObjectName(gitea.Name),
			},
			SectionName: &section,
		}},
		Validation: gwv1.BackendTLSPolicyValidation{
			CACertificateRefs: []gwv1.LocalObjectReference{{
				Group: "", Kind: "ConfigMap", Name: gwv1.ObjectName(gatewayCAName(gitea)),
			}},
			Hostname: gwv1.PreciseHostname(backendTLSHostname(gitea)),
		},
	}
}

// newReferenceGrant returns an empty ReferenceGrant of the served version.
func newReferenceGrant(gv schema.GroupVersion, key types.NamespacedName) client.Object {
	m := metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace}
	if gv == gatewayV1beta1 {
		return &gwv1b1.ReferenceGrant{ObjectMeta: m}
	}
	return &gwv1.ReferenceGrant{ObjectMeta: m}
}

// upsertOwned creates or updates obj, owned by the Gitea, with mutate
// setting its spec, and records an event when it changed.
func (r *GiteaReconciler) upsertOwned(ctx context.Context, gitea *hyperv1.Gitea, obj client.Object,
	kind string, annotations map[string]string, mutate func()) error {
	op, err := controllerutil.CreateOrUpdate(ctx, r.Client, obj, func() error {
		l := obj.GetLabels()
		if l == nil {
			l = map[string]string{}
		}
		maps.Copy(l, labels(gitea.Name))
		obj.SetLabels(l)
		applyManagedAnnotations(obj, annotations)
		mutate()
		return controllerutil.SetControllerReference(gitea, obj, r.Scheme)
	})
	if err != nil {
		return err
	}
	if op != controllerutil.OperationResultNone {
		r.Recorder.Eventf(gitea, nil, corev1.EventTypeNormal, string(op),
			kind+"Upsert", "%s %s %s", kind, obj.GetName(), op)
	}
	return nil
}

// deleteControlled deletes obj when this Gitea controls it. An object of a
// kind the cluster doesn't serve, or one the operator didn't create, is left
// alone.
func (r *GiteaReconciler) deleteControlled(ctx context.Context, gitea *hyperv1.Gitea, obj client.Object, kind string) error {
	err := r.Get(ctx, client.ObjectKeyFromObject(obj), obj)
	if apierrors.IsNotFound(err) || meta.IsNoMatchError(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !metav1.IsControlledBy(obj, gitea) {
		return nil
	}
	if err := client.IgnoreNotFound(r.Delete(ctx, obj)); err != nil {
		return err
	}
	r.Recorder.Eventf(gitea, nil, corev1.EventTypeNormal, "Deleted",
		kind+"Delete", "%s %s deleted, the spec no longer needs it", kind, obj.GetName())
	return nil
}

// reconcileGatewayCertificate requests the listener's Certificate and the
// ReferenceGrant that lets other namespaces' Gateways read it, or deletes
// them when spec.gateway.certificate is unset.
func (r *GiteaReconciler) reconcileGatewayCertificate(ctx context.Context, gitea *hyperv1.Gitea,
	api gatewayAPI, ready *gatewayReadiness) error {
	key := types.NamespacedName{Name: gatewayCertName(gitea), Namespace: gitea.Namespace}
	cert := &certv1.Certificate{ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace}}
	gw := gitea.Spec.Gateway

	if gw == nil || gw.Certificate == nil {
		if err := r.deleteControlled(ctx, gitea, cert, "Certificate"); err != nil {
			return err
		}
		if api.ReferenceGrant.Empty() {
			return nil
		}
		return r.deleteControlled(ctx, gitea, newReferenceGrant(api.ReferenceGrant, key), "ReferenceGrant")
	}

	if !api.Certificate {
		ready.missing("spec.gateway.certificate is set but cert-manager's Certificate CRD is not installed")
		return nil
	}
	spec := giteaGatewayCertificateSpec(gitea)
	if err := r.upsertOwned(ctx, gitea, cert, "Certificate", nil, func() { cert.Spec = spec }); err != nil {
		return err
	}
	if !certificateReady(cert) {
		ready.pending("CertificatePending", fmt.Sprintf("waiting for cert-manager to issue Certificate %s", cert.Name))
	}

	grant, needed := giteaReferenceGrantSpec(gitea)
	switch {
	case !needed && api.ReferenceGrant.Empty():
	case !needed:
		return r.deleteControlled(ctx, gitea, newReferenceGrant(api.ReferenceGrant, key), "ReferenceGrant")
	case api.ReferenceGrant.Empty():
		ready.missing("Gateways in other namespaces need a ReferenceGrant for the certificate, but the Gateway API ReferenceGrant CRD is not installed")
	default:
		obj := newReferenceGrant(api.ReferenceGrant, key)
		return r.upsertOwned(ctx, gitea, obj, "ReferenceGrant", nil, func() {
			switch g := obj.(type) {
			case *gwv1.ReferenceGrant:
				g.Spec = grant
			case *gwv1b1.ReferenceGrant:
				g.Spec = grant
			}
		})
	}
	return nil
}

func certificateReady(cert *certv1.Certificate) bool {
	for _, c := range cert.Status.Conditions {
		if c.Type == certv1.CertificateConditionReady {
			return c.Status == cmetav1.ConditionTrue && c.ObservedGeneration >= cert.Generation
		}
	}
	return false
}

// reconcileBackendTLS creates, with spec.tls, the BackendTLSPolicy that
// makes the Gateway connect to Gitea over TLS and verify its certificate
// against the CA in a ConfigMap copied from Gitea's certificate Secret.
// Without spec.tls (or spec.gateway) it deletes both.
func (r *GiteaReconciler) reconcileBackendTLS(ctx context.Context, gitea *hyperv1.Gitea,
	api gatewayAPI, ready *gatewayReadiness) error {
	key := types.NamespacedName{Name: gitea.Name, Namespace: gitea.Namespace}
	policy := &gwv1.BackendTLSPolicy{ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace}}
	ca := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: gatewayCAName(gitea), Namespace: gitea.Namespace}}

	if gitea.Spec.Gateway == nil || !gitea.Spec.TLS {
		if api.BackendTLSPolicy {
			if err := r.deleteControlled(ctx, gitea, policy, "BackendTLSPolicy"); err != nil {
				return err
			}
		}
		return r.deleteControlled(ctx, gitea, ca, "ConfigMap")
	}

	if !api.BackendTLSPolicy {
		ready.missing("spec.tls makes Gitea serve HTTPS, and the Gateway needs a BackendTLSPolicy to reach it, " +
			"but the Gateway API BackendTLSPolicy CRD (gateway.networking.k8s.io/v1, Gateway API v1.4+) is not installed")
		return nil
	}

	bundle, err := r.giteaCABundle(ctx, gitea)
	if err != nil {
		return err
	}
	if len(bundle) == 0 {
		// Without the CA the Gateway can't verify Gitea; keep any ConfigMap
		// and policy from before, and wait for cert-manager.
		ready.pending("CAPending", fmt.Sprintf(
			"waiting for the ca.crt of Gitea's certificate Secret %s-tls; spec.certIssuer must be an issuer that provides one, such as a CA issuer",
			gitea.Name))
		return nil
	}
	if err := r.upsertOwned(ctx, gitea, ca, "ConfigMap", nil, func() {
		ca.Data = map[string]string{caCertKey: string(bundle)}
	}); err != nil {
		return err
	}
	spec := giteaBackendTLSPolicySpec(gitea)
	if err := r.upsertOwned(ctx, gitea, policy, "BackendTLSPolicy", gitea.Spec.Gateway.Annotations, func() {
		policy.Spec = spec
	}); err != nil {
		return err
	}
	if reason, msg, ok := policyAccepted(policy); !ok {
		ready.pending(reason, msg)
	}
	return nil
}

// giteaCABundle returns the ca.crt of Gitea's in-cluster certificate, or
// nothing while cert-manager hasn't issued it.
func (r *GiteaReconciler) giteaCABundle(ctx context.Context, gitea *hyperv1.Gitea) ([]byte, error) {
	cert := &certv1.Certificate{}
	err := r.Get(ctx, types.NamespacedName{Name: gitea.Name, Namespace: gitea.Namespace}, cert)
	if apierrors.IsNotFound(err) || meta.IsNoMatchError(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !certificateReady(cert) {
		return nil, nil
	}
	secret := &corev1.Secret{}
	err = r.Get(ctx, types.NamespacedName{Name: cert.Spec.SecretName, Namespace: gitea.Namespace}, secret)
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return secret.Data[caCertKey], nil
}

// policyAccepted reports whether every Gateway the BackendTLSPolicy applies
// to accepted it, with its references resolved, at its current generation.
// A Gateway reports on the policy once a route attaches it to the Service.
func policyAccepted(policy *gwv1.BackendTLSPolicy) (reason, message string, ok bool) {
	if len(policy.Status.Ancestors) == 0 {
		return reasonPending, fmt.Sprintf("BackendTLSPolicy %s: waiting for a Gateway to report on the policy", policy.Name), false
	}
	for _, a := range policy.Status.Ancestors {
		for _, t := range []string{string(gwv1.PolicyConditionAccepted), string(gwv1.BackendTLSPolicyConditionResolvedRefs)} {
			c := meta.FindStatusCondition(a.Conditions, t)
			if c == nil {
				if t == string(gwv1.PolicyConditionAccepted) {
					return reasonPending, fmt.Sprintf("BackendTLSPolicy %s: waiting for Gateway %s to report %s", policy.Name, a.AncestorRef.Name, t), false
				}
				// Implementations of Gateway API before v1.4 don't report
				// ResolvedRefs on policies.
				continue
			}
			if c.ObservedGeneration < policy.Generation {
				return reasonPending, fmt.Sprintf("BackendTLSPolicy %s: waiting for Gateway %s to report %s", policy.Name, a.AncestorRef.Name, t), false
			}
			if c.Status != metav1.ConditionTrue {
				reason := c.Reason
				if reason == "" {
					reason = "Not" + t
				}
				return reason, fmt.Sprintf("BackendTLSPolicy %s: Gateway %s: %s", policy.Name, a.AncestorRef.Name, c.Message), false
			}
		}
	}
	return "", "", true
}
