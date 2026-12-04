/*
Copyright 2024 Dan Molik.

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
	"errors"
	"fmt"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"hyperspike.io/forge-operator/anvil/internal/backend"
	hyperv1 "hyperspike.io/forge-operator/api/v1"
)

// AuthReconciler reconciles an Auth object into a login source in the forge
// this sidecar runs next to.
type AuthReconciler struct {
	client.Client
	Scheme  *runtime.Scheme
	Backend backend.Backend
	// Instance is the name of the Gitea this sidecar belongs to. Only Auths
	// whose spec.instance.name matches are reconciled. Empty reconciles every
	// Auth in the namespace, which is only safe with one instance per
	// namespace.
	Instance string
	// Restarter restarts the forge after a login source's provider settings
	// change, since the running forge keeps the settings it registered the
	// provider with. Nil only logs that a restart is needed.
	Restarter Restarter

	// restartPending holds the names of Auths whose changes the forge hasn't
	// loaded yet. It lives in memory: anvil runs in the forge's pod, so when
	// the pod restarts, the forge has loaded every source and the set starts
	// empty.
	mu             sync.Mutex
	restartPending map[string]bool
}

// Restarter restarts the forge; reason names the login source that needs it.
type Restarter interface {
	Restart(reason string)
}

const authFinalizer = "auth.hyperspike.io/finalizer"

// sourceConflictRetry is how often an Auth blocked by a login source of
// another type checks whether that source is gone.
const sourceConflictRetry = 5 * time.Minute

// Condition type and reasons reported on Auth.status.
const (
	conditionReady = "Ready"
	// conditionRestartPending is True while the forge still runs with the
	// provider settings it had before the last change. It's removed once the
	// forge has restarted.
	conditionRestartPending = "RestartPending"

	reasonSynced         = "Synced"
	reasonSecretError    = "SecretError"
	reasonDatabaseError  = "DatabaseError"
	reasonSourceConflict = "SourceConflict"
	reasonUnsupported    = "Unsupported"
	reasonSyncFailed     = "SyncFailed"
	reasonDeleteFailed   = "DeleteFailed"

	reasonProviderChanged = "ProviderChanged"
)

// +kubebuilder:rbac:groups=hyperspike.io,resources=auths,verbs=get;list;watch;update;patch
// +kubebuilder:rbac:groups=hyperspike.io,resources=auths/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=hyperspike.io,resources=auths/finalizers,verbs=update
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=pods,verbs=delete

// Reconcile creates or updates the login source for an Auth, and deletes it
// when the Auth is deleted. The source is identified by the Auth's name.
func (r *AuthReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := log.FromContext(ctx)

	var auth hyperv1.Auth
	if err := r.Get(ctx, req.NamespacedName, &auth); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}
	if !r.ownsAuth(&auth) {
		return ctrl.Result{}, nil
	}

	if !auth.DeletionTimestamp.IsZero() {
		if !controllerutil.ContainsFinalizer(&auth, authFinalizer) {
			return ctrl.Result{}, nil
		}
		if err := r.deleteSource(ctx, &auth); err != nil {
			logger.Error(err, "Failed to delete source", "name", auth.Name)
			if serr := r.setReady(ctx, &auth, 0, metav1.ConditionFalse, reasonDeleteFailed, err.Error()); serr != nil {
				logger.Error(serr, "Failed to update status", "name", auth.Name)
			}
			return ctrl.Result{}, err
		}
		controllerutil.RemoveFinalizer(&auth, authFinalizer)
		if err := r.Update(ctx, &auth); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{}, nil
	}

	if auth.Spec.Provider == "" {
		logger.Info("Auth provider not set. Ignoring", "name", auth.Name)
		return ctrl.Result{}, nil
	}

	// Add the finalizer before creating the source, so a source is never
	// created without one to clean it up.
	if controllerutil.AddFinalizer(&auth, authFinalizer) {
		if err := r.Update(ctx, &auth); err != nil {
			return ctrl.Result{}, err
		}
	}

	id, reason, err := r.ensureSource(ctx, &auth)
	if err != nil {
		logger.Error(err, "Failed to sync source", "name", auth.Name, "reason", reason)
		serr := r.setReady(ctx, &auth, 0, metav1.ConditionFalse, reason, err.Error())
		if serr != nil {
			logger.Error(serr, "Failed to update status", "name", auth.Name)
		}
		switch reason {
		case reasonUnsupported:
			// Only a change to the spec can fix it, and that triggers a
			// reconcile; retrying would just repeat the error.
			return ctrl.Result{}, serr
		case reasonSourceConflict:
			// Fixed by deleting the other source in the forge, which nothing
			// watches, so check again now and then rather than backing off.
			return ctrl.Result{RequeueAfter: sourceConflictRetry}, serr
		}
		return ctrl.Result{}, err
	}
	if err := r.setReady(ctx, &auth, id, metav1.ConditionTrue, reasonSynced, "Login source matches the spec"); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{}, nil
}

// ownsAuth reports whether this sidecar's instance is the one the Auth names.
func (r *AuthReconciler) ownsAuth(auth *hyperv1.Auth) bool {
	if r.Instance == "" {
		return true
	}
	if auth.Spec.Instance.Name != r.Instance {
		return false
	}
	ns := auth.Spec.Instance.Namespace
	return ns == "" || ns == auth.Namespace
}

// ensureSource creates or updates the login source. On error it also returns
// the condition reason that describes it.
func (r *AuthReconciler) ensureSource(ctx context.Context, auth *hyperv1.Auth) (int64, string, error) {
	logger := log.FromContext(ctx)
	clientID, err := r.getSecret(ctx, auth.Namespace, &auth.Spec.ClientID)
	if err != nil {
		return 0, reasonSecretError, fmt.Errorf("clientID: %w", err)
	}
	clientSecret, err := r.getSecret(ctx, auth.Namespace, &auth.Spec.ClientSecret)
	if err != nil {
		return 0, reasonSecretError, fmt.Errorf("clientSecret: %w", err)
	}
	if err := r.Backend.InitDB(ctx); err != nil {
		return 0, reasonDatabaseError, err
	}
	id, change, err := r.Backend.EnsureOAuth2Source(ctx, backend.OAuth2Source{
		Name:             auth.Name,
		Provider:         auth.Spec.Provider,
		ClientID:         clientID,
		ClientSecret:     clientSecret,
		Scopes:           auth.Spec.Scopes,
		AutoDiscoveryURL: auth.Spec.AutoDiscoveryURL,
		GroupClaimName:   auth.Spec.GroupClaimName,

		GroupTeamMap:        auth.Spec.GroupTeamMap,
		GroupTeamMapRemoval: auth.Spec.GroupTeamMapRemoval,

		CustomURLs:         customURLs(auth.Spec.CustomURLs),
		IconURL:            auth.Spec.IconURL,
		RequiredClaimName:  auth.Spec.RequiredClaimName,
		RequiredClaimValue: auth.Spec.RequiredClaimValue,
		AdminGroup:         auth.Spec.AdminGroup,
		RestrictedGroup:    auth.Spec.RestrictedGroup,
		ExternalIDClaim:    auth.Spec.ExternalIDClaim,
		SSHPublicKeyClaim:  auth.Spec.SSHPublicKeyClaim,
		SkipLocalTwoFactor: auth.Spec.SkipLocalTwoFactor,
	})
	if err != nil {
		if errors.Is(err, backend.ErrNotOAuth2) {
			return id, reasonSourceConflict, err
		}
		if errors.Is(err, backend.ErrUnsupported) {
			return id, reasonUnsupported, err
		}
		return id, reasonSyncFailed, err
	}
	if change.Written {
		logger.Info("Wrote login source", "name", auth.Name, "provider", auth.Spec.Provider, "id", id)
	}
	if change.NeedsRestart {
		r.restart(ctx, auth.Name)
	}
	return id, "", nil
}

// customURLs copies the spec's custom URLs, nil meaning the defaults.
func customURLs(c *hyperv1.AuthCustomURLs) backend.CustomURLs {
	if c == nil {
		return backend.CustomURLs{}
	}
	return backend.CustomURLs{
		AuthURL:    c.AuthURL,
		TokenURL:   c.TokenURL,
		ProfileURL: c.ProfileURL,
		EmailURL:   c.EmailURL,
		Tenant:     c.Tenant,
	}
}

func (r *AuthReconciler) deleteSource(ctx context.Context, auth *hyperv1.Auth) error {
	if err := r.Backend.InitDB(ctx); err != nil {
		return err
	}
	change, err := r.Backend.DeleteOAuth2Source(ctx, auth.Name)
	if err != nil {
		return err
	}
	if change.Written {
		log.FromContext(ctx).Info("Deleted login source", "name", auth.Name)
	}
	if change.NeedsRestart {
		r.restart(ctx, auth.Name)
	}
	return nil
}

// restart asks for the forge to restart so it drops the provider it
// registered for the named source, and records that the restart is pending.
func (r *AuthReconciler) restart(ctx context.Context, name string) {
	logger := log.FromContext(ctx)
	r.mu.Lock()
	if r.restartPending == nil {
		r.restartPending = map[string]bool{}
	}
	r.restartPending[name] = true
	r.mu.Unlock()
	if r.Restarter == nil {
		logger.Info("The forge must restart to load the changed login source", "name", name)
		return
	}
	logger.Info("Restarting the forge to load the changed login source", "name", name)
	r.Restarter.Restart(name)
}

// isRestartPending reports whether the forge hasn't loaded the named source's
// last change yet.
func (r *AuthReconciler) isRestartPending(name string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.restartPending[name]
}

// setRestartPending records on the Auth whether a forge restart is pending,
// and reports whether the conditions changed.
func (r *AuthReconciler) setRestartPending(auth *hyperv1.Auth) bool {
	if !r.isRestartPending(auth.Name) {
		return meta.RemoveStatusCondition(&auth.Status.Conditions, conditionRestartPending)
	}
	msg := "Gitea is restarting to load the changed provider settings"
	if r.Restarter == nil {
		msg = "Restart the Gitea pod to load the changed provider settings"
	}
	return meta.SetStatusCondition(&auth.Status.Conditions, metav1.Condition{
		Type:               conditionRestartPending,
		Status:             metav1.ConditionTrue,
		Reason:             reasonProviderChanged,
		Message:            msg,
		ObservedGeneration: auth.Generation,
	})
}

// setReady records the Ready condition, whether a forge restart is pending,
// and the source ID (when id is non-zero), writing status only when any of
// them changed so steady-state reconciles don't generate updates.
func (r *AuthReconciler) setReady(ctx context.Context, auth *hyperv1.Auth, id int64,
	status metav1.ConditionStatus, reason, message string) error {
	changed := meta.SetStatusCondition(&auth.Status.Conditions, metav1.Condition{
		Type:               conditionReady,
		Status:             status,
		Reason:             reason,
		Message:            message,
		ObservedGeneration: auth.Generation,
	})
	if r.setRestartPending(auth) {
		changed = true
	}
	if id != 0 && auth.Status.SourceID != id {
		auth.Status.SourceID = id
		changed = true
	}
	if !changed {
		return nil
	}
	return r.Status().Update(ctx, auth)
}

// getSecret reads one key of a Secret in the Auth's namespace.
func (r *AuthReconciler) getSecret(ctx context.Context, ns string, ref *corev1.SecretKeySelector) (string, error) {
	secret := &corev1.Secret{}
	if err := r.Get(ctx, types.NamespacedName{Namespace: ns, Name: ref.Name}, secret); err != nil {
		return "", err
	}
	v, ok := secret.Data[ref.Key]
	if !ok {
		return "", fmt.Errorf("key %q not found in Secret %s/%s", ref.Key, ns, ref.Name)
	}
	return string(v), nil
}

// authsForSecret maps a Secret to the Auths in its namespace that reference
// it, so rotating client credentials updates the login source.
func (r *AuthReconciler) authsForSecret(ctx context.Context, obj client.Object) []reconcile.Request {
	var auths hyperv1.AuthList
	if err := r.List(ctx, &auths, client.InNamespace(obj.GetNamespace())); err != nil {
		log.FromContext(ctx).Error(err, "Failed to list Auths for Secret", "secret", obj.GetName())
		return nil
	}
	var reqs []reconcile.Request
	for i := range auths.Items {
		a := &auths.Items[i]
		if !r.ownsAuth(a) {
			continue
		}
		if a.Spec.ClientID.Name == obj.GetName() || a.Spec.ClientSecret.Name == obj.GetName() {
			reqs = append(reqs, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(a)})
		}
	}
	return reqs
}

// SetupWithManager sets up the controller with the Manager.
func (r *AuthReconciler) SetupWithManager(mgr ctrl.Manager) error {
	owned := predicate.NewPredicateFuncs(func(obj client.Object) bool {
		auth, ok := obj.(*hyperv1.Auth)
		return ok && r.ownsAuth(auth)
	})
	return ctrl.NewControllerManagedBy(mgr).
		For(&hyperv1.Auth{}, builder.WithPredicates(owned)).
		Watches(&corev1.Secret{}, handler.EnqueueRequestsFromMapFunc(r.authsForSecret)).
		Complete(r)
}
