package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"regexp"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/eks"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	iamtypes "github.com/aws/aws-sdk-go-v2/service/iam/types"
	"github.com/aws/aws-sdk-go-v2/service/kms"
	kmstypes "github.com/aws/aws-sdk-go-v2/service/kms/types"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/aws/smithy-go"
)

type AWSObjectClient struct {
	ObjectClient
	ctx    context.Context
	svc    *s3.Client
	iam    *iam.Client
	kms    *kms.Client
	sts    *sts.Client
	eks    *eks.Client
	region string
	kmsKey string
	prefix string
	// boundary is AWS.PermissionsBoundary when the client was made.
	boundary string
}

// AWSSettings is the operator's AWS configuration that isn't per Gitea. main
// sets it from the operator's flags.
type AWSSettings struct {
	// PermissionsBoundary is the ARN of a managed policy the operator sets as
	// the permissions boundary of every IAM user and role it creates for
	// Gitea, and of existing ones before it next grants them a policy. With
	// the operator's own policy requiring it, nothing the operator grants
	// can reach past the boundary.
	PermissionsBoundary string
}

// AWS is the operator's AWS configuration.
var AWS AWSSettings

// AWSClients are the AWS service clients an AWSObjectClient uses.
type AWSClients struct {
	S3  *s3.Client
	IAM *iam.Client
	KMS *kms.Client
	STS *sts.Client
	EKS *eks.Client
}

// NewAWSObjectClient wraps already-configured AWS clients, for callers that
// point them somewhere other than AWS's default endpoints, such as the
// recording fake the cloud security scan runs against.
func NewAWSObjectClient(ctx context.Context, c AWSClients, opts *ObjectOpts) ObjectClient {
	return &AWSObjectClient{
		ctx: ctx, svc: c.S3, iam: c.IAM, kms: c.KMS, sts: c.STS, eks: c.EKS,
		region: opts.Region, kmsKey: opts.KMSKey, prefix: opts.NamePrefix,
		boundary: AWS.PermissionsBoundary,
	}
}

func (a *AWSObjectClient) Auth(opts *ObjectOpts) error {
	cfg, err := config.LoadDefaultConfig(a.ctx, config.WithRegion(opts.Region))
	if err != nil {
		return err
	}
	// The region the SDK resolved: opts.Region, or if that is empty,
	// AWS_REGION or the shared config. CreateBucket needs the one requests go
	// to, and the bucket's key lives there too.
	a.region = cfg.Region
	a.kmsKey = opts.KMSKey
	a.prefix = opts.NamePrefix
	a.boundary = AWS.PermissionsBoundary
	a.svc = s3.NewFromConfig(cfg, func(o *s3.Options) {
		// An endpoint set with AWS_ENDPOINT_URL is S3-compatible storage
		// or an emulator, not AWS. Address buckets by path there: a
		// virtual-hosted bucket is a subdomain of the endpoint's host,
		// which only AWS's DNS resolves, and the bucket names carry the
		// ingress host's dots.
		if o.BaseEndpoint != nil {
			o.UsePathStyle = true
		}
	})
	a.iam = iam.NewFromConfig(cfg)
	a.kms = kms.NewFromConfig(cfg)
	a.sts = sts.NewFromConfig(cfg)
	a.eks = eks.NewFromConfig(cfg)
	return nil
}

func (a *AWSObjectClient) Provider() string {
	return "aws"
}

var aliasUnsafe = regexp.MustCompile(`[^a-zA-Z0-9/_-]`)

// awsKeyAlias names the KMS key the operator creates for a bucket. The alias
// is how the key is found again, by Credentials and on deletion, so it
// stays under the name prefix the bucket was created with.
func awsKeyAlias(prefix, bucket string) string {
	return "alias/" + namePrefix(prefix) + "/" + aliasUnsafe.ReplaceAllString(bucket, "-")
}

