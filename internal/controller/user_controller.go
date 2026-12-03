/*
Copyright 2024.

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
	"net/http"

	g "code.gitea.io/sdk/gitea"
	hclient "hyperspike.io/gitea-operator/internal/client"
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

	hyperv1 "hyperspike.io/gitea-operator/api/v1"
	corev1 "k8s.io/api/core/v1"
)

// UserReconciler reconciles a User object
type UserReconciler struct {
	client.Client
	Scheme   *runtime.Scheme
	Recorder events.EventRecorder
}

// userSync is one reconcile of a User, with the API client for its Gitea
// instance. The client is per request, so it isn't kept on the reconciler.
type userSync struct {
	*UserReconciler
	h *hclient.Client
}

const userFinalizer = "user.hyperspike.io/finalizer"

// +kubebuilder:rbac:groups=hyperspike.io,resources=users,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=hyperspike.io,resources=users/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=hyperspike.io,resources=users/finalizers,verbs=update

// Reconcile creates the User's account in its Gitea instance and keeps it in
// line with the spec, and deletes it when the User is deleted. The status is
// built in memory and written once, at the end.
func (r *UserReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	user := &hyperv1.User{}
	if err := r.Get(ctx, req.NamespacedName, user); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	before := user.DeepCopy()
	res, err := r.reconcileUser(ctx, user)
	changed := !equality.Semantic.DeepEqual(before.Status, user.Status)
	return finishStatus(ctx, r.Client, user, before, changed, res, err)
}

func (r *UserReconciler) reconcileUser(ctx context.Context, user *hyperv1.User) (ctrl.Result, error) {
	deleting := user.GetDeletionTimestamp() != nil
	// The finalizer goes on before the account is created, so a crash in
	// between can't leave an account the operator won't delete.
	if !deleting && controllerutil.AddFinalizer(user, userFinalizer) {
		if err := r.Update(ctx, user); err != nil {
			return ctrl.Result{}, err
		}
	}

	h, _, err := hclient.Build(ctx, r.Client, &user.Spec.Instance, user.Namespace)
	if err != nil {
		if apierrors.IsNotFound(err) && giteaGone(ctx, r.Client, user.Spec.Instance, user.Namespace) {
			if deleting {
				// No instance, so no account left to delete.
				return ctrl.Result{}, r.removeFinalizer(ctx, user)
			}
			// The Gitea is watched; its creation requeues the User.
			markCondition(user, &user.Status.Conditions, conditionReady, metav1.ConditionFalse, reasonGiteaNotFound, err.Error())
			return ctrl.Result{}, nil
		}
		markReadyCondition(user, &user.Status.Conditions, err, "", "", "")
		return ctrl.Result{}, err
	}
	if h == nil {
		if deleting && !user.Status.Provisioned {
			// The account was never created, so there's nothing to delete;
			// don't hold the User for a Gitea that may never be ready.
			return ctrl.Result{}, r.removeFinalizer(ctx, user)
		}
		markCondition(user, &user.Status.Conditions, conditionReady, metav1.ConditionFalse, reasonGiteaNotReady,
			fmt.Sprintf("waiting for gitea instance %q to be ready", user.Spec.Instance.Name))
		return waitForGitea(ctx, r.Client, instanceKey(user.Spec.Instance, user.Namespace)), nil
	}
	s := &userSync{UserReconciler: r, h: h}

	if deleting {
		if !controllerutil.ContainsFinalizer(user, userFinalizer) {
			return ctrl.Result{}, nil
		}
		if err := s.deleteUser(ctx, user); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{}, r.removeFinalizer(ctx, user)
	}

	err = s.upsertUser(ctx, user)
	if err != nil {
		markReadyCondition(user, &user.Status.Conditions, err, "", "", "")
		return ctrl.Result{}, err
	}
	user.Status.Provisioned = true
	// A failing token or Actions setting marks the User not Ready but
	// doesn't hold back the import of other forge accounts.
	err = s.syncUserSettings(ctx, user)
	markReadyCondition(user, &user.Status.Conditions, err, metav1.ConditionTrue, reasonSynced,
		"the account exists in the forge and matches the spec")
	return ctrl.Result{}, errors.Join(err, s.importUsers(ctx, user))
}

// importUsers creates a User for each forge account that has none, in the
// namespace of usr.
func (r *userSync) importUsers(ctx context.Context, usr *hyperv1.User) error {
	users, err := r.listUsers(ctx)
	if err != nil {
		return err
	}
	gitUsers, err := r.listGitUsers(ctx)
	if err != nil {
		return err
	}
	for _, u := range gitUsers {
		found := false
		for _, existing := range users {
			if existing.Name == u.UserName {
				found = true
				break
			}
		}
		if !found {
			if err := r.createUser(ctx, usr, u); err != nil {
				return err
			}
		}
	}
	return nil
}

func (r *UserReconciler) removeFinalizer(ctx context.Context, user *hyperv1.User) error {
	if !controllerutil.RemoveFinalizer(user, userFinalizer) {
		return nil
	}
	return r.Update(ctx, user)
}

// passwordRef is spec.password with the documented defaults filled in, so a
// User that leaves it out still gets a generated password.
func passwordRef(user *hyperv1.User) (name, key string) {
	name, key = user.Spec.Password.Name, user.Spec.Password.Key
	if name == "" {
		name = user.Name + "-password"
	}
	if key == "" {
		key = "password"
	}
	return name, key
}

func (r *UserReconciler) password(ctx context.Context, user *hyperv1.User) (string, error) {
	name, key := passwordRef(user)
	secret := &corev1.Secret{}
	err := r.Get(ctx, types.NamespacedName{Name: name, Namespace: user.Namespace}, secret)
	if err != nil {
		if apierrors.IsNotFound(err) {
			secret.Name = name
			secret.Namespace = user.Namespace
			pw, err := randString(16)
			if err != nil {
				return "", err
			}
			secret.Data = map[string][]byte{key: []byte(pw)}
			if err := r.Create(ctx, secret); err != nil {
				return "", err
			}
			return pw, nil
		}
		return "", err
	}
	return string(secret.Data[key]), nil
}

func compareUsers(u1, u2 *g.User) bool {
	if u1.Email != u2.Email {
		return false
	}
	if u1.FullName != u2.FullName {
		return false
	}
	if u1.IsAdmin != u2.IsAdmin {
		return false
	}
	if u1.IsActive != u2.IsActive {
		return false
	}
	return true
}

func (r *userSync) upsertUser(ctx context.Context, user *hyperv1.User) error {
	logger := log.FromContext(ctx)
	fetched, res, err := r.h.GetUserInfo(user.Name)
	if err != nil && res.StatusCode != 404 {
		return err
	}
	loginName := user.Spec.LoginName
	if loginName == "" {
		loginName = user.Name
	}
	// Users the operator manages are always active. Gitea and Forgejo create
	// admin-API users active, but older releases, or an admin in the web UI,
	// can leave one inactive, and it then can't sign in.
	want := &g.User{
		Email:    user.Spec.Email,
		FullName: user.Spec.FullName,
		IsAdmin:  user.Spec.Admin,
		IsActive: true,
	}
	if fetched != nil && res.StatusCode == 200 {
		if err := r.reconcileSSHKeys(user); err != nil {
			return err
		}
		if !compareUsers(want, fetched) {
			logger.Info("updating user", "user", user.Name, "instance", user.Spec.Instance.Name)
			if _, err := r.h.AdminEditUser(user.Name, g.EditUserOption{
				Email:     &user.Spec.Email,
				FullName:  &user.Spec.FullName,
				LoginName: loginName,
				Admin:     new(user.Spec.Admin),
				Active:    new(true),
			}); err != nil {
				logger.Error(err, "failed to update user", "user", user.Name)
				return err
			}
		}
		return nil
	}
	pw, err := r.password(ctx, user)
	if err != nil {
		return err
	}
	created, _, err := r.h.AdminCreateUser(g.CreateUserOption{
		FullName:           user.Spec.FullName,
		Email:              user.Spec.Email,
		LoginName:          loginName,
		Username:           user.Name,
		SendNotify:         user.Spec.SendNotify,
		SourceID:           user.Spec.SourceId,
		MustChangePassword: new(false),
		Password:           pw,
	})
	if err != nil {
		logger.Error(err, "failed to create user", "user", user.Name)
		return err
	}
	if created != nil && !created.IsActive {
		if _, err := r.h.AdminEditUser(user.Name, g.EditUserOption{
			LoginName: loginName,
			Active:    new(true),
		}); err != nil {
			logger.Error(err, "failed to activate user", "user", user.Name)
			return err
		}
	}

	if err := r.reconcileSSHKeys(user); err != nil {
		logger.Error(err, "failed to add ssh keys", "user", user.Name)
		return err
	}
	return nil
}

func (r *UserReconciler) createUser(ctx context.Context, usr *hyperv1.User, gitUser *g.User) error {
	logger := log.FromContext(ctx)
	user := &hyperv1.User{
		ObjectMeta: ctrl.ObjectMeta{
			Name:      gitUser.UserName,
			Namespace: usr.Namespace,
		},
		Spec: hyperv1.UserSpec{
			Email:    gitUser.Email,
			FullName: gitUser.FullName,
			SourceId: gitUser.SourceID,
			Admin:    gitUser.IsAdmin,
			Instance: usr.Spec.Instance,
		},
	}
	if err := r.Create(ctx, user); err != nil {
		logger.Error(err, "failed to create user", "user", gitUser.UserName)
		return err
	}
	return nil
}

func (r *userSync) listGitUsers(ctx context.Context) ([]*g.User, error) {
	logger := log.FromContext(ctx)
	users, _, err := r.h.AdminListUsers(g.AdminListUsersOptions{})
	if err != nil {
		logger.Error(err, "failed to list users")
		return nil, err
	}
	return users, nil
}

func (r *UserReconciler) listUsers(ctx context.Context) ([]hyperv1.User, error) {
	users := &hyperv1.UserList{}
	if err := r.List(ctx, users); err != nil {
		return nil, err
	}
	return users.Items, nil
}

// sshKeyTitle is the title the operator gives the keys it adds, which is how
// it tells them from keys the user added in the forge. Earlier releases used
// the same title, so their keys are recognised too.
func sshKeyTitle(user *hyperv1.User) string {
	return user.Name + "-key"
}

// reconcileSSHKeys adds the spec's keys the account doesn't have, and removes
// keys the operator added that the spec no longer lists. Keys the user added
// themselves, under any other title, are left alone. Keys are compared by
// type and body, since the forge may not keep a key's comment.
func (r *userSync) reconcileSSHKeys(user *hyperv1.User) error {
	keys, _, err := r.h.ListPublicKeys(user.Name, g.ListPublicKeysOptions{})
	if err != nil {
		return err
	}
	want := make(map[string]string, len(user.Spec.SSHkeys))
	for _, k := range user.Spec.SSHkeys {
		want[sshKeyBody(k)] = k
	}
	have := make(map[string]bool, len(keys))
	var errs []error
	for _, key := range keys {
		body := sshKeyBody(key.Key)
		have[body] = true
		if _, ok := want[body]; ok || key.Title != sshKeyTitle(user) {
			continue
		}
		if _, err := r.h.AdminDeleteUserPublicKey(user.Name, int(key.ID)); err != nil {
			errs = append(errs, fmt.Errorf("removing ssh key %d: %w", key.ID, err))
		}
	}
	for _, k := range user.Spec.SSHkeys {
		body := sshKeyBody(k)
		if have[body] {
			continue
		}
		have[body] = true
		if _, _, err := r.h.AdminCreateUserPublicKey(user.Name, g.CreateKeyOption{Key: k, Title: sshKeyTitle(user)}); err != nil {
			errs = append(errs, fmt.Errorf("adding ssh key %q: %w", body, err))
		}
	}
	return errors.Join(errs...)
}

// deleteUser deletes the user's forge account. An account that is already
// gone, deleted in the forge, counts as deleted, so the finalizer can be
// released.
//
// The forge refuses to delete a member of any org, so the user leaves its
// orgs first: the memberships would go with the account, and an Org whose
// team still lists the user reports it as missing. The forge also refuses
// while the user owns repositories, and won't remove an org's last owner;
// those are left for a person to resolve. Each refusal is a Warning event on
// the User and an error, so the finalizer is kept and the delete retried.
func (r *userSync) deleteUser(ctx context.Context, user *hyperv1.User) error {
	// Deleting the account deletes its tokens too; revoking them first
	// covers the forge refusing the account's deletion.
	revokeErr := r.revokeTokens(ctx, user)
	if err := r.leaveOrgs(ctx, user.Name); err != nil {
		r.warn(user, "DeleteRefused", "the forge account can't leave its orgs: %v", err)
		return err
	}
	resp, err := r.h.AdminDeleteUser(user.Name)
	if err != nil && resp != nil && resp.StatusCode == http.StatusNotFound {
		return nil
	}
	if err != nil {
		r.warn(user, "DeleteRefused", "the forge refused to delete the account: %v", err)
		return errors.Join(err, revokeErr)
	}
	return nil
}

// syncUserSettings applies the user's Actions settings, through Sudo since
// they belong to the authenticated user, and its access tokens.
func (r *userSync) syncUserSettings(ctx context.Context, user *hyperv1.User) error {
	var actionsErr error
	if user.Spec.Actions != nil || user.Status.Actions != nil {
		sudo, err := r.h.Sudo(ctx, user.Name)
		if err == nil {
			err = syncActions(ctx, r.Client, user.Namespace, userActions{h: sudo}, user.Spec.Actions, &user.Status.Actions)
		}
		actionsErr = err
	}
	return errors.Join(actionsErr, r.syncTokens(ctx, user))
}

// leaveOrgs removes the user from every org it belongs to. A user the forge
// doesn't have belongs to none.
func (r *userSync) leaveOrgs(ctx context.Context, name string) error {
	var orgs []*g.Organization
	for page := 1; ; page++ {
		batch, resp, err := r.h.ListUserOrgs(name, g.ListOrgsOptions{
			ListOptions: g.ListOptions{Page: page, PageSize: giteaPageSize},
		})
		if err != nil && resp != nil && resp.StatusCode == http.StatusNotFound {
			return nil
		}
		if err != nil {
			return fmt.Errorf("listing orgs: %w", err)
		}
		orgs = append(orgs, batch...)
		if len(batch) < giteaPageSize {
			break
		}
	}
	var errs []error
	for _, org := range orgs {
		if _, err := r.h.DeleteOrgMembership(org.Name, name); err != nil {
			errs = append(errs, fmt.Errorf("leaving org %s: %w", org.Name, err))
			continue
		}
		log.FromContext(ctx).Info("removed user from org before deleting it", "user", name, "org", org.Name)
	}
	return errors.Join(errs...)
}

// warn records a Warning event on the user, when the reconciler has a
// recorder.
func (r *UserReconciler) warn(user *hyperv1.User, reason, note string, args ...any) {
	if r.Recorder == nil {
		return
	}
	r.Recorder.Eventf(user, nil, corev1.EventTypeWarning, reason, "Delete", note, args...)
}

// SetupWithManager sets up the controller with the Manager.
func (r *UserReconciler) SetupWithManager(mgr ctrl.Manager) error {
	b, err := watchSecretRefs(mgr, ctrl.NewControllerManagedBy(mgr), &hyperv1.User{}, &hyperv1.UserList{}, userSecretRefs)
	if err != nil {
		return err
	}
	return b.
		For(&hyperv1.User{}).
		// Token Secrets: deleting one replaces its token.
		Owns(&corev1.Secret{}).
		Watches(&hyperv1.Gitea{}, usersOnGitea(mgr.GetClient()), readinessChanged).
		Complete(r)
}
