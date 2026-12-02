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
	"net/http"
	"time"

	g "code.gitea.io/sdk/gitea"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"

	hyperv1 "hyperspike.io/gitea-operator/api/v1"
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
// deletes it when the Repo is deleted.
func (r *RepoReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := log.FromContext(ctx)

	repo := &hyperv1.Repo{}
	if err := r.Get(ctx, req.NamespacedName, repo); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	deleting := repo.GetDeletionTimestamp() != nil

	owner, h, err := resolveRepoOwner(ctx, r.Client, repo.Spec.User, repo.Spec.Org, repo.Namespace)
	if err != nil {
		if deleting && apierrors.IsNotFound(err) {
			// The owner is gone, so there is no Gitea account left to delete
			// the repo from.
			logger.Info("repo owner no longer exists, releasing finalizer")
			return ctrl.Result{}, r.removeFinalizer(ctx, repo)
		}
		return ctrl.Result{}, err
	}
	if h == nil {
		logger.Info("repo owner or gitea instance not ready, requeueing", owner.kind(), owner.name)
		return ctrl.Result{RequeueAfter: time.Second * 5}, nil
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

	if err := ensureRepo(ctx, h.Client, owner, repo); err != nil {
		return ctrl.Result{}, err
	}

	if !repo.Status.Provisioned {
		repo.Status.Provisioned = true
		if err := r.Status().Update(ctx, repo); err != nil {
			logger.Error(err, "Failed to update Repo status")
			return ctrl.Result{}, err
		}
	}
	return ctrl.Result{}, nil
}

func (r *RepoReconciler) removeFinalizer(ctx context.Context, repo *hyperv1.Repo) error {
	if !controllerutil.RemoveFinalizer(repo, repoFinalizer) {
		return nil
	}
	return r.Update(ctx, repo)
}

// ensureRepo creates owner/repo in Gitea if it does not exist, and otherwise
// brings its description, visibility and archived state in line with the
// spec, sending only the fields that differ.
func ensureRepo(ctx context.Context, h *g.Client, owner repoOwner, repo *hyperv1.Repo) error {
	logger := log.FromContext(ctx)
	name := repo.GiteaName()

	existing, resp, err := h.GetRepo(owner.name, name)
	if err == nil {
		opt, changed := repoEdits(existing, repo)
		if !changed {
			return nil
		}
		logger.Info("updating repo", owner.kind(), owner.name, "repo", name)
		_, _, err = h.EditRepo(owner.name, name, opt)
		return err
	}
	if resp == nil || resp.StatusCode != http.StatusNotFound {
		return err
	}

	logger.Info("creating repo", owner.kind(), owner.name, "repo", name)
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
		return err
	}
	if repo.Spec.Mirror != nil && repo.Spec.Mirror.RemoteURL != "" {
		if _, _, err := h.PushMirrors(owner.name, name, g.CreatePushMirrorOption{
			Interval:       repo.Spec.Mirror.Interval,
			RemoteAddress:  repo.Spec.Mirror.RemoteURL,
			SyncONCommit:   repo.Spec.Mirror.SyncOnCommit,
			RemoteUsername: repo.Spec.Mirror.UserName,
			RemotePassword: repo.Spec.Mirror.Password,
		}); err != nil {
			logger.Error(err, "failed to create push mirror")
		}
	}
	// A repository can't be created archived; archive it once it exists, after
	// the push mirror is set up.
	if repo.Spec.Archived {
		if _, _, err := h.EditRepo(owner.name, name, g.EditRepoOption{Archived: ptrBool(true)}); err != nil {
			return err
		}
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
	return ctrl.NewControllerManagedBy(mgr).
		For(&hyperv1.Repo{}).
		Complete(r)
}