// bucketKey returns the ARN of the key that encrypts bucket: the configured
// key, or the one created for the bucket. With create it creates that key
// when missing; without, a missing key returns "".
func (a *AWSObjectClient) bucketKey(bucket string, create bool) (string, error) {
	id := a.kmsKey
	if id == "" {
		id = awsKeyAlias(a.prefix, bucket)
	}
	out, err := a.kms.DescribeKey(a.ctx, &kms.DescribeKeyInput{KeyId: &id})
	if err == nil {
		return aws.ToString(out.KeyMetadata.Arn), nil
	}
	var nf *kmstypes.NotFoundException
	if a.kmsKey != "" || !errors.As(err, &nf) {
		return "", err
	}
	if !create {
		return "", nil
	}
	key, err := a.kms.CreateKey(a.ctx, &kms.CreateKeyInput{
		Description: aws.String(namePrefix(a.prefix) + ": encrypts S3 bucket " + bucket),
		KeyUsage:    kmstypes.KeyUsageTypeEncryptDecrypt,
		KeySpec:     kmstypes.KeySpecSymmetricDefault,
		Tags:        []kmstypes.Tag{{TagKey: aws.String(tagKey(a.prefix, "bucket")), TagValue: aws.String(bucket)}},
	})
	if err != nil {
		return "", err
	}
	keyID := key.KeyMetadata.KeyId
	if _, err := a.kms.EnableKeyRotation(a.ctx, &kms.EnableKeyRotationInput{KeyId: keyID}); err != nil {
		return "", errors.Join(err, a.discardKey(keyID))
	}
	if _, err := a.kms.CreateAlias(a.ctx, &kms.CreateAliasInput{AliasName: &id, TargetKeyId: keyID}); err != nil {
		// Without its alias the key would never be found again.
		return "", errors.Join(err, a.discardKey(keyID))
	}
	return aws.ToString(key.KeyMetadata.Arn), nil
}

func (a *AWSObjectClient) discardKey(keyID *string) error {
	_, err := a.kms.ScheduleKeyDeletion(a.ctx, &kms.ScheduleKeyDeletionInput{
		KeyId:               keyID,
		PendingWindowInDays: aws.Int32(keyDeletionDays),
	})
	return err
}

func (a *AWSObjectClient) CreateBucket(bucketName string) error {
	keyARN, err := a.bucketKey(bucketName, true)
	if err != nil {
		return fmt.Errorf("bucket key: %w", err)
	}
	in := &s3.CreateBucketInput{Bucket: &bucketName}
	// us-east-1 is S3's default location, and S3 rejects it as a constraint.
	if a.region != "" && a.region != "us-east-1" {
		in.CreateBucketConfiguration = &types.CreateBucketConfiguration{
			LocationConstraint: types.BucketLocationConstraint(a.region),
		}
	}
	if _, err := a.svc.CreateBucket(a.ctx, in); err != nil {
		return err
	}
	if err := a.secureBucket(bucketName, keyARN); err != nil {
		// The bucket is new and empty. Remove it, so the next reconcile
		// creates it again rather than finding a bucket never secured.
		return errors.Join(err, a.emptyAndDelete(bucketName))
	}
	return nil
}

