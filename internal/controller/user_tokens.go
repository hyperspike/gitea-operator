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
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	g "code.gitea.io/sdk/gitea"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"

	hyperv1 "hyperspike.io/gitea-operator/api/v1"
)

// Annotations on a token Secret recording which forge token it holds, so a
// token is recognised from its Secret even when the User's status lags
// behind, as it does while a status write is retried.
const (
	tokenIDAnnotation     = "hyperspike.io/token-id"
	tokenScopesAnnotation = "hyperspike.io/token-scopes"
)

// tokenSecretName is the Secret an access token is written to.
func tokenSecretName(user *hyperv1.User, t *hyperv1.AccessToken) string {
	if t.SecretName != "" {
		return t.SecretName
	}
	return user.Name + "-" + t.Name + "-token"
}

// existingPassword reads the user's password from its Secret. Unlike
// password, it doesn't create the Secret: a new random password wouldn't be
// the account's.
func (r *UserReconciler) existingPassword(ctx context.Context, user *hyperv1.User) (string, error) {
	name, key := passwordRef(user)
	secret := &corev1.Secret{}
	if err := r.Get(ctx, types.NamespacedName{Name: name, Namespace: user.Namespace}, secret); err != nil {
		return "", fmt.Errorf("reading the password secret %s: %w", name, err)
	}
	pw, ok := secret.Data[key]
	if !ok || len(pw) == 0 {
		return "", fmt.Errorf("the password secret %s has no key %q", name, key)
	}
	return string(pw), nil
}

// asUser returns a client signed in as the user, which the forge requires
// for access tokens.
func (r *userSync) asUser(ctx context.Context, user *hyperv1.User) (*g.Client, error) {
	pw, err := r.existingPassword(ctx, user)
	if err != nil {
		return nil, err
	}
	return r.h.AsUser(ctx, user.Name, pw)
}

func listTokens(h *g.Client) (map[string]*g.AccessToken, error) {
	tokens := map[string]*g.AccessToken{}
	for page := 1; ; page++ {
		batch, _, err := h.ListAccessTokens(g.ListAccessTokensOptions{
			ListOptions: g.ListOptions{Page: page, PageSize: giteaPageSize},
		})
		if err != nil {
			return nil, fmt.Errorf("listing access tokens as the user: %w", err)
		}
		for _, t := range batch {
			tokens[t.Name] = t
		}
		if len(batch) < giteaPageSize {
			return tokens, nil
		}
	}
}

// heldToken is the forge token a token Secret holds.
type heldToken struct {
	// ok is set when the Secret exists and holds a token.
	ok bool
	// id and scopes are what the Secret's annotations record; id is 0 when
	// they record nothing.
	id     int64
	scopes []string
}

// tokenSecret reads a token Secret, reporting the token it holds. One that
// exists but doesn't belong to the User is an error, so the operator never
// overwrites a Secret it didn't create.
func (r *UserReconciler) tokenSecret(ctx context.Context, user *hyperv1.User, name string) (heldToken, error) {
	secret := &corev1.Secret{}
	err := r.Get(ctx, types.NamespacedName{Name: name, Namespace: user.Namespace}, secret)
	if apierrors.IsNotFound(err) {
		return heldToken{}, nil
	}
	if err != nil {
		return heldToken{}, err
	}
	if !metav1.IsControlledBy(secret, user) {
		return heldToken{}, fmt.Errorf("secret %s exists and doesn't belong to the user", name)
	}
	held := heldToken{ok: len(secret.Data["token"]) > 0}
	if id, err := strconv.ParseInt(secret.Annotations[tokenIDAnnotation], 10, 64); err == nil {
		held.id = id
		if s := secret.Annotations[tokenScopesAnnotation]; s != "" {
			held.scopes = strings.Split(s, ",")
		}
	}
	return held, nil
}

