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
	"strings"
	"time"

	g "code.gitea.io/sdk/gitea"
	"k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"

	hyperv1 "hyperspike.io/forge-operator/api/v1"
)

// RepoReconciler reconciles a Repo object
type RepoReconciler struct {
	client.Client
	Scheme *runtime.Scheme
}

const repoFinalizer = "repo.hyperspike.io/finalizer"

// +kubebuilder:rbac:groups=hyperspike.io,resources=repoes,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=hyperspike.io,resources=repoes/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=hyperspike.io,resources=repoes/finalizers,verbs=update

// Reconcile creates the Gitea repository described by a Repo under the
// referenced User or Org, keeps its description and visibility in sync, and
// deletes it when the Repo is deleted. The status is built in memory and
// written once, at the end.
func (r *RepoReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	repo := &hyperv1.Repo{}
	if err := r.Get(ctx, req.NamespacedName, repo); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	before := repo.DeepCopy()
	res, err := r.reconcileRepo(ctx, repo)
	changed := !equality.Semantic.DeepEqual(before.Status, repo.Status)
	return finishStatus(ctx, r.Client, repo, before, changed, res, err)
}

func (r *RepoReconciler) reconcileRepo(ctx context.Context, repo *hyperv1.Repo) (ctrl.Result, error) {
	logger := log.FromContext(ctx)
	deleting := repo.GetDeletionTimestamp() != nil

	owner, h, err := resolveRepoOwner(ctx, r.Client, repo.Spec.User, repo.Spec.Org, repo.Namespace)
	if err != nil {
		if deleting && ownerOrGiteaGone(ctx, r.Client, owner, err) {
			// There is no Gitea account left to delete the repo from.
			logger.Info("repo owner or its gitea instance no longer exists, releasing finalizer")
			return ctrl.Result{}, r.removeFinalizer(ctx, repo)
		}
		if errors.Is(err, errOwnerNotFound) {
			// The owner is watched; its creation requeues the Repo.
			markCondition(repo, &repo.Status.Conditions, conditionReady, metav1.ConditionFalse, "OwnerNotFound", err.Error())
			return ctrl.Result{}, nil
		}
		markReadyCondition(repo, &repo.Status.Conditions, err, "", "", "")
		return ctrl.Result{}, err
	}
	if h == nil {
		markCondition(repo, &repo.Status.Conditions, conditionReady, metav1.ConditionFalse, "OwnerNotReady",
			fmt.Sprintf("waiting for %s %q and its gitea instance to be ready", owner.kind(), owner.name))
		return waitForOwner(ctx, r.Client, owner), nil
	}

	if deleting {
		if controllerutil.ContainsFinalizer(repo, repoFinalizer) {
			if err := deleteGiteaRepo(h.Client, owner, repo.GiteaName()); err != nil {
				return ctrl.Result{}, err
			}
			return ctrl.Result{}, r.removeFinalizer(ctx, repo)
		}
		return ctrl.Result{}, nil
	}

	// Add the finalizer before creating anything so a repo is never created
	// that the operator would not clean up.
	if !controllerutil.ContainsFinalizer(repo, repoFinalizer) {
		controllerutil.AddFinalizer(repo, repoFinalizer)
		if err := r.Update(ctx, repo); err != nil {
			return ctrl.Result{}, err
		}
	}

	settings := &repoSettings{c: r.Client, h: h.Client, api: callerFor(h), owner: owner.name,
		ownerIsUser: owner.isUser, name: repo.GiteaName(), repo: repo}
	settingsErr, err := ensureRepo(ctx, h.Client, owner, repo, func() error { return settings.sync(ctx) })
	if err == nil {
		repo.Status.Provisioned = true
	}
	err = errors.Join(err, settingsErr)
	if err == nil && len(settings.missingTeams) > 0 {
		// The owning Org is watched, so a team it creates requeues the Repo
		// at once; a team created in the web UI has no watch, hence the
		// retry.
		markCondition(repo, &repo.Status.Conditions, conditionReady, metav1.ConditionFalse, "TeamNotFound",
			fmt.Sprintf("waiting for team(s) %s in org %s", strings.Join(settings.missingTeams, ", "), owner.name))
		return ctrl.Result{RequeueAfter: time.Minute}, nil
	}
	markReadyCondition(repo, &repo.Status.Conditions, err, metav1.ConditionTrue, reasonSynced,
		"the repository exists in the forge and matches the spec")
	return ctrl.Result{}, err
}

func (r *RepoReconciler) removeFinalizer(ctx context.Context, repo *hyperv1.Repo) error {
	if !controllerutil.RemoveFinalizer(repo, repoFinalizer) {
		return nil
	}
	return r.Update(ctx, repo)
}