func (a *AWSObjectClient) secureBucket(bucket, keyARN string) error {
	if _, err := a.svc.PutPublicAccessBlock(a.ctx, &s3.PutPublicAccessBlockInput{
		Bucket: &bucket,
		PublicAccessBlockConfiguration: &types.PublicAccessBlockConfiguration{
			BlockPublicAcls:       aws.Bool(true),
			IgnorePublicAcls:      aws.Bool(true),
			BlockPublicPolicy:     aws.Bool(true),
			RestrictPublicBuckets: aws.Bool(true),
		},
	}); err != nil {
		return fmt.Errorf("public access block: %w", err)
	}
	if _, err := a.svc.PutBucketVersioning(a.ctx, &s3.PutBucketVersioningInput{
		Bucket:                  &bucket,
		VersioningConfiguration: &types.VersioningConfiguration{Status: types.BucketVersioningStatusEnabled},
	}); err != nil {
		return fmt.Errorf("versioning: %w", err)
	}
	if _, err := a.svc.PutBucketEncryption(a.ctx, &s3.PutBucketEncryptionInput{
		Bucket: &bucket,
		ServerSideEncryptionConfiguration: &types.ServerSideEncryptionConfiguration{
			Rules: []types.ServerSideEncryptionRule{{
				ApplyServerSideEncryptionByDefault: &types.ServerSideEncryptionByDefault{
					SSEAlgorithm:   types.ServerSideEncryptionAwsKms,
					KMSMasterKeyID: &keyARN,
				},
				// A bucket key cuts the KMS requests, and their cost, per object.
				BucketKeyEnabled: aws.Bool(true),
			}},
		},
	}); err != nil {
		return fmt.Errorf("encryption: %w", err)
	}
	arn := "arn:aws:s3:::" + bucket
	policy, err := json.Marshal(policyDocument{
		Version: policyVersion,
		Statement: []policyStatement{{
			Sid:       "DenyInsecureTransport",
			Effect:    "Deny",
			Principal: "*",
			Action:    []string{"s3:*"},
			Resource:  []string{arn, arn + "/*"},
			Condition: map[string]any{"Bool": map[string]string{"aws:SecureTransport": "false"}},
		}},
	})
	if err != nil {
		return err
	}
	if _, err := a.svc.PutBucketPolicy(a.ctx, &s3.PutBucketPolicyInput{
		Bucket: &bucket,
		Policy: aws.String(string(policy)),
	}); err != nil {
		return fmt.Errorf("bucket policy: %w", err)
	}
	if _, err := a.svc.PutBucketLifecycleConfiguration(a.ctx, &s3.PutBucketLifecycleConfigurationInput{
		Bucket:                 &bucket,
		LifecycleConfiguration: &types.BucketLifecycleConfiguration{Rules: lifecycleRules()},
	}); err != nil {
		return fmt.Errorf("lifecycle: %w", err)
	}
	if _, err := a.svc.PutBucketTagging(a.ctx, &s3.PutBucketTaggingInput{
		Bucket: &bucket,
		Tagging: &types.Tagging{TagSet: []types.Tag{
			{Key: aws.String(tagKey(a.prefix, configVersionTag)), Value: aws.String(BucketConfigVersion)},
		}},
	}); err != nil {
		return fmt.Errorf("tagging: %w", err)
	}
	return nil
}

// lifecycleRules expire noncurrent versions, repository archives sooner, and
// clean up delete markers and abandoned multipart uploads. Where rules
// overlap S3 applies the shorter expiry.
func lifecycleRules() []types.LifecycleRule {
	return []types.LifecycleRule{
		{
			ID:     aws.String("expire-noncurrent"),
			Status: types.ExpirationStatusEnabled,
			Filter: &types.LifecycleRuleFilter{Prefix: aws.String("")},
			NoncurrentVersionExpiration: &types.NoncurrentVersionExpiration{
				NoncurrentDays: aws.Int32(noncurrentDays),
			},
			Expiration: &types.LifecycleExpiration{ExpiredObjectDeleteMarker: aws.Bool(true)},
			AbortIncompleteMultipartUpload: &types.AbortIncompleteMultipartUpload{
				DaysAfterInitiation: aws.Int32(multipartDays),
			},
		},
		{
			ID:     aws.String("expire-noncurrent-archives"),
			Status: types.ExpirationStatusEnabled,
			Filter: &types.LifecycleRuleFilter{Prefix: aws.String(archivePrefix)},
			NoncurrentVersionExpiration: &types.NoncurrentVersionExpiration{
				NoncurrentDays: aws.Int32(archiveNoncurrentDays),
			},
		},
	}
}

// bucketAccess is the policy that lets Gitea use bucket and its key.
func bucketAccess(bucket, keyARN string) (string, error) {
	doc := policyDocument{
		Version: policyVersion,
		Statement: []policyStatement{
			{
				Sid:      "ListObjectsInBucket",
				Effect:   allow,
				Action:   []string{"s3:ListBucket"},
				Resource: []string{"arn:aws:s3:::" + bucket},
			},
			{
				Sid:      "AllObjectActions",
				Effect:   allow,
				Action:   []string{"s3:*Object"},
				Resource: []string{"arn:aws:s3:::" + bucket + "/*"},
			},
		},
	}
	// Buckets created before the operator encrypted them have no key.
	if keyARN != "" {
		doc.Statement = append(doc.Statement, policyStatement{
			Sid:      "UseBucketKey",
			Effect:   allow,
			Action:   []string{"kms:Decrypt", "kms:GenerateDataKey"},
			Resource: []string{keyARN},
		})
	}
	b, err := json.Marshal(doc)
	return string(b), err
}

