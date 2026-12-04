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
	"net/http"
	"slices"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"

	hyperv1 "hyperspike.io/forge-operator/api/v1"
	hclient "hyperspike.io/forge-operator/internal/client"
)

const oauthAppFinalizer = "oauthapp.hyperspike.io/finalizer"

// oauthSecretLabelsAnnotation on an OAuthApp's Secret lists the label keys
// spec.secretLabels set on it.
const oauthSecretLabelsAnnotation = "hyperspike.io/secret-labels" // #nosec G101 -- an annotation name, not a credential

// Keys of an OAuthApp's Secret.
const (
	oauthKeyClientID     = "clientID"
	oauthKeyClientSecret = "clientSecret" // #nosec G101 -- a key name, not a credential
	oauthKeyIssuer       = "issuer"
	oauthKeyDiscovery    = "discoveryURL"
	oauthKeyAuthorize    = "authorizationURL"
	oauthKeyToken        = "tokenURL"
	oauthKeyUserinfo     = "userinfoURL"
	oauthKeyCA           = "ca.crt"
)

// OAuthAppReconciler reconciles an OAuthApp object.
type OAuthAppReconciler struct {
	client.Client
	Scheme   *runtime.Scheme
	Recorder events.EventRecorder
}

// oauthAppSync is one reconcile of an OAuthApp, with the API client for its
// Gitea instance.
type oauthAppSync struct {
	*OAuthAppReconciler
	h *hclient.Client
}

// +kubebuilder:rbac:groups=hyperspike.io,resources=oauthapps,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=hyperspike.io,resources=oauthapps/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=hyperspike.io,resources=oauthapps/finalizers,verbs=update

// Reconcile registers the OAuthApp's application in its Gitea instance,
// keeps it in line with the spec and its credentials in the Secret, and
// deletes it when the OAuthApp is deleted. The status is built in memory and
// written once, at the end.
func (r *OAuthAppReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	app := &hyperv1.OAuthApp{}
	if err := r.Get(ctx, req.NamespacedName, app); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	before := app.DeepCopy()
	res, err := r.reconcileApp(ctx, app)
	changed := !equality.Semantic.DeepEqual(before.Status, app.Status)
	return finishStatus(ctx, r.Client, app, before, changed, res, err)
}

func (r *OAuthAppReconciler) reconcileApp(ctx context.Context, app *hyperv1.OAuthApp) (ctrl.Result, error) {
	deleting := app.GetDeletionTimestamp() != nil
	// The finalizer goes on before the application is created, so a crash
	// in between can't leave one the operator won't delete.
	if !deleting && controllerutil.AddFinalizer(app, oauthAppFinalizer) {
		if err := r.Update(ctx, app); err != nil {
			return ctrl.Result{}, err
		}
	}

	h, _, err := hclient.Build(ctx, r.Client, &app.Spec.Instance, app.Namespace)
	if err != nil {
		if apierrors.IsNotFound(err) && giteaGone(ctx, r.Client, app.Spec.Instance, app.Namespace) {
			if deleting {
				// No instance, so no application left to delete.
				return ctrl.Result{}, r.removeFinalizer(ctx, app)
			}
			// The Gitea is watched; its creation requeues the OAuthApp.
			markCondition(app, &app.Status.Conditions, conditionReady, metav1.ConditionFalse, reasonGiteaNotFound, err.Error())
			return ctrl.Result{}, nil
		}
		markReadyCondition(app, &app.Status.Conditions, err, "", "", "")
		return ctrl.Result{}, err
	}
	if h == nil {
		if deleting && app.Status.ApplicationID == 0 {
			// The application was never created, so there's nothing to
			// delete; don't hold the OAuthApp for a Gitea that may never be
			// ready.
			return ctrl.Result{}, r.removeFinalizer(ctx, app)
		}
		markCondition(app, &app.Status.Conditions, conditionReady, metav1.ConditionFalse, reasonGiteaNotReady,
			fmt.Sprintf("waiting for gitea instance %q to be ready", app.Spec.Instance.Name))
		return waitForGitea(ctx, r.Client, instanceKey(app.Spec.Instance, app.Namespace)), nil
	}
	s := &oauthAppSync{OAuthAppReconciler: r, h: h}

	if deleting {
		if !controllerutil.ContainsFinalizer(app, oauthAppFinalizer) {
			return ctrl.Result{}, nil
		}
		if err := s.deleteApp(ctx, app); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{}, r.removeFinalizer(ctx, app)
	}

	err = s.syncApp(ctx, app)
	markReadyCondition(app, &app.Status.Conditions, err, metav1.ConditionTrue, reasonSynced,
		fmt.Sprintf("the application exists in the forge and its credentials are in Secret %s", app.Status.SecretName))
	return ctrl.Result{}, err
}

