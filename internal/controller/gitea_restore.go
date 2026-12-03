/*
Copyright 2026.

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
	"slices"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	hyperv1 "hyperspike.io/gitea-operator/api/v1"
	hclient "hyperspike.io/gitea-operator/internal/client"
)

const (
	// conditionRestored is True once the Gitea has been restored from
	// spec.restore.
	conditionRestored = "Restored"

	// restoreContainer is the init container that restores the backup,
	// placed before configure-gitea, which migrates the database.
	restoreContainer = "restore"

	// restoreBucketAnnotation, on Gitea's ServiceAccount, is the backup
	// bucket Gitea was given read access to for its restore.
	restoreBucketAnnotation = "hyperspike.io/restore-bucket"
)

// restoreError is a restore that can't proceed until something else changes,
// reported in the Restored condition with its reason.
type restoreError struct {
	reason, message string
}

func (e *restoreError) Error() string { return e.message }

// restoring reports whether the Gitea still has a restore to do.
func restoring(gitea *hyperv1.Gitea) bool {
	return gitea.Spec.Restore != nil &&
		!apimeta.IsStatusConditionTrue(gitea.Status.Conditions, conditionRestored)
}

// restoreSource returns where the files of the backup spec.restore names
// are, checking that a named Backup completed and is of the same forge.
func (r *GiteaReconciler) restoreSource(ctx context.Context, gitea *hyperv1.Gitea) (*hyperv1.BackupDestination, error) {
	spec := gitea.Spec.Restore
	if spec.Source != nil {
		return spec.Source, nil
	}
	backup := &hyperv1.Backup{}
	err := r.Get(ctx, types.NamespacedName{Name: spec.Backup, Namespace: gitea.Namespace}, backup)
	if apierrors.IsNotFound(err) {
		return nil, &restoreError{"BackupNotFound", fmt.Sprintf("Backup %s not found", spec.Backup)}
	}
	if err != nil {
		return nil, err
	}
	if backup.Status.Phase != hyperv1.BackupCompleted || backup.Status.Destination == nil {
		return nil, &restoreError{"BackupNotCompleted",
			fmt.Sprintf("Backup %s is %s, not Completed", spec.Backup, orDefault(string(backup.Status.Phase), "new"))}
	}
	if backup.Status.Forge != "" && isForgejo(backup.Status.Forge) != isForgejo(gitea.Spec.Image) {
		return nil, &restoreError{"ForgeMismatch",
			fmt.Sprintf("Backup %s is of %s, which can't be restored into %s", spec.Backup, backup.Status.Forge, gitea.Spec.Image)}
	}
	return backup.Status.Destination, nil
}

func orDefault(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// upsertRestoreAccess lets Gitea read the backup it's restored from while the
// restore is pending, and revokes that once it's done.
func (r *GiteaReconciler) upsertRestoreAccess(ctx context.Context, gitea *hyperv1.Gitea, c hclient.ObjectClient) error {
	ba, ok := c.(hclient.BackupAccess)
	if !ok {
		if gitea.Spec.Restore != nil {
			return fmt.Errorf("restores need object storage type s3 or gcs")
		}
		return nil
	}
	sa, err := r.giteaSa(ctx, gitea)
	if apierrors.IsNotFound(err) && !restoring(gitea) {
		return nil
	}
	if err != nil {
		return err
	}
	granted := sa.Annotations[restoreBucketAnnotation]
	who, managed := backupPrincipal(gitea)

	if !restoring(gitea) {
		if granted == "" {
			return nil
		}
		if managed {
			if err := ba.RevokeRestore(who, granted); err != nil {
				return fmt.Errorf("revoke restore access: %w", err)
			}
		}
		delete(sa.Annotations, restoreBucketAnnotation)
		r.Recorder.Eventf(gitea, sa, corev1.EventTypeNormal, "Updating",
			"RestoreAccessRevoke", "Gitea can no longer read backup bucket %s", granted)
		return r.Update(ctx, sa)
	}

	src, err := r.restoreSource(ctx, gitea)
	if err != nil {
		return r.restoreBlocked(ctx, gitea, err)
	}
	if src.Type != objectStorageType(gitea) {
		return r.restoreBlocked(ctx, gitea, &restoreError{"SourceMismatch",
			fmt.Sprintf("the backup is in %s object storage, and the instance uses %s", src.Type, objectStorageType(gitea))})
	}
	if granted == src.Bucket {
		return nil
	}
	if managed {
		if err := ba.GrantRestore(who, src.Bucket); err != nil {
			return fmt.Errorf("grant restore access: %w", err)
		}
	} else {
		r.Recorder.Eventf(gitea, sa, corev1.EventTypeWarning, "RestoreAccess",
			"RestoreAccessManual", "Grant role %s s3:ListBucket and s3:GetObject on backup bucket %s, and decrypt with its key",
			gitea.Spec.ObjectStorage.RoleARN, src.Bucket)
	}
	if sa.Annotations == nil {
		sa.Annotations = map[string]string{}
	}
	sa.Annotations[restoreBucketAnnotation] = src.Bucket
	if err := r.Update(ctx, sa); err != nil {
		return err
	}
	if c := apimeta.FindStatusCondition(gitea.Status.Conditions, conditionRestored); c == nil || c.Reason != "Restoring" {
		return r.setCondition(ctx, gitea, conditionRestored, metav1.ConditionFalse, "Restoring",
			"restoring "+src.Bucket+"/"+src.Path)
	}
	return nil
}

// restoreBlocked reports a restore that can't start, and returns err so the
// reconcile retries.
func (r *GiteaReconciler) restoreBlocked(ctx context.Context, gitea *hyperv1.Gitea, err error) error {
	reason := "RestoreFailed"
	if re, ok := err.(*restoreError); ok {
		reason = re.reason
	}
	r.Recorder.Eventf(gitea, nil, corev1.EventTypeWarning, reason, "Restore", "%v", err)
	if cerr := r.setCondition(ctx, gitea, conditionRestored, metav1.ConditionFalse, reason, err.Error()); cerr != nil {
		return cerr
	}
	return err
}

// markRestored records that the restore init container succeeded: the pod
// it ran in is up. The next reconcile revokes the read access and drops the
// init container, rolling the pod once.
func (r *GiteaReconciler) markRestored(ctx context.Context, gitea *hyperv1.Gitea) error {
	if !restoring(gitea) {
		return nil
	}
	from := gitea.Spec.Restore.Backup
	if from == "" {
		from = gitea.Spec.Restore.Source.Bucket + "/" + gitea.Spec.Restore.Source.Path
	}
	r.Recorder.Eventf(gitea, nil, corev1.EventTypeNormal, "Restored", "Restore", "Restored from %s", from)
	return r.setCondition(ctx, gitea, conditionRestored, metav1.ConditionTrue, "Restored", "restored from "+from)
}

// addRestoreContainer puts the anvil init container that restores the backup
// into the pod, after init-app-ini has written app.ini (the database and
// object storage settings anvil connects with) and before configure-gitea
// migrates the database and creates the admin user.
func addRestoreContainer(gitea *hyperv1.Gitea, spec *corev1.PodSpec, src *hyperv1.BackupDestination) {
	c := corev1.Container{
		Name:  restoreContainer,
		Image: anvilImage(gitea),
		Env: env(map[string]string{
			"HOME":                   "/data/gitea/git",
			"TMPDIR":                 "/tmp/gitea",
			"ANVIL_RESTORE_BUCKET":   src.Bucket,
			"ANVIL_RESTORE_PATH":     src.Path,
			"ANVIL_RESTORE_ENDPOINT": src.Endpoint,
			"ANVIL_RESTORE_REGION":   src.Region,
		}),
		VolumeMounts: volumes(nil),
		Command:      []string{"/manager", "restore"},
		SecurityContext: &corev1.SecurityContext{
			RunAsUser:                nonRootID(),
			AllowPrivilegeEscalation: ptrBool(false),
			Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
		},
	}
	at := slices.IndexFunc(spec.InitContainers, func(c corev1.Container) bool { return c.Name == "configure-gitea" })
	if at < 0 {
		at = len(spec.InitContainers)
	}
	spec.InitContainers = slices.Insert(spec.InitContainers, at, c)
}

// revokeRestoreAccess removes a restore grant still in place when the Gitea
// is deleted, before its object storage identity is.
func (r *GiteaReconciler) revokeRestoreAccess(ctx context.Context, gitea *hyperv1.Gitea, c hclient.ObjectClient) error {
	ba, ok := c.(hclient.BackupAccess)
	if !ok {
		return nil
	}
	sa, err := r.giteaSa(ctx, gitea)
	if err != nil {
		return client.IgnoreNotFound(err)
	}
	bucket := sa.Annotations[restoreBucketAnnotation]
	who, managed := backupPrincipal(gitea)
	if bucket == "" || !managed {
		return nil
	}
	return ba.RevokeRestore(who, bucket)
}