// ensureRepo creates owner/repo in Gitea if it does not exist, and otherwise
// brings its description, visibility and archived state in line with the
// spec, sending only the fields that differ; err reports a failure to do
// that. settings, when set, applies the rest of the spec (repoSettings);
// with the push mirror, its failure is returned as extrasErr and doesn't
// hold back the repository's own fields, archiving included.
//
// The extras run while the repository is writable: before archiving it, or
// after unarchiving it. While it stays archived they are skipped, since the
// forge refuses writes to an archived repository; changes to them wait
// until it is unarchived.
func ensureRepo(ctx context.Context, h *g.Client, owner repoOwner, repo *hyperv1.Repo,
	settings func() error) (extrasErr, err error) {
	extras := func() error {
		mirrorErr := ensurePushMirror(h, owner, repo.GiteaName(), repo.Spec.Mirror)
		if settings == nil {
			return mirrorErr
		}
		return errors.Join(mirrorErr, settings())
	}
	logger := log.FromContext(ctx)
	name := repo.GiteaName()

	existing, resp, err := h.GetRepo(owner.name, name)
	if err == nil {
		opt, changed := repoEdits(existing, repo)
		edit := func() error {
			if !changed {
				return nil
			}
			logger.Info("updating repo", "owner", owner.name, "ownerKind", owner.kind(), "repo", name)
			_, _, err := h.EditRepo(owner.name, name, opt)
			return err
		}
		if repo.Spec.Archived {
			if existing.Archived {
				return nil, edit()
			}
			// Apply the extras while the repository is still writable,
			// then archive it whatever they returned.
			extrasErr = extras()
			return extrasErr, edit()
		}
		err := edit()
		if err != nil && existing.Archived {
			// Still archived, so the extras would be refused.
			return nil, err
		}
		return extras(), err
	}
	if resp == nil || resp.StatusCode != http.StatusNotFound {
		return nil, err
	}

	logger.Info("creating repo", "owner", owner.name, "ownerKind", owner.kind(), "repo", name)
	if err := createRepo(h, owner, g.CreateRepoOption{
		Name:          name,
		Description:   repo.Spec.Description,
		Private:       repo.Spec.Private,
		Readme:        repo.Spec.Readme,
		License:       repo.Spec.License,
		DefaultBranch: repo.Spec.DefaultBranch,
		Gitignores:    repo.Spec.Gitignores,
		Template:      repo.Spec.Template,
		AutoInit:      repo.Spec.AutoInit,
		IssueLabels:   repo.Spec.IssueLabels,
	}); err != nil {
		return nil, err
	}
	extrasErr = extras()
	// A repository can't be created archived; archive it once it exists, after
	// the extras are applied.
	if repo.Spec.Archived {
		if _, _, err := h.EditRepo(owner.name, name, g.EditRepoOption{Archived: new(true)}); err != nil {
			return extrasErr, err
		}
	}
	return extrasErr, nil
}

// ensurePushMirror adds the push mirror the spec asks for, unless the
// repository already pushes to that remote. It runs on every reconcile, so a
// mirror added to an existing Repo is set up, and one that failed to be
// created is retried. Mirrors are matched by remote address, which the forge
// returns without credentials. Mirrors the spec no longer lists are left
// alone, since the forge doesn't record which ones the operator added.
func ensurePushMirror(h *g.Client, owner repoOwner, name string, mirror *hyperv1.MirrorSpec) error {
	if mirror == nil || mirror.RemoteURL == "" {
		return nil
	}
	existing, _, err := h.ListPushMirrors(owner.name, name, g.ListOptions{})
	if err != nil {
		return fmt.Errorf("listing push mirrors: %w", err)
	}
	for _, m := range existing {
		if sameRemote(m.RemoteAddress, mirror.RemoteURL) {
			return nil
		}
	}
	if _, _, err := h.PushMirrors(owner.name, name, g.CreatePushMirrorOption{
		Interval:       mirror.Interval,
		RemoteAddress:  mirror.RemoteURL,
		SyncONCommit:   mirror.SyncOnCommit,
		RemoteUsername: mirror.UserName,
		RemotePassword: mirror.Password,
	}); err != nil {
		return fmt.Errorf("creating push mirror: %w", err)
	}
	return nil
}

// repoEdits returns an edit that sets only the fields where the repository
// differs from the spec, and whether there is anything to send.
func repoEdits(existing *g.Repository, repo *hyperv1.Repo) (g.EditRepoOption, bool) {
	var opt g.EditRepoOption
	changed := false
	if existing.Description != repo.Spec.Description {
		opt.Description = &repo.Spec.Description
		changed = true
	}
	if existing.Private != repo.Spec.Private {
		opt.Private = &repo.Spec.Private
		changed = true
	}
	if existing.Archived != repo.Spec.Archived {
		opt.Archived = &repo.Spec.Archived
		changed = true
	}
	return opt, changed
}

// SetupWithManager sets up the controller with the Manager.
func (r *RepoReconciler) SetupWithManager(mgr ctrl.Manager) error {
	b, err := watchSecretRefs(mgr, ctrl.NewControllerManagedBy(mgr), &hyperv1.Repo{}, &hyperv1.RepoList{}, repoSecretRefs)
	if err != nil {
		return err
	}
	return b.
		For(&hyperv1.Repo{}).
		Watches(&hyperv1.User{}, reposForOwner(mgr.GetClient(), listRepos), readinessChanged).
		Watches(&hyperv1.Org{}, reposForOwner(mgr.GetClient(), listRepos), readinessChanged).
		Watches(&hyperv1.Forge{}, reposOnGitea(mgr.GetClient(), listRepos), readinessChanged).
		Complete(r)
}
