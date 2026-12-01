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
	"fmt"
	"net/http"
	"time"

	g "code.gitea.io/sdk/gitea"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	log "sigs.k8s.io/controller-runtime/pkg/log"

	hyperv1 "hyperspike.io/gitea-operator/api/v1"
)

// MigrateRepoReconciler reconciles a MigrateRepo object
type MigrateRepoReconciler struct {
	client.Client
	Scheme *runtime.Scheme
}

// +kubebuilder:rbac:groups=hyperspike.io,resources=migraterepoes,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=hyperspike.io,resources=migraterepoes/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=hyperspike.io,resources=migraterepoes/finalizers,verbs=update

// Reconcile migrates the repository at spec.url into Gitea under the
// referenced User or Org, and deletes it when the MigrateRepo is deleted.
func (r *MigrateRepoReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := log.FromContext(ctx)

	repo := &hyperv1.MigrateRepo{}
	if err := r.Get(ctx, req.NamespacedName, repo); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	deleting := repo.GetDeletionTimestamp() != nil

	owner, h, err := resolveRepoOwner(ctx, r.Client, repo.Spec.User, repo.Spec.Org, repo.Namespace)
	if err != nil {
		if deleting && apierrors.IsNotFound(err) {
			logger.Info("repo owner no longer exists, releasing finalizer")
			return ctrl.Result{}, r.removeFinalizer(ctx, repo)
		}
		return ctrl.Result{}, err
	}
	if h == nil {
		logger.Info("repo owner or gitea instance not ready, requeueing", owner.kind(), owner.name)
		return ctrl.Result{RequeueAfter: 10 * time.Second}, nil
	}

	if deleting {
		if controllerutil.ContainsFinalizer(repo, repoFinalizer) {
			logger.Info("Deleting migrated repo", "repo", repo.Name)
			if err := deleteGiteaRepo(h.Client, owner, repo.Name); err != nil {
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

	return ctrl.Result{}, migrateRepo(ctx, h.Client, owner, repo)
}

func (r *MigrateRepoReconciler) removeFinalizer(ctx context.Context, repo *hyperv1.MigrateRepo) error {
	if !controllerutil.RemoveFinalizer(repo, repoFinalizer) {
		return nil
	}
	return r.Update(ctx, repo)
}

// migrateRepo migrates spec.url to owner/repo unless that repo already exists.
func migrateRepo(ctx context.Context, h *g.Client, owner repoOwner, repo *hyperv1.MigrateRepo) error {
	logger := log.FromContext(ctx)

	existing, resp, err := h.GetRepo(owner.name, repo.Name)
	if err == nil {
		logger.Info("Repo already exists, skipping migration", "repo", existing.FullName)
		return nil
	}
	if resp == nil || resp.StatusCode != http.StatusNotFound {
		return err
	}
	serviceType, err := lookupGitService(repo.Spec.Service)
	if err != nil {
		return err
	}
	logger.Info("migrating repo", owner.kind(), owner.name, "repo", repo.Name, "url", repo.Spec.URL)
	_, _, err = h.MigrateRepo(g.MigrateRepoOption{
		RepoName:    repo.Name,
		RepoOwner:   owner.name,
		CloneAddr:   repo.Spec.URL,
		Description: repo.Spec.Description,
		Private:     repo.Spec.Private,
		Service:     serviceType,
		Mirror:      repo.Spec.Mirror,
	})
	return err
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
	return ctrl.NewControllerManagedBy(mgr).
		For(&hyperv1.MigrateRepo{}).
		Named("migraterepo").
		Complete(r)
}