// Credentials makes sure userName exists with a policy granting it the
// bucket and its key, and returns a new access key for it. It is called when
// the operator has no stored key for the user, so the user's existing keys
// are unused: they are deleted first, which also keeps the user under IAM's
// limit of two keys.
func (a *AWSObjectClient) Credentials(userName, bucketName string) (string, string, error) {
	found, err := a.userExists(userName)
	if err != nil {
		return "", "", err
	}
	if !found {
		in := &iam.CreateUserInput{UserName: &userName}
		if a.boundary != "" {
			in.PermissionsBoundary = &a.boundary
		}
		if _, err := a.iam.CreateUser(a.ctx, in); err != nil {
			return "", "", err
		}
	} else if err := a.boundUser(userName); err != nil {
		return "", "", err
	}
	keyARN, err := a.bucketKey(bucketName, false)
	if err != nil {
		return "", "", fmt.Errorf("bucket key: %w", err)
	}
	policy, err := bucketAccess(bucketName, keyARN)
	if err != nil {
		return "", "", err
	}
	existing, err := a.localPolicy(userName)
	if err != nil {
		return "", "", err
	}
	var policyArn string
	if existing == nil {
		p, err := a.iam.CreatePolicy(a.ctx, &iam.CreatePolicyInput{
			PolicyName:     &userName,
			PolicyDocument: &policy,
		})
		if err != nil {
			return "", "", err
		}
		policyArn = *p.Policy.Arn
	} else {
		policyArn = *existing.Arn
		if err := a.updatePolicy(existing, policy); err != nil {
			return "", "", err
		}
	}
	// Attaching is idempotent, and an existing policy may have been left
	// detached by an interrupted DeleteUser.
	if _, err := a.iam.AttachUserPolicy(a.ctx, &iam.AttachUserPolicyInput{
		PolicyArn: &policyArn,
		UserName:  &userName,
	}); err != nil {
		return "", "", err
	}
	if err := a.deleteAccessKeys(userName); err != nil {
		return "", "", err
	}
	return a.NewKey(userName, "")
}

// boundUser sets the permissions boundary on an existing user, which may
// predate it. It runs before the user is granted a policy, because the
// operator's policy only lets it attach policies to bounded users. Setting
// the boundary the user already has changes nothing.
func (a *AWSObjectClient) boundUser(userName string) error {
	if a.boundary == "" {
		return nil
	}
	_, err := a.iam.PutUserPermissionsBoundary(a.ctx, &iam.PutUserPermissionsBoundaryInput{
		UserName: &userName, PermissionsBoundary: &a.boundary,
	})
	return err
}

// updatePolicy makes document the default version of policy, unless it
// already is. IAM keeps at most five versions of a policy, so the old
// non-default versions are deleted first.
func (a *AWSObjectClient) updatePolicy(policy *iamtypes.Policy, document string) error {
	current, err := a.iam.GetPolicyVersion(a.ctx, &iam.GetPolicyVersionInput{
		PolicyArn: policy.Arn,
		VersionId: policy.DefaultVersionId,
	})
	if err != nil {
		return err
	}
	if current.PolicyVersion != nil && current.PolicyVersion.Document != nil &&
		samePolicyDocument(*current.PolicyVersion.Document, document) {
		return nil
	}
	if err := a.deletePolicyVersions(*policy.Arn); err != nil {
		return err
	}
	_, err = a.iam.CreatePolicyVersion(a.ctx, &iam.CreatePolicyVersionInput{
		PolicyArn:      policy.Arn,
		PolicyDocument: &document,
		SetAsDefault:   true,
	})
	return err
}

// samePolicyDocument reports whether two policy documents are the same JSON.
// IAM returns documents URL-encoded.
func samePolicyDocument(stored, want string) bool {
	if decoded, err := url.QueryUnescape(stored); err == nil {
		stored = decoded
	}
	var x, y any
	if json.Unmarshal([]byte(stored), &x) != nil || json.Unmarshal([]byte(want), &y) != nil {
		return false
	}
	return reflect.DeepEqual(x, y)
}

