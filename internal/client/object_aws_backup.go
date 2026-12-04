package client

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	iamtypes "github.com/aws/aws-sdk-go-v2/service/iam/types"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

// roleBackupPolicyName is the inline policy on Gitea's role that grants the
// backup bucket.
const roleBackupPolicyName = "backup-access"

var _ BackupAccess = (*AWSObjectClient)(nil)

// backupPolicyName is the managed policy granting an IAM user the backup
// bucket, kept apart from the user's bucket policy so that turning backups
// off removes exactly what turning them on added.
func backupPolicyName(user string) string { return user + "-backup" }

// backupAccess lets Gitea list, read and write bucket, and use its key, but
// not delete or overwrite-delete anything in it.
func backupAccess(bucket, keyARN string) (string, error) {
	doc := policyDocument{
		Version: policyVersion,
		Statement: []policyStatement{
			{
				Sid:      "ListBackups",
				Effect:   allow,
				Action:   []string{"s3:ListBucket", "s3:ListBucketMultipartUploads", "s3:GetBucketLocation"},
				Resource: []string{"arn:aws:s3:::" + bucket},
			},
			{
				Sid:    "ReadWriteBackups",
				Effect: allow,
				Action: []string{
					"s3:GetObject", "s3:PutObject",
					"s3:AbortMultipartUpload", "s3:ListMultipartUploadParts",
				},
				Resource: []string{"arn:aws:s3:::" + bucket + "/*"},
			},
		},
	}
	if keyARN != "" {
		doc.Statement = append(doc.Statement, policyStatement{
			Sid:      "UseBackupKey",
			Effect:   allow,
			Action:   []string{"kms:Decrypt", "kms:GenerateDataKey"},
			Resource: []string{keyARN},
		})
	}
	b, err := json.Marshal(doc)
	return string(b), err
}

func (a *AWSObjectClient) GrantBackup(who Principal, bucket string) error {
	keyARN, err := a.bucketKey(bucket, false)
	if err != nil {
		return fmt.Errorf("backup bucket key: %w", err)
	}
	doc, err := backupAccess(bucket, keyARN)
	if err != nil {
		return err
	}
	return a.putPolicy(who, roleBackupPolicyName, backupPolicyName(who.User), doc)
}

func (a *AWSObjectClient) RevokeBackup(who Principal, _ string) error {
	return a.deletePolicy(who, roleBackupPolicyName, backupPolicyName(who.User))
}

// putPolicy gives who the policy doc: inline on a role as rolePolicy, or as
// the managed policy userPolicy attached to a user.
func (a *AWSObjectClient) putPolicy(who Principal, rolePolicy, userPolicy, doc string) error {
	if who.Role != "" {
		_, err := a.iam.PutRolePolicy(a.ctx, &iam.PutRolePolicyInput{
			RoleName: &who.Role, PolicyName: aws.String(rolePolicy), PolicyDocument: &doc,
		})
		return err
	}
	if err := a.boundUser(who.User); err != nil {
		return err
	}
	existing, err := a.localPolicy(userPolicy)
	if err != nil {
		return err
	}
	var arn string
	if existing == nil {
		p, err := a.iam.CreatePolicy(a.ctx, &iam.CreatePolicyInput{PolicyName: &userPolicy, PolicyDocument: &doc})
		if err != nil {
			return err
		}
		arn = aws.ToString(p.Policy.Arn)
	} else {
		arn = aws.ToString(existing.Arn)
		if err := a.updatePolicy(existing, doc); err != nil {
			return err
		}
	}
	_, err = a.iam.AttachUserPolicy(a.ctx, &iam.AttachUserPolicyInput{PolicyArn: &arn, UserName: &who.User})
	return err
}

