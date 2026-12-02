/*
Copyright 2025.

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
	"net/url"
	"strings"
	"time"

	g "code.gitea.io/sdk/gitea"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	log "sigs.k8s.io/controller-runtime/pkg/log"

	hyperv1 "hyperspike.io/gitea-operator/api/v1"
)

// MigrateRepoReconciler reconciles a MigrateRepo object
type MigrateRepoReconciler struct {
	client.Client
	Scheme   *runtime.Scheme
	Recorder events.EventRecorder
}

// +kubebuilder:rbac:groups=hyperspike.io,resources=migraterepoes,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=hyperspike.io,resources=migraterepoes/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=hyperspike.io,resources=migraterepoes/finalizers,verbs=update

// Reconcile migrates the repository at spec.url into Gitea under the
// referenced User or Org, keeps the description and visibility of the
// migrated repo in sync with the spec, and deletes it when the MigrateRepo is
// deleted. Progress and problems are reported as conditions and events.
//
//nolint:gocyclo
func (r *MigrateRepoReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := log.FromContext(ctx)

	repo := &hyperv1.MigrateRepo{}
	if err := r.Get(ctx, req.NamespacedName, repo); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	deleting := repo.GetDeletionTimestamp() != nil

	owner, h, err := resolveRepoOwner(ctx, r.Client, repo.Spec.User, repo.Spec.Org, repo.Namespace)
	if err != nil {
		switch {
		case deleting && apierrors.IsNotFound(err):
			logger.Info("repo owner no longer exists, releasing finalizer")
			return ctrl.Result{}, r.removeFinalizer(ctx, repo)
		case errors.Is(err, errNoRepoOwner), errors.Is(err, errTwoRepoOwners):
			// Retrying can't fix the spec; editing it triggers a new reconcile.
			r.warn(repo, "InvalidOwner", "Validate", err.Error())
			return ctrl.Result{}, r.setCondition(ctx, repo, conditionReady, metav1.ConditionFalse, "InvalidOwner", err.Error())
		case apierrors.IsNotFound(err):
			// Owners aren't watched, so poll for the owner to appear.
			msg := "repo owner not found: " + err.Error()
			return ctrl.Result{RequeueAfter: 30 * time.Second},
				r.setCondition(ctx, repo, conditionReady, metav1.ConditionFalse, "OwnerNotFound", msg)
		}
		return ctrl.Result{}, err
	}
	if h == nil {
		msg := fmt.Sprintf("waiting for %s %q and its Gitea instance to be ready", owner.kind(), owner.name)
		logger.Info(msg)
		return ctrl.Result{RequeueAfter: 10 * time.Second},
			r.setCondition(ctx, repo, conditionReady, metav1.ConditionFalse, "OwnerNotReady", msg)
	}

	if deleting {
		if controllerutil.ContainsFinalizer(repo, repoFinalizer) {
			logger.Info("Deleting migrated repo", "repo", repo.Name)
			if err := deleteGiteaRepo(h.Client, owner, repo.Name); err != nil {
				r.warn(repo, "DeleteFailed", "Delete", err.Error())
				return ctrl.Result{}, err
			}
			return ctrl.Result{}, r.removeFinalizer(ctx, repo)
		}
		return ctrl.Result{}, nil
	}

	if !controllerutil.ContainsFinalizer(repo, repoFinalizer) {
		controllerutil.AddFinalizer(repo, repoFinalizer)
		if err := r.Update(ctx, repo); err != nil {
			return ctrl.Result{}, err
		}
	}

	res, err := migrateRepo(ctx, h.Client, owner, repo, func() (string, error) { return r.authToken(ctx, repo) })
	if err != nil {
		reason := "SyncFailed"
		if res.missing {
			reason = "MigrationFailed"
		}
		r.warn(repo, reason, "Migrate", err.Error())
		if serr := r.setCondition(ctx, repo, conditionReady, metav1.ConditionFalse, reason, err.Error()); serr != nil {
			logger.Error(serr, "failed to update MigrateRepo status")
		}
		return ctrl.Result{}, err
	}
	fullName := owner.name + "/" + repo.Name
	if res.migrated {
		r.Recorder.Eventf(repo, nil, corev1.EventTypeNormal, "Migrated", "Migrate", "migrated %s to %s", repo.Spec.URL, fullName)
	}
	if res.updated {
		r.Recorder.Eventf(repo, nil, corev1.EventTypeNormal, "Updated", "Update", "updated description and visibility of %s", fullName)
	}
	if err := r.setCondition(ctx, repo, conditionReady, metav1.ConditionTrue, "Migrated", fullName+" exists in Gitea"); err != nil {
		return ctrl.Result{}, err
	}
	if len(res.drift) > 0 {
		msg := fmt.Sprintf("%s cannot change after migration; delete and recreate the MigrateRepo to migrate again",
			strings.Join(res.drift, " and "))
		if !meta.IsStatusConditionPresentAndEqual(repo.Status.Conditions, conditionSynced, metav1.ConditionFalse) {
			r.warn(repo, "ImmutableFieldChanged", "Update", msg)
		}
		return ctrl.Result{}, r.setCondition(ctx, repo, conditionSynced, metav1.ConditionFalse, "ImmutableFieldChanged", msg)
	}
	return ctrl.Result{}, r.setCondition(ctx, repo, conditionSynced, metav1.ConditionTrue, "Synced", fullName+" matches the spec")
}

func (r *MigrateRepoReconciler) removeFinalizer(ctx context.Context, repo *hyperv1.MigrateRepo) error {
	if !controllerutil.RemoveFinalizer(repo, repoFinalizer) {
		return nil
	}
	return r.Update(ctx, repo)
}

// authToken reads the access token spec.authToken points at, or returns ""
// when none is configured.
func (r *MigrateRepoReconciler) authToken(ctx context.Context, repo *hyperv1.MigrateRepo) (string, error) {
	ref := repo.Spec.AuthToken
	if ref == nil {
		return "", nil
	}
	secret := &corev1.Secret{}
	if err := r.Get(ctx, types.NamespacedName{Name: ref.Name, Namespace: repo.Namespace}, secret); err != nil {
		return "", fmt.Errorf("reading authToken secret %q: %w", ref.Name, err)
	}
	token, ok := secret.Data[ref.Key]
	if !ok || len(token) == 0 {
		return "", fmt.Errorf("authToken secret %q has no key %q", ref.Name, ref.Key)
	}
	return string(token), nil
}

func (r *MigrateRepoReconciler) warn(repo *hyperv1.MigrateRepo, reason, action, note string) {
	r.Recorder.Eventf(repo, nil, corev1.EventTypeWarning, reason, action, "%s", note)
}

func (r *MigrateRepoReconciler) setCondition(ctx context.Context, repo *hyperv1.MigrateRepo,
	conditionType string, status metav1.ConditionStatus, reason, message string) error {
	return setCondition(ctx, r.Client, repo, &repo.Status.Conditions, conditionType, status, reason, message)
}

// migrateResult reports what migrateRepo did.
type migrateResult struct {
	// missing is true when the repo did not exist and a migration was attempted.
	missing bool
	// migrated is true when the repo was migrated by this call.
	migrated bool
	// updated is true when the description or visibility was edited.
	updated bool
	// drift lists spec fields that changed but can't be applied to an
	// already-migrated repo.
	drift []string
}

// migrateRepo migrates spec.url to owner/repo. If the repo already exists, it
// syncs the fields Gitea allows editing and reports the ones it doesn't.
// authToken is only called when a migration is needed.
func migrateRepo(ctx context.Context, h *g.Client, owner repoOwner, repo *hyperv1.MigrateRepo,
	authToken func() (string, error)) (migrateResult, error) {
	logger := log.FromContext(ctx)
	var res migrateResult

	existing, resp, err := h.GetRepo(owner.name, repo.Name)
	if err == nil {
		return syncMigratedRepo(ctx, h, owner, repo, existing)
	}
	if resp == nil || resp.StatusCode != http.StatusNotFound {
		return res, err
	}
	res.missing = true
	serviceType, err := lookupGitService(repo.Spec.Service)
	if err != nil {
		return res, err
	}
	token, err := authToken()
	if err != nil {
		return res, err
	}
	logger.Info("migrating repo", owner.kind(), owner.name, "repo", repo.Name, "url", repo.Spec.URL)
	if _, _, err = h.MigrateRepo(g.MigrateRepoOption{
		RepoName:    repo.Name,
		RepoOwner:   owner.name,
		CloneAddr:   repo.Spec.URL,
		Description: repo.Spec.Description,
		Private:     repo.Spec.Private,
		Service:     serviceType,
		Mirror:      repo.Spec.Mirror,
		AuthToken:   token,
	}); err != nil {
		return res, errors.Join(err, removeFailedMigration(h, owner, repo.Name))
	}
	res.migrated = true
	return res, nil
}

// removeFailedMigration deletes the empty repo a failed migration leaves
// behind in Gitea and Forgejo. Left there, the next reconcile would find it
// and report the repo as migrated. It didn't exist before the migration was
// attempted, so nothing else is lost, and the next reconcile migrates again.
func removeFailedMigration(h *g.Client, owner repoOwner, name string) error {
	_, resp, err := h.GetRepo(owner.name, name)
	if resp != nil && resp.StatusCode == http.StatusNotFound {
		return nil
	}
	if err != nil {
		return fmt.Errorf("checking for a repo left by the failed migration: %w", err)
	}
	if _, err := h.DeleteRepo(owner.name, name); err != nil {
		return fmt.Errorf("deleting the repo left by the failed migration: %w", err)
	}
	return nil
}

func syncMigratedRepo(ctx context.Context, h *g.Client, owner repoOwner, repo *hyperv1.MigrateRepo, existing *g.Repository) (migrateResult, error) {
	var res migrateResult
	if existing.Mirror != repo.Spec.Mirror {
		res.drift = append(res.drift, "mirror")
	}
	if existing.OriginalURL != "" && !sameRemote(existing.OriginalURL, repo.Spec.URL) {
		res.drift = append(res.drift, "url")
	}

	opt := g.EditRepoOption{}
	// Migrating from a service's API (github, gitea, ...) fills in the source
	// repo's description when none is given, so an empty spec.description
	// means "leave it alone" rather than "clear it".
	if repo.Spec.Description != "" && existing.Description != repo.Spec.Description {
		opt.Description = &repo.Spec.Description
	}
	if existing.Private != repo.Spec.Private {
		opt.Private = &repo.Spec.Private
	}
	if opt.Description == nil && opt.Private == nil {
		return res, nil
	}
	log.FromContext(ctx).Info("updating migrated repo", owner.kind(), owner.name, "repo", repo.Name)
	if _, _, err := h.EditRepo(owner.name, repo.Name, opt); err != nil {
		return res, err
	}
	res.updated = true
	return res, nil
}

// sameRemote reports whether two clone URLs point at the same repository,
// ignoring credentials (Gitea strips them), a trailing slash or ".git", and
// the case of the scheme and host.
func sameRemote(a, b string) bool {
	return normalizeRemote(a) == normalizeRemote(b)
}

func normalizeRemote(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return strings.TrimSuffix(strings.TrimSuffix(raw, "/"), ".git")
	}
	u.User = nil
	u.Scheme = strings.ToLower(u.Scheme)
	u.Host = strings.ToLower(u.Host)
	u.Path = strings.TrimSuffix(strings.TrimSuffix(u.Path, "/"), ".git")
	return u.String()
}

func lookupGitService(service string) (g.GitServiceType, error) {
	switch service {
	case "", "git":
		return g.GitServicePlain, nil
	case "github":
		return g.GitServiceGithub, nil
	case "gitlab":
		return g.GitServiceGitlab, nil
	case "gitea":
		return g.GitServiceGitea, nil
	case "gogs":
		return g.GitServiceGogs, nil
	default:
		return "", fmt.Errorf("unsupported git service type: %s", service)
	}
}

// SetupWithManager sets up the controller with the Manager.
func (r *MigrateRepoReconciler) SetupWithManager(mgr ctrl.Manager) error {
	b, err := watchSecretRefs(mgr, ctrl.NewControllerManagedBy(mgr), &hyperv1.MigrateRepo{},
		&hyperv1.MigrateRepoList{}, migrateRepoSecretRefs)
	if err != nil {
		return err
	}
	return b.For(&hyperv1.MigrateRepo{}).
		Named("migraterepo").
		Complete(r)
}