func (r *OAuthAppReconciler) removeFinalizer(ctx context.Context, app *hyperv1.OAuthApp) error {
	if !controllerutil.RemoveFinalizer(app, oauthAppFinalizer) {
		return nil
	}
	return r.Update(ctx, app)
}

// oauthAppSecretName is the Secret an OAuthApp's credentials are written to.
func oauthAppSecretName(app *hyperv1.OAuthApp) string {
	if app.Spec.SecretName != "" {
		return app.Spec.SecretName
	}
	return app.Name + "-oauth-client"
}

// oauthAppOptions is the application the spec asks for.
func oauthAppOptions(app *hyperv1.OAuthApp) oauthApplicationOptions {
	name := app.Spec.Name
	if name == "" {
		name = app.Name
	}
	return oauthApplicationOptions{
		Name:                       name,
		ConfidentialClient:         app.Spec.Confidential == nil || *app.Spec.Confidential,
		SkipSecondaryAuthorization: app.Spec.SkipSecondaryAuthorization,
		RedirectURIs:               slices.Clone(app.Spec.RedirectURIs),
	}
}

// oauthAppMatches reports whether the forge's application is the one want
// describes. skip_secondary_authorization is compared only when the forge
// reports it: Forgejo doesn't have it, and comparing it there would update
// the application, and so regenerate its secret, on every reconcile.
func oauthAppMatches(have *oauthApplication, want oauthApplicationOptions) bool {
	if have.Name != want.Name || have.ConfidentialClient != want.ConfidentialClient ||
		!sameSet(have.RedirectURIs, want.RedirectURIs) {
		return false
	}
	return have.SkipSecondaryAuthorization == nil || *have.SkipSecondaryAuthorization == want.SkipSecondaryAuthorization
}

// secretHolds reports whether secret holds credentials for the client
// clientID.
func secretHolds(secret *corev1.Secret, clientID string) bool {
	return secret != nil && clientID != "" && string(secret.Data[oauthKeyClientID]) == clientID &&
		len(secret.Data[oauthKeyClientSecret]) > 0
}

// syncApp creates the application or brings it in line with the spec, and
// writes its credentials and the forge's endpoints to the Secret.
//
// The forge shows the client secret only when it creates or updates an
// application, and updating one always generates a new secret. So the
// application is updated, which keeps its client ID, when it no longer
// matches the spec or when the Secret no longer holds its credentials, and
// the new secret is written straight away. A Secret's credentials are
// dropped before the update, so an update whose secret can't be written
// leaves the Secret without one, and the next reconcile updates again
// rather than leaving a stale secret in place.
func (s *oauthAppSync) syncApp(ctx context.Context, app *hyperv1.OAuthApp) error {
	secretName := oauthAppSecretName(app)
	secret, err := s.ownedSecret(ctx, app, secretName)
	if err != nil {
		return err
	}
	ep, err := s.discover(ctx)
	if err != nil {
		return err
	}
	ca, err := s.forgeCA(ctx)
	if err != nil {
		return err
	}

	// The Secret records the application it holds, so it is trusted over a
	// status that may not have caught up with the last write.
	id := app.Status.ApplicationID
	if secret != nil {
		if sid, err := strconv.ParseInt(secret.Annotations[oauthApplicationIDAnnotation], 10, 64); err == nil && sid != 0 {
			id = sid
		}
	}

	want := oauthAppOptions(app)
	var creds *oauthApplication
	clientID := ""
	created := false
	if id != 0 {
		have, status, err := s.getApp(ctx, id)
		switch {
		case status == http.StatusNotFound:
			// Deleted in the forge: create it again.
			id = 0
		case err != nil:
			return err
		case !oauthAppMatches(have, want) || !secretHolds(secret, have.ClientID):
			if err := s.dropCredentials(ctx, secret); err != nil {
				return err
			}
			if creds, err = s.updateApp(ctx, id, want); err != nil {
				return err
			}
			s.event(app, corev1.EventTypeNormal, "ClientSecretRegenerated", "Update",
				"OAuth2 application %s updated in the forge, with a new client secret", want.Name)
		default:
			clientID = have.ClientID
		}
	}
	if id == 0 {
		if creds, err = s.createApp(ctx, want); err != nil {
			return err
		}
		id, created = creds.ID, true
		s.event(app, corev1.EventTypeNormal, "Created", "Create",
			"OAuth2 application %s created in the forge", want.Name)
	}

	data := map[string][]byte{
		oauthKeyIssuer:    []byte(ep.Issuer),
		oauthKeyDiscovery: []byte(discoveryURL(ep.Issuer)),
		oauthKeyAuthorize: []byte(ep.AuthorizationEndpoint),
		oauthKeyToken:     []byte(ep.TokenEndpoint),
		oauthKeyUserinfo:  []byte(ep.UserinfoEndpoint),
	}
	if len(ca) > 0 {
		data[oauthKeyCA] = ca
	}
	if creds != nil {
		clientID = creds.ClientID
		data[oauthKeyClientID] = []byte(creds.ClientID)
		data[oauthKeyClientSecret] = []byte(creds.ClientSecret)
	} else {
		data[oauthKeyClientID] = secret.Data[oauthKeyClientID]
		data[oauthKeyClientSecret] = secret.Data[oauthKeyClientSecret]
	}
	if err := s.writeSecret(ctx, app, secretName, id, data); err != nil {
		if created {
			// Its secret can't be shown again; don't leave it behind.
			_, _ = forgeJSON(ctx, s.h, http.MethodDelete, oauthAppPath(id), nil, nil)
		}
		return fmt.Errorf("writing secret %s: %w", secretName, err)
	}
	if old := app.Status.SecretName; old != "" && old != secretName {
		if err := s.deleteOwnedSecret(ctx, app, old); err != nil {
			return err
		}
	}
	app.Status.ApplicationID = id
	app.Status.ClientID = clientID
	app.Status.Issuer = ep.Issuer
	app.Status.SecretName = secretName
	return nil
}

