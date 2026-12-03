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
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"hyperspike.io/gitea-operator/anvil/internal/backup"
	hyperv1 "hyperspike.io/gitea-operator/api/v1"
)

// statusTimeout bounds the status update after a backup, which uses its own
// context so the outcome is recorded even when the backup was cancelled.
const statusTimeout = 30 * time.Second

// BackupReconciler writes the instance's Backups. The operator accepts a
// Backup, choosing its destination, which moves it to Pending; this sidecar,
// running beside the forge with its data volume and its object storage
// credentials, writes it and reports Running, then Completed or Failed.
//
// One backup runs at a time: the controller has a single worker, and a
// backup runs inside its reconcile.
type BackupReconciler struct {
	client.Client
	Forge backup.Forge
	// Instance is the name of the Gitea this sidecar belongs to. Only its
	// Backups are written. Empty writes every Backup in the namespace.
	Instance string
	// Now tells the time. Nil means time.Now.
	Now func() time.Time
}

func (r *BackupReconciler) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *BackupReconciler) owns(b *hyperv1.Backup) bool {
	if r.Instance == "" {
		return true
	}
	ns := b.Spec.Instance.Namespace
	return b.Spec.Instance.Name == r.Instance && (ns == "" || ns == b.Namespace)
}

func (r *BackupReconciler) Reconcile(ctx context.Context, req reconcile.Request) (reconcile.Result, error) {
	logger := log.FromContext(ctx)
	b := &hyperv1.Backup{}
	if err := r.Get(ctx, req.NamespacedName, b); err != nil {
		return reconcile.Result{}, client.IgnoreNotFound(err)
	}
	if !r.owns(b) || !b.DeletionTimestamp.IsZero() {
		return reconcile.Result{}, nil
	}
	switch b.Status.Phase {
	case hyperv1.BackupRunning:
		// Backups run inside a reconcile, one at a time, so a Running
		// Backup seen here was being written by an earlier anvil: the pod
		// restarted under it.
		return reconcile.Result{}, r.finish(ctx, b, nil, fmt.Errorf("interrupted: the forge's pod restarted while it was being written"))
	case hyperv1.BackupPending:
	default:
		return reconcile.Result{}, nil
	}
	dest := b.Status.Destination
	if dest == nil || dest.Bucket == "" || dest.Path == "" {
		return reconcile.Result{}, nil
	}

	base := b.DeepCopy()
	b.Status.Phase = hyperv1.BackupRunning
	b.Status.Message = "writing the backup"
	b.Status.StartedAt = &metav1.Time{Time: r.now()}
	// Optimistic locking: if anything else changed the status, this anvil
	// isn't the one to run it.
	if err := r.Status().Patch(ctx, b, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})); err != nil {
		return reconcile.Result{}, client.IgnoreNotFound(err)
	}
	logger.Info("writing backup", "bucket", dest.Bucket, "path", dest.Path)

	store, err := r.Forge.BackupDestination(ctx, dest.Bucket, dest.Path)
	if err != nil {
		return reconcile.Result{}, r.finish(ctx, b, nil, fmt.Errorf("open backup bucket %s: %w", dest.Bucket, err))
	}
	m, err := backup.Write(ctx, r.Forge, store, b.Status.StartedAt.Time)
	if err != nil {
		logger.Error(err, "backup failed")
	} else {
		logger.Info("backup completed", "size", m.Size())
	}
	return reconcile.Result{}, r.finish(ctx, b, m, err)
}

// finish records the outcome of a backup.
func (r *BackupReconciler) finish(ctx context.Context, b *hyperv1.Backup, m *backup.Manifest, err error) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), statusTimeout)
	defer cancel()
	base := b.DeepCopy()
	b.Status.CompletedAt = &metav1.Time{Time: r.now()}
	if err != nil {
		b.Status.Phase = hyperv1.BackupFailed
		b.Status.Message = err.Error()
	} else {
		b.Status.Phase = hyperv1.BackupCompleted
		b.Status.Size = m.Size()
		b.Status.Message = fmt.Sprintf("%d parts, object stores: %v", len(m.Parts), m.Stores)
	}
	return client.IgnoreNotFound(r.Status().Patch(ctx, b, client.MergeFrom(base)))
}

// SetupWithManager sets up the controller with the Manager.
func (r *BackupReconciler) SetupWithManager(mgr ctrl.Manager) error {
	owned := predicate.NewPredicateFuncs(func(obj client.Object) bool {
		b, ok := obj.(*hyperv1.Backup)
		return ok && r.owns(b)
	})
	return ctrl.NewControllerManagedBy(mgr).
		For(&hyperv1.Backup{}, builder.WithPredicates(owned)).
		Named("backup").
		Complete(r)
}