// duplicateTokenSecrets returns the Secret names more than one of the
// user's tokens would be written to; each would overwrite the other.
func duplicateTokenSecrets(user *hyperv1.User) map[string]bool {
	seen := map[string]bool{}
	dup := map[string]bool{}
	for i := range user.Spec.Tokens {
		name := tokenSecretName(user, &user.Spec.Tokens[i])
		if seen[name] {
			dup[name] = true
		}
		seen[name] = true
	}
	return dup
}

// syncTokens creates the spec's access tokens and writes each to its
// Secret. The forge shows a token only when it creates it, so a token is
// replaced, the old one deleted, when its Secret is gone, when the forge no
// longer has it, or when its scopes or Secret change. Tokens the spec drops
// are deleted with their Secrets.
func (r *userSync) syncTokens(ctx context.Context, user *hyperv1.User) error {
	if len(user.Spec.Tokens) == 0 && len(user.Status.Tokens) == 0 {
		return nil
	}
	h, err := r.asUser(ctx, user)
	if err != nil {
		return err
	}
	existing, err := listTokens(h)
	if err != nil {
		return err
	}

	var errs []error
	dup := duplicateTokenSecrets(user)
	for i := range user.Spec.Tokens {
		t := &user.Spec.Tokens[i]
		if name := tokenSecretName(user, t); dup[name] {
			errs = append(errs, fmt.Errorf("access token %s: secret %s is also another token's", t.Name, name))
			continue
		}
		if err := r.syncToken(ctx, h, user, t, existing); err != nil {
			errs = append(errs, fmt.Errorf("access token %s: %w", user.Spec.Tokens[i].Name, err))
		}
	}
	user.Status.Tokens = slices.DeleteFunc(user.Status.Tokens, func(st hyperv1.AccessTokenStatus) bool {
		if slices.ContainsFunc(user.Spec.Tokens, func(t hyperv1.AccessToken) bool { return t.Name == st.Name }) {
			return false
		}
		if err := r.revokeToken(ctx, h, user, st, existing); err != nil {
			errs = append(errs, fmt.Errorf("access token %s: %w", st.Name, err))
			return false
		}
		return true
	})
	if len(user.Status.Tokens) == 0 {
		user.Status.Tokens = nil
	}
	return errors.Join(errs...)
}

func (r *userSync) syncToken(ctx context.Context, h *g.Client, user *hyperv1.User, t *hyperv1.AccessToken,
	existing map[string]*g.AccessToken) error {
	secretName := tokenSecretName(user, t)
	i := slices.IndexFunc(user.Status.Tokens, func(st hyperv1.AccessTokenStatus) bool { return st.Name == t.Name })
	var st *hyperv1.AccessTokenStatus
	if i >= 0 {
		st = &user.Status.Tokens[i]
	}
	held, err := r.tokenSecret(ctx, user, secretName)
	if err != nil {
		return err
	}
	forge := existing[t.Name]
	if held.ok && forge != nil {
		// The Secret records the token it holds, so it is trusted over a
		// status that may not have caught up with the last write.
		if held.id == forge.ID && sameSet(held.scopes, t.Scopes) {
			entry := hyperv1.AccessTokenStatus{Name: t.Name, ID: forge.ID, SecretName: secretName, Scopes: slices.Clone(t.Scopes)}
			if st == nil {
				user.Status.Tokens = append(user.Status.Tokens, entry)
				return nil
			}
			if st.SecretName != "" && st.SecretName != secretName {
				if err := r.deleteTokenSecret(ctx, user, st.SecretName); err != nil {
					return err
				}
			}
			*st = entry
			return nil
		}
		// A Secret written before the annotations existed.
		if held.id == 0 && st != nil && forge.ID == st.ID &&
			st.SecretName == secretName && sameSet(st.Scopes, t.Scopes) {
			return nil
		}
	}

	if forge != nil {
		if resp, err := h.DeleteAccessToken(forge.ID); err != nil && !isNotFound(resp) {
			return fmt.Errorf("deleting the old token: %w", err)
		}
		delete(existing, t.Name)
	}
	scopes := make([]g.AccessTokenScope, 0, len(t.Scopes))
	for _, s := range t.Scopes {
		scopes = append(scopes, g.AccessTokenScope(s))
	}
	created, _, err := h.CreateAccessToken(g.CreateAccessTokenOption{Name: t.Name, Scopes: scopes})
	if err != nil {
		return fmt.Errorf("creating: %w", err)
	}
	if err := r.writeTokenSecret(ctx, user, secretName, created, t.Scopes); err != nil {
		// The token can't be shown again; don't leave it behind.
		_, _ = h.DeleteAccessToken(created.ID)
		return fmt.Errorf("writing secret %s: %w", secretName, err)
	}
	log.FromContext(ctx).Info("created access token", "user", user.Name, "token", t.Name, "secret", secretName)

	if st != nil && st.SecretName != "" && st.SecretName != secretName {
		if err := r.deleteTokenSecret(ctx, user, st.SecretName); err != nil {
			return err
		}
	}
	entry := hyperv1.AccessTokenStatus{Name: t.Name, ID: created.ID, SecretName: secretName, Scopes: slices.Clone(t.Scopes)}
	if st != nil {
		*st = entry
	} else {
		user.Status.Tokens = append(user.Status.Tokens, entry)
	}
	return nil
}