// deleteApp deletes the application from the forge. One already gone counts
// as deleted. The Secret belongs to the OAuthApp and goes with it.
func (s *oauthAppSync) deleteApp(ctx context.Context, app *hyperv1.OAuthApp) error {
	id := app.Status.ApplicationID
	if secret, err := s.ownedSecret(ctx, app, oauthAppSecretName(app)); err == nil && secret != nil {
		if sid, err := strconv.ParseInt(secret.Annotations[oauthApplicationIDAnnotation], 10, 64); err == nil && sid != 0 {
			id = sid
		}
	}
	if id == 0 {
		return nil
	}
	status, err := forgeJSON(ctx, s.h, http.MethodDelete, oauthAppPath(id), nil, nil)
	if err != nil && status != http.StatusNotFound {
		s.event(app, corev1.EventTypeWarning, "DeleteFailed", "Delete",
			"deleting OAuth2 application %d from the forge: %v", id, err)
		return err
	}
	log.FromContext(ctx).Info("deleted OAuth2 application", "oauthapp", app.Name, "id", id)
	return nil
}

// ownedSecret reads the OAuthApp's Secret, nil when it doesn't exist. One
// that exists but doesn't belong to the OAuthApp is an error, so the
// operator never overwrites a Secret it didn't create.
func (r *OAuthAppReconciler) ownedSecret(ctx context.Context, app *hyperv1.OAuthApp, name string) (*corev1.Secret, error) {
	secret := &corev1.Secret{}
	err := r.Get(ctx, types.NamespacedName{Name: name, Namespace: app.Namespace}, secret)
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !metav1.IsControlledBy(secret, app) {
		return nil, fmt.Errorf("secret %s exists and doesn't belong to the OAuthApp", name)
	}
	return secret, nil
}

// dropCredentials removes the client credentials from secret ahead of an
// update that regenerates them.
func (r *OAuthAppReconciler) dropCredentials(ctx context.Context, secret *corev1.Secret) error {
	if secret == nil || len(secret.Data[oauthKeyClientSecret]) == 0 {
		return nil
	}
	delete(secret.Data, oauthKeyClientSecret)
	return r.Update(ctx, secret)
}

func (r *OAuthAppReconciler) writeSecret(ctx context.Context, app *hyperv1.OAuthApp, name string, id int64,
	data map[string][]byte) error {
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: app.Namespace}}
	_, err := controllerutil.CreateOrUpdate(ctx, r.Client, secret, func() error {
		if secret.CreationTimestamp.IsZero() {
			secret.Labels = labels(app.Name)
		} else if !metav1.IsControlledBy(secret, app) {
			return fmt.Errorf("secret %s exists and doesn't belong to the OAuthApp", name)
		}
		if secret.Annotations == nil {
			secret.Annotations = map[string]string{}
		}
		secret.Annotations[oauthApplicationIDAnnotation] = strconv.FormatInt(id, 10)
		applySecretLabels(secret, app.Spec.SecretLabels)
		secret.Type = corev1.SecretTypeOpaque
		secret.Data = data
		return controllerutil.SetControllerReference(app, secret, r.Scheme)
	})
	return err
}