// deletePolicy removes what putPolicy gave.
func (a *AWSObjectClient) deletePolicy(who Principal, rolePolicy, userPolicy string) error {
	if who.Role != "" {
		_, err := a.iam.DeleteRolePolicy(a.ctx, &iam.DeleteRolePolicyInput{
			RoleName: &who.Role, PolicyName: aws.String(rolePolicy),
		})
		if _, ok := errors.AsType[*iamtypes.NoSuchEntityException](err); ok {
			return nil
		}
		return err
	}
	return a.deleteUserPolicy(who.User, userPolicy)
}

// deleteUserPolicy detaches and deletes the managed policy name from user.
func (a *AWSObjectClient) deleteUserPolicy(user, name string) error {
	policy, err := a.localPolicy(name)
	if err != nil || policy == nil {
		return err
	}
	var missing *iamtypes.NoSuchEntityException
	if _, err := a.iam.DetachUserPolicy(a.ctx, &iam.DetachUserPolicyInput{
		PolicyArn: policy.Arn, UserName: &user,
	}); err != nil && !errors.As(err, &missing) {
		return err
	}
	if err := a.deletePolicyVersions(*policy.Arn); err != nil && !errors.As(err, &missing) {
		return err
	}
	if _, err := a.iam.DeletePolicy(a.ctx, &iam.DeletePolicyInput{PolicyArn: policy.Arn}); err != nil && !errors.As(err, &missing) {
		return err
	}
	return nil
}

func (a *AWSObjectClient) DeletePrefix(bucket, prefix string) error {
	pages := s3.NewListObjectsV2Paginator(a.svc, &s3.ListObjectsV2Input{Bucket: &bucket, Prefix: &prefix})
	for pages.HasMorePages() {
		page, err := pages.NextPage(a.ctx)
		if isNoSuchBucket(err) {
			return nil
		}
		if err != nil {
			return err
		}
		ids := make([]types.ObjectIdentifier, 0, len(page.Contents))
		for _, o := range page.Contents {
			ids = append(ids, types.ObjectIdentifier{Key: o.Key})
		}
		if err := a.deleteObjects(bucket, ids); err != nil {
			return err
		}
	}
	return nil
}

// roleRestorePolicyName is the inline policy on Gitea's role that grants the
// backup bucket it's restored from.
const roleRestorePolicyName = "restore-access"

func restorePolicyName(user string) string { return user + "-restore" }

// restoreAccess lets Gitea list and read bucket, and decrypt with its key.
func restoreAccess(bucket, keyARN string) (string, error) {
	doc := policyDocument{
		Version: policyVersion,
		Statement: []policyStatement{
			{
				Sid:      "ListBackup",
				Effect:   allow,
				Action:   []string{"s3:ListBucket", "s3:GetBucketLocation"},
				Resource: []string{"arn:aws:s3:::" + bucket},
			},
			{
				Sid:      "ReadBackup",
				Effect:   allow,
				Action:   []string{"s3:GetObject"},
				Resource: []string{"arn:aws:s3:::" + bucket + "/*"},
			},
		},
	}
	if keyARN != "" {
		doc.Statement = append(doc.Statement, policyStatement{
			Sid:      "DecryptBackup",
			Effect:   allow,
			Action:   []string{"kms:Decrypt"},
			Resource: []string{keyARN},
		})
	}
	b, err := json.Marshal(doc)
	return string(b), err
}

// GrantRestore uses the key the operator created for bucket, or ObjectOpts'
// KMSKey: a backup bucket encrypted with a key of your own restores into an
// instance configured with the same key.
func (a *AWSObjectClient) GrantRestore(who Principal, bucket string) error {
	keyARN, err := a.bucketKey(bucket, false)
	if err != nil {
		return fmt.Errorf("backup bucket key: %w", err)
	}
	doc, err := restoreAccess(bucket, keyARN)
	if err != nil {
		return err
	}
	return a.putPolicy(who, roleRestorePolicyName, restorePolicyName(who.User), doc)
}

func (a *AWSObjectClient) RevokeRestore(who Principal, _ string) error {
	return a.deletePolicy(who, roleRestorePolicyName, restorePolicyName(who.User))
}
