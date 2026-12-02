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

	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	"hyperspike.io/gitea-operator/anvil/internal/backend"
	hyperv1 "hyperspike.io/gitea-operator/api/v1"
	corev1 "k8s.io/api/core/v1"
)

// AuthReconciler reconciles a Auth object
type AuthReconciler struct {
	client.Client
	Scheme  *runtime.Scheme
	Backend backend.Backend
}

const authFinalizer = "auth.hyperspike.io/finalizer"

// +kubebuilder:rbac:groups=hyperspike.io,resources=auths,verbs=get;list;watch
// +kubebuilder:rbac:groups=hyperspike.io,resources=auths/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=hyperspike.io,resources=auths/finalizers,verbs=update

// Reconcile is part of the main kubernetes reconciliation loop which aims to
// move the current state of the cluster closer to the desired state.
// TODO(user): Modify the Reconcile function to compare the state specified by
// the Auth object against the actual cluster state, and then
// perform operations to make the cluster state reflect the state specified by
// the user.
//
// For more details, check Reconcile and its Result here:
// - https://pkg.go.dev/sigs.k8s.io/controller-runtime@v0.19.0/pkg/reconcile
func (r *AuthReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := log.FromContext(ctx)

	var auth hyperv1.Auth
	if err := r.Get(ctx, req.NamespacedName, &auth); err != nil {
		if errors.IsNotFound(err) {
			logger.Info("Auth resource not found. Ignoring since object must be deleted")
			return ctrl.Result{}, nil
		}
		logger.Error(err, "Failed to get Auth", "name", req.Name, "namespace", req.Namespace)
		return ctrl.Result{}, err
	}

	if auth.Spec.Provider == "" {
		logger.Info("Auth provider not set. Ignoring")
		return ctrl.Result{}, nil
	}

	if auth.DeletionTimestamp.IsZero() {
		if !containsString(auth.Finalizers, authFinalizer) {
			if err := r.addSource(ctx, &auth); err != nil {
				logger.Error(err, "Failed to add source", "name", auth.Name)
				return ctrl.Result{}, err
			}
			auth.Finalizers = append(auth.Finalizers, authFinalizer)
			if err := r.Update(ctx, &auth); err != nil {
				logger.Error(err, "Failed to add finalizer", "name", auth.Name)
				return ctrl.Result{}, err
			}
		}
	} else {
		if containsString(auth.Finalizers, authFinalizer) {
			if err := r.deleteSource(ctx, &auth); err != nil {
				logger.Error(err, "Failed to delete source", "name", auth.Name)
				return ctrl.Result{}, err
			}
			auth.Finalizers = removeString(auth.Finalizers, authFinalizer)
			if err := r.Update(ctx, &auth); err != nil {
				logger.Error(err, "Failed to remove finalizer", "name", auth.Name)
				return ctrl.Result{}, err
			}
		}
	}

	return ctrl.Result{}, nil
}

func (r *AuthReconciler) addSource(ctx context.Context, auth *hyperv1.Auth) error {
	logger := log.FromContext(ctx)
	if err := r.Backend.InitDB(ctx); err != nil {
		logger.Error(err, "Failed to initialize database")
		return err
	}
	clientID, err := r.getSecret(ctx, auth.Namespace, &auth.Spec.ClientID)
	if err != nil {
		logger.Error(err, "Failed to get clientID secret", "name", auth.Name)
		return err
	}
	clientSecret, err := r.getSecret(ctx, auth.Namespace, &auth.Spec.ClientSecret)
	if err != nil {
		logger.Error(err, "Failed to get clientSecret secret", "name", auth.Name)
		return err
	}
	logger.Info("Creating source", "name", auth.Name, "provider", auth.Spec.Provider)
	if err := r.Backend.CreateOAuth2Source(ctx, backend.OAuth2Source{
		Name:             auth.Name,
		Provider:         auth.Spec.Provider,
		ClientID:         clientID,
		ClientSecret:     clientSecret,
		Scopes:           auth.Spec.Scopes,
		AutoDiscoveryURL: auth.Spec.AutoDiscoveryURL,
		GroupClaimName:   auth.Spec.GroupClaimName,
	}); err != nil {
		logger.Error(err, "Failed to create auth source", "name", auth.Name)
		return err
	}
	return nil
}

func (r *AuthReconciler) deleteSource(ctx context.Context, auth *hyperv1.Auth) error {
	logger := log.FromContext(ctx)
	if err := r.Backend.InitDB(ctx); err != nil {
		logger.Error(err, "Failed to initialize database", "name", auth.Name)
		return err
	}
	// TODO: this always deletes source ID 1 rather than the source created
	// for this Auth; look it up by name instead.
	return r.Backend.DeleteOAuth2Source(ctx, 1)
}

// A utility function to get a secret via a secretkeyref/secretkeyselector
func (r *AuthReconciler) getSecret(ctx context.Context, ns string, secretKeyRef *corev1.SecretKeySelector) (string, error) {
	secret := &corev1.Secret{}
	if err := r.Get(ctx, types.NamespacedName{
		Namespace: ns,
		Name:      secretKeyRef.Name,
	}, secret); err != nil {
		return "", err
	}
	return string(secret.Data[secretKeyRef.Key]), nil
}

func containsString(slice []string, s string) bool {
	for _, v := range slice {
		if v == s {
			return true
		}
	}
	return false
}

func removeString(slice []string, s string) []string {
	for i, v := range slice {
		if v == s {
			return append(slice[:i], slice[i+1:]...)
		}
	}
	return slice
}

// SetupWithManager sets up the controller with the Manager.
func (r *AuthReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		// Uncomment the following line adding a pointer to an instance of the controlled resource as an argument
		For(&hyperv1.Auth{}).
		Complete(r)
}