// deletePolicyVersions deletes every version of the policy except the
// default, which IAM requires before it deletes a policy.
func (a *AWSObjectClient) deletePolicyVersions(policyArn string) error {
	pages := iam.NewListPolicyVersionsPaginator(a.iam, &iam.ListPolicyVersionsInput{PolicyArn: &policyArn})
	for pages.HasMorePages() {
		page, err := pages.NextPage(a.ctx)
		if err != nil {
			return err
		}
		for _, v := range page.Versions {
			if v.IsDefaultVersion {
				continue
			}
			if _, err := a.iam.DeletePolicyVersion(a.ctx, &iam.DeletePolicyVersionInput{
				PolicyArn: &policyArn,
				VersionId: v.VersionId,
			}); err != nil {
				return err
			}
		}
	}
	return nil
}

// deleteAccessKeys deletes all of the user's access keys.
func (a *AWSObjectClient) deleteAccessKeys(userName string) error {
	pages := iam.NewListAccessKeysPaginator(a.iam, &iam.ListAccessKeysInput{UserName: &userName})
	for pages.HasMorePages() {
		page, err := pages.NextPage(a.ctx)
		if err != nil {
			return err
		}
		for _, key := range page.AccessKeyMetadata {
			if _, err := a.iam.DeleteAccessKey(a.ctx, &iam.DeleteAccessKeyInput{
				AccessKeyId: key.AccessKeyId,
				UserName:    &userName,
			}); err != nil {
				return err
			}
		}
	}
	return nil
}

// userExists reports whether the IAM user exists. ListUsers returns at most
// 100 users a page by default, so every page is read.
func (a *AWSObjectClient) userExists(userName string) (bool, error) {
	pages := iam.NewListUsersPaginator(a.iam, &iam.ListUsersInput{})
	for pages.HasMorePages() {
		page, err := pages.NextPage(a.ctx)
		if err != nil {
			return false, err
		}
		for _, u := range page.Users {
			if u.UserName != nil && *u.UserName == userName {
				return true, nil
			}
		}
	}
	return false, nil
}

// localPolicy returns the account's own policy named name, or nil if there is
// none. It lists only the account's policies, not AWS managed ones, and reads
// every page.
func (a *AWSObjectClient) localPolicy(name string) (*iamtypes.Policy, error) {
	pages := iam.NewListPoliciesPaginator(a.iam, &iam.ListPoliciesInput{Scope: iamtypes.PolicyScopeTypeLocal})
	for pages.HasMorePages() {
		page, err := pages.NextPage(a.ctx)
		if err != nil {
			return nil, err
		}
		for _, p := range page.Policies {
			if p.PolicyName != nil && *p.PolicyName == name && p.Arn != nil {
				return &p, nil
			}
		}
	}
	return nil, nil
}

func (a *AWSObjectClient) NewKey(userName, _ string) (string, string, error) {
	key, err := a.iam.CreateAccessKey(a.ctx, &iam.CreateAccessKeyInput{
		UserName: &userName,
	})
	if err != nil {
		return "", "", err
	}
	return *key.AccessKey.AccessKeyId, *key.AccessKey.SecretAccessKey, nil
}

func (a *AWSObjectClient) DeleteKey(userName, accessID string) error {
	_, err := a.iam.DeleteAccessKey(a.ctx, &iam.DeleteAccessKeyInput{
		UserName:    &userName,
		AccessKeyId: &accessID,
	})
	if _, ok := errors.AsType[*iamtypes.NoSuchEntityException](err); ok {
		return nil
	}
	return err
}

func (a *AWSObjectClient) DeleteUser(userName string) error {
	// IAM won't delete a user with policies attached, including the backup
	// and restore buckets'.
	for _, p := range []string{backupPolicyName(userName), restorePolicyName(userName)} {
		if err := a.deleteUserPolicy(userName, p); err != nil {
			return err
		}
	}
	policy, err := a.localPolicy(userName)
	if err != nil {
		return err
	}
	var awsErr *iamtypes.NoSuchEntityException
	if policy != nil {
		_, err = a.iam.DetachUserPolicy(a.ctx, &iam.DetachUserPolicyInput{
			PolicyArn: policy.Arn,
			UserName:  &userName,
		})
		if err != nil && !errors.As(err, &awsErr) {
			return err
		}
		if err := a.deletePolicyVersions(*policy.Arn); err != nil && !errors.As(err, &awsErr) {
			return err
		}
		_, err = a.iam.DeletePolicy(a.ctx, &iam.DeletePolicyInput{
			PolicyArn: policy.Arn,
		})
		if err != nil && !errors.As(err, &awsErr) {
			return err
		}
	}
	if err := a.deleteAccessKeys(userName); err != nil && !errors.As(err, &awsErr) {
		return err
	}
	_, err = a.iam.DeleteUser(a.ctx, &iam.DeleteUserInput{
		UserName: &userName,
	})
	if err != nil && !errors.As(err, &awsErr) {
		return err
	}
	return nil
}

