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
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/container"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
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

// tokenWait is how long a Backup waits for the operator's Azure backup
// token, which it writes in the same pass as it accepts the Backup, before
// it fails; tokenRetry is how often it looks again meanwhile.
const (
	tokenWait  = 5 * time.Minute
	tokenRetry = 10 * time.Second
)

// errTokenNotReady is a backup token not written yet, or still for another
// bucket.
var errTokenNotReady = errors.New("backup token not ready")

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
	// Azure are the blob client options for Azure destinations; tests point
	// them at an emulator.
	Azure *container.ClientOptions
	// Secrets reads the backup token Secret from the API server, so a
	// token the operator just wrote is seen at once. Nil uses Client.
	Secrets client.Reader

	// waiting is when each Backup started waiting for its token. The
	// controller has a single worker, so it needs no lock.
	waiting map[types.UID]time.Time
}

// The <instance>-backup-token Secret the operator keeps for Azure backups,
// and its keys anvil reads.
const (
	backupTokenSuffix    = "-backup-token"
	backupTokenKey       = "backup"
	backupTokenBucketKey = "backup-bucket"
)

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

	// The destination is opened before the Backup is marked Running, so a
	// token that isn't there yet leaves it Pending to try again.
	store, err := r.destination(ctx, b)
	if errors.Is(err, errTokenNotReady) {
		if r.waiting == nil {
			r.waiting = map[types.UID]time.Time{}
		}
		since, ok := r.waiting[b.UID]
		if !ok {
			since = r.now()
			r.waiting[b.UID] = since
		}
		if r.now().Sub(since) < tokenWait {
			logger.Info("waiting for the backup token", "reason", err.Error())
			return reconcile.Result{RequeueAfter: tokenRetry}, nil
		}
	}
	delete(r.waiting, b.UID)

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

// destination opens where b is written: with the forge's own object storage
// and credentials, or on Azure with the token the operator keeps in the
// instance's <name>-backup-token Secret, since the forge's account key opens
// only its own storage account.
func (r *BackupReconciler) destination(ctx context.Context, b *hyperv1.Backup) (backup.Store, error) {
	dest := b.Status.Destination
	if dest.Type != backup.Azure {
		return r.Forge.BackupDestination(ctx, dest.Bucket, dest.Path)
	}
	secrets := r.Secrets
	if secrets == nil {
		secrets = r.Client
	}
	scrt := &corev1.Secret{}
	name := b.Spec.Instance.Name + backupTokenSuffix
	if err := secrets.Get(ctx, types.NamespacedName{Name: name, Namespace: b.Namespace}, scrt); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("%w: secret %s not found", errTokenNotReady, name)
		}
		return nil, fmt.Errorf("backup token: %w", err)
	}
	if bucket := string(scrt.Data[backupTokenBucketKey]); bucket != dest.Bucket {
		return nil, fmt.Errorf("%w: it is for bucket %q, not %s", errTokenNotReady, bucket, dest.Bucket)
	}
	return backup.OpenAzure(ctx, backup.Source{
		Type: dest.Type, Endpoint: dest.Endpoint, Bucket: dest.Bucket, Path: dest.Path,
		Token: string(scrt.Data[backupTokenKey]),
	}, r.Azure)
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