// applySecretLabels sets spec.secretLabels on secret, and removes the ones
// it set before that the spec has dropped. oauthSecretLabelsAnnotation
// records which labels came from the spec, so labels added some other way
// are left alone.
func applySecretLabels(secret *corev1.Secret, want map[string]string) {
	if prev := secret.Annotations[oauthSecretLabelsAnnotation]; prev != "" {
		for k := range strings.SplitSeq(prev, ",") {
			if _, ok := want[k]; !ok {
				delete(secret.Labels, k)
			}
		}
	}
	if len(want) == 0 {
		delete(secret.Annotations, oauthSecretLabelsAnnotation)
		return
	}
	if secret.Labels == nil {
		secret.Labels = map[string]string{}
	}
	keys := slices.Sorted(maps.Keys(want))
	for _, k := range keys {
		secret.Labels[k] = want[k]
	}
	secret.Annotations[oauthSecretLabelsAnnotation] = strings.Join(keys, ",")
}

// deleteOwnedSecret deletes a Secret the OAuthApp owns, such as the one it
// wrote before spec.secretName changed.
func (r *OAuthAppReconciler) deleteOwnedSecret(ctx context.Context, app *hyperv1.OAuthApp, name string) error {
	secret := &corev1.Secret{}
	if err := r.Get(ctx, types.NamespacedName{Name: name, Namespace: app.Namespace}, secret); err != nil {
		return client.IgnoreNotFound(err)
	}
	if !metav1.IsControlledBy(secret, app) {
		return nil
	}
	return client.IgnoreNotFound(r.Delete(ctx, secret))
}

// forgeCA is the CA consumers need to trust the forge's public endpoints,
// when it is a private one the operator knows: for a connection, its
// caSecretRef; for a Gitea, the ca.crt cert-manager wrote with the public
// Certificate the operator requested through spec.gateway.certificate or
// spec.ingress.certificate. An ACME issuer writes no ca.crt, so a publicly
// trusted forge has none.
func (s *oauthAppSync) forgeCA(ctx context.Context) ([]byte, error) {
	git := s.h.Instance
	if git == nil {
		return s.h.CA, nil
	}
	var name string
	switch {
	case git.Spec.Gateway != nil:
		if git.Spec.Gateway.Certificate != nil {
			name = gatewayCertName(git)
		}
	case git.Spec.Ingress.Certificate != nil && git.Spec.Ingress.ClassName != openShiftIngressClass:
		name = ingressCertName(git)
	}
	if name == "" {
		return nil, nil
	}
	secret := &corev1.Secret{}
	if err := s.Get(ctx, types.NamespacedName{Name: name, Namespace: git.Namespace}, secret); err != nil {
		return nil, client.IgnoreNotFound(err)
	}
	return secret.Data[oauthKeyCA], nil
}

// event records an event on the OAuthApp, when the reconciler has a
// recorder.
func (r *OAuthAppReconciler) event(app *hyperv1.OAuthApp, eventType, reason, action, note string, args ...any) {
	if r.Recorder == nil {
		return
	}
	r.Recorder.Eventf(app, nil, eventType, reason, action, note, args...)
}

// discoveryURL is the OpenID Connect discovery document of issuer.
func discoveryURL(issuer string) string {
	return strings.TrimSuffix(issuer, "/") + "/.well-known/openid-configuration"
}

// oauthAppSecretRefs lists the Secrets an OAuthApp's instance connection
// reads.
func oauthAppSecretRefs(obj client.Object) []string {
	app, ok := obj.(*hyperv1.OAuthApp)
	if !ok {
		return nil
	}
	return secretNames(connectionSecretRefs(app.Spec.Instance)...)
}

// SetupWithManager sets up the controller with the Manager.
func (r *OAuthAppReconciler) SetupWithManager(mgr ctrl.Manager) error {
	b, err := watchSecretRefs(mgr, ctrl.NewControllerManagedBy(mgr), &hyperv1.OAuthApp{}, &hyperv1.OAuthAppList{},
		oauthAppSecretRefs)
	if err != nil {
		return err
	}
	return b.
		For(&hyperv1.OAuthApp{}).
		// The credentials Secret: deleting it regenerates the client secret.
		Owns(&corev1.Secret{}).
		Watches(&hyperv1.Forge{}, oauthAppsOnGitea(mgr.GetClient()), readinessChanged).
		Complete(r)
}
