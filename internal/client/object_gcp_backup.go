package client

import (
	"errors"
	"fmt"

	gcpiam "cloud.google.com/go/iam"
	"cloud.google.com/go/storage"
	"google.golang.org/api/iterator"
)

var _ BackupAccess = (*GCPObjectClient)(nil)

// backupRoles let Gitea's service account list, read and create objects in
// the backup bucket, including multipart uploads, but not delete them.
// Cloud Storage encrypts with the bucket's key as its own service agent, so
// the service account needs no key access.
var backupRoles = []gcpiam.RoleName{"roles/storage.objectCreator", "roles/storage.objectViewer"}

func (gcp *GCPObjectClient) GrantBackup(who Principal, bucket string) error {
	return gcp.setBackupMember(who, bucket, true)
}

func (gcp *GCPObjectClient) RevokeBackup(who Principal, bucket string) error {
	return gcp.setBackupMember(who, bucket, false)
}

// restoreRoles let Gitea's service account list and read the backup bucket
// it's restored from.
var restoreRoles = []gcpiam.RoleName{"roles/storage.objectViewer"}

func (gcp *GCPObjectClient) GrantRestore(who Principal, bucket string) error {
	return gcp.setBucketMember(who, bucket, restoreRoles, true)
}

func (gcp *GCPObjectClient) RevokeRestore(who Principal, bucket string) error {
	return gcp.setBucketMember(who, bucket, restoreRoles, false)
}

func (gcp *GCPObjectClient) setBackupMember(who Principal, bucket string, grant bool) error {
	return gcp.setBucketMember(who, bucket, backupRoles, grant)
}

func (gcp *GCPObjectClient) setBucketMember(who Principal, bucket string, roles []gcpiam.RoleName, grant bool) error {
	if who.User == "" {
		return errors.New("gcs backups need a service account")
	}
	sa, err := gcp.serviceAccount(who.User)
	if err != nil {
		return err
	}
	if sa == nil {
		if grant {
			return fmt.Errorf("service account %s not found", who.User)
		}
		return nil
	}
	member := "serviceAccount:" + sa.Email
	handle := gcp.client.Bucket(bucket).IAM()
	policy, err := handle.Policy(gcp.ctx)
	if !grant && isGCSNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	changed := false
	for _, role := range roles {
		if policy.HasRole(member, role) != grant {
			if grant {
				policy.Add(member, role)
			} else {
				policy.Remove(member, role)
			}
			changed = true
		}
	}
	if !changed {
		return nil
	}
	return handle.SetPolicy(gcp.ctx, policy)
}

func (gcp *GCPObjectClient) DeletePrefix(bucket, prefix string) error {
	b := gcp.client.Bucket(bucket)
	it := b.Objects(gcp.ctx, &storage.Query{Prefix: prefix})
	for {
		attrs, err := it.Next()
		if errors.Is(err, iterator.Done) {
			return nil
		}
		if isGCSNotFound(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := b.Object(attrs.Name).Delete(gcp.ctx); err != nil && !errors.Is(err, storage.ErrObjectNotExist) {
			return err
		}
	}
}