func (r *UserReconciler) writeTokenSecret(ctx context.Context, user *hyperv1.User, name string,
	token *g.AccessToken, scopes []string) error {
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: user.Namespace}}
	_, err := controllerutil.CreateOrUpdate(ctx, r.Client, secret, func() error {
		if secret.CreationTimestamp.IsZero() {
			secret.Labels = labels(user.Name)
		} else if !metav1.IsControlledBy(secret, user) {
			return fmt.Errorf("secret %s exists and doesn't belong to the user", name)
		}
		if secret.Annotations == nil {
			secret.Annotations = map[string]string{}
		}
		secret.Annotations[tokenIDAnnotation] = strconv.FormatInt(token.ID, 10)
		secret.Annotations[tokenScopesAnnotation] = strings.Join(scopes, ",")
		secret.Type = corev1.SecretTypeOpaque
		secret.Data = map[string][]byte{"token": []byte(token.Token), "username": []byte(user.Name)}
		return controllerutil.SetControllerReference(user, secret, r.Scheme)
	})
	return err
}

// deleteTokenSecret deletes a token Secret the User owns.
func (r *UserReconciler) deleteTokenSecret(ctx context.Context, user *hyperv1.User, name string) error {
	secret := &corev1.Secret{}
	if err := r.Get(ctx, types.NamespacedName{Name: name, Namespace: user.Namespace}, secret); err != nil {
		return client.IgnoreNotFound(err)
	}
	if !metav1.IsControlledBy(secret, user) {
		return nil
	}
	return client.IgnoreNotFound(r.Delete(ctx, secret))
}

// revokeToken deletes a token the operator created, and its Secret.
func (r *userSync) revokeToken(ctx context.Context, h *g.Client, user *hyperv1.User, st hyperv1.AccessTokenStatus,
	existing map[string]*g.AccessToken) error {
	if t, ok := existing[st.Name]; ok && (st.ID == 0 || t.ID == st.ID) {
		if resp, err := h.DeleteAccessToken(t.ID); err != nil && !isNotFound(resp) {
			return fmt.Errorf("deleting: %w", err)
		}
	}
	return r.deleteTokenSecret(ctx, user, st.SecretName)
}

// revokeTokens deletes every token the operator created for the user, ahead
// of deleting the account: if the forge refuses the account's deletion, its
// tokens must not outlive the User.
func (r *userSync) revokeTokens(ctx context.Context, user *hyperv1.User) error {
	if len(user.Status.Tokens) == 0 {
		return nil
	}
	h, err := r.asUser(ctx, user)
	if err != nil {
		return err
	}
	existing, err := listTokens(h)
	if err != nil {
		return err
	}
	var errs []error
	for _, st := range user.Status.Tokens {
		if err := r.revokeToken(ctx, h, user, st, existing); err != nil {
			errs = append(errs, fmt.Errorf("access token %s: %w", st.Name, err))
		}
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	user.Status.Tokens = nil
	return nil
}
