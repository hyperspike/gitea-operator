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
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	hyperv1 "hyperspike.io/forge-operator/api/v1"
	hclient "hyperspike.io/forge-operator/internal/client"
)

// Keys of the <name>-backup-token Secret. anvil reads backupTokenKey when it
// writes a backup; the restore init container gets restoreTokenKey. The
// bucket keys say which bucket each token is for, and tokenRenewedKey when
// the grants behind them were last extended.
const (
	backupTokenKey        = "backup"
	backupTokenBucketKey  = "backup-bucket"
	restoreTokenKey       = "restore"
	restoreTokenBucketKey = "restore-bucket"
	tokenRenewedKey       = "renewed"
)

func backupTokenSecret(gitea *hyperv1.Gitea) string { return gitea.Name + "-backup-token" }

// upsertBackupTokens keeps the tokens of a client that hands Gitea tokens
// for its backup buckets (hclient.BackupTokens, on Azure) in the
// <name>-backup-token Secret, for the backup bucket granted by
// upsertBackupStorage and the restore source granted by
// upsertRestoreAccess. The grants are made again every
// hclient.AzureTokenRenewal, which extends the tokens bound to them; Gitea's
// weekly key rotation reconciles it often enough. Revoking a grant revokes
// its token, and the Secret goes once there's nothing left in it.
func (r *GiteaReconciler) upsertBackupTokens(ctx context.Context, gitea *hyperv1.Gitea, c hclient.ObjectClient) error {
	bt, ok := c.(hclient.BackupTokens)
	if !ok {
		return nil
	}
	ba, ok := c.(hclient.BackupAccess)
	if !ok {
		return fmt.Errorf("%s client hands out backup tokens without granting them", c.Provider())
	}
	var backupBucket, restoreBucket string
	sa, err := r.giteaSa(ctx, gitea)
	if err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	if err == nil {
		if gitea.Spec.Backup != nil {
			backupBucket = sa.Annotations[backupBucketAnnotation]
		}
		if restoring(gitea) {
			restoreBucket = sa.Annotations[restoreBucketAnnotation]
		}
	}

	name := backupTokenSecret(gitea)
	scrt := &corev1.Secret{}
	err = r.Get(ctx, types.NamespacedName{Name: name, Namespace: gitea.Namespace}, scrt)
	if err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	exists := err == nil
	if backupBucket == "" && restoreBucket == "" {
		if !exists {
			return nil
		}
		return client.IgnoreNotFound(r.Delete(ctx, scrt))
	}

	now := r.now().UTC()
	renewed := parseTime(string(scrt.Data[tokenRenewedKey]), time.Time{})
	if exists && now.Sub(renewed) < hclient.AzureTokenRenewal &&
		string(scrt.Data[backupTokenBucketKey]) == backupBucket &&
		string(scrt.Data[restoreTokenBucketKey]) == restoreBucket {
		return nil
	}

	who, _ := backupPrincipal(gitea)
	data := map[string]string{tokenRenewedKey: now.Format(time.RFC3339)}
	if backupBucket != "" {
		if err := ba.GrantBackup(who, backupBucket); err != nil {
			return fmt.Errorf("renew backup access: %w", err)
		}
		token, err := bt.BackupToken(who, backupBucket, false)
		if err != nil {
			return fmt.Errorf("backup token: %w", err)
		}
		data[backupTokenKey], data[backupTokenBucketKey] = token, backupBucket
	}
	if restoreBucket != "" {
		if err := ba.GrantRestore(who, restoreBucket); err != nil {
			return fmt.Errorf("renew restore access: %w", err)
		}
		token, err := bt.BackupToken(who, restoreBucket, true)
		if err != nil {
			return fmt.Errorf("restore token: %w", err)
		}
		data[restoreTokenKey], data[restoreTokenBucketKey] = token, restoreBucket
	}
	return r.upsertSecret(ctx, gitea, name, data, false)
}

// backupEndpoint is where a backup in bucket is written and read: on Azure
// the URL of the bucket's container, which anvil's token is used at, on the
// domain of the Gitea's own blob endpoint, and otherwise the Gitea's object
// storage endpoint.
func backupEndpoint(gitea *hyperv1.Gitea, bucket string) string {
	if objectStorageType(gitea) == Azure {
		return hclient.Azure.ContainerURL(bucket, gitea.Spec.ObjectStorage.Endpoint)
	}
	return objectStorageOpts(gitea).Endpoint
}