func (a *AWSObjectClient) ListBuckets() ([]string, error) {
	buckets, err := a.svc.ListBuckets(a.ctx, &s3.ListBucketsInput{})
	if err != nil {
		return nil, err
	}
	bucketNames := []string{}
	for _, bucket := range buckets.Buckets {
		bucketNames = append(bucketNames, *bucket.Name)
	}
	return bucketNames, nil
}

// emptyAndDelete deletes every object version and delete marker in bucket,
// which S3 requires of a versioned bucket before it deletes it, then the
// bucket. A bucket that doesn't exist is already deleted, so it isn't an
// error, as with DeleteUser.
func (a *AWSObjectClient) emptyAndDelete(bucket string) error {
	// ListObjectVersions returns at most 1000 entries a page, and
	// DeleteObjects takes at most 1000 keys.
	pages := s3.NewListObjectVersionsPaginator(a.svc, &s3.ListObjectVersionsInput{Bucket: &bucket})
	for pages.HasMorePages() {
		page, err := pages.NextPage(a.ctx)
		if isNoSuchBucket(err) {
			return nil
		}
		if err != nil {
			return err
		}
		ids := make([]types.ObjectIdentifier, 0, len(page.Versions)+len(page.DeleteMarkers))
		for _, v := range page.Versions {
			ids = append(ids, types.ObjectIdentifier{Key: v.Key, VersionId: v.VersionId})
		}
		for _, m := range page.DeleteMarkers {
			ids = append(ids, types.ObjectIdentifier{Key: m.Key, VersionId: m.VersionId})
		}
		if err := a.deleteObjects(bucket, ids); err != nil {
			return err
		}
	}
	_, err := a.svc.DeleteBucket(a.ctx, &s3.DeleteBucketInput{Bucket: &bucket})
	if isNoSuchBucket(err) {
		return nil
	}
	return err
}

// deleteObjects deletes up to 1000 object versions in one request.
// DeleteObjects reports per-key failures in its response, not as an error.
func (a *AWSObjectClient) deleteObjects(bucketName string, ids []types.ObjectIdentifier) error {
	if len(ids) == 0 {
		return nil
	}
	out, err := a.svc.DeleteObjects(a.ctx, &s3.DeleteObjectsInput{
		Bucket: &bucketName,
		Delete: &types.Delete{Objects: ids, Quiet: aws.Bool(true)},
	})
	if err != nil {
		return err
	}
	if len(out.Errors) > 0 {
		e := out.Errors[0]
		return fmt.Errorf("deleting %s from bucket %s: %s: %s (%d failed)",
			aws.ToString(e.Key), bucketName, aws.ToString(e.Code), aws.ToString(e.Message), len(out.Errors))
	}
	return nil
}

// isNoSuchBucket reports whether err is S3's NoSuchBucket. Only some
// operations model it as types.NoSuchBucket, so the error code is checked.
func isNoSuchBucket(err error) bool {
	var apiErr smithy.APIError
	return errors.As(err, &apiErr) && apiErr.ErrorCode() == "NoSuchBucket"
}

func (a *AWSObjectClient) DeleteBucket(bucketName string) error {
	if err := a.emptyAndDelete(bucketName); err != nil {
		return err
	}
	if a.kmsKey != "" {
		// A configured key is the user's, and outlives the bucket.
		return nil
	}
	alias := awsKeyAlias(a.prefix, bucketName)
	out, err := a.kms.DescribeKey(a.ctx, &kms.DescribeKeyInput{KeyId: &alias})
	if _, ok := errors.AsType[*kmstypes.NotFoundException](err); ok {
		return nil
	}
	if err != nil {
		return err
	}
	if out.KeyMetadata.KeyState != kmstypes.KeyStatePendingDeletion {
		if err := a.discardKey(out.KeyMetadata.KeyId); err != nil {
			return err
		}
	}
	_, err = a.kms.DeleteAlias(a.ctx, &kms.DeleteAliasInput{AliasName: &alias})
	return err
}
