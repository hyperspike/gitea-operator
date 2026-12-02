package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
}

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
		region: opts.Region, kmsKey: opts.KMSKey,
	}
}

func (a *AWSObjectClient) Auth(opts *ObjectOpts) error {
	cfg, err := config.LoadDefaultConfig(a.ctx, config.WithRegion(opts.Region))
	if err != nil {
		return err
	}
	a.region = opts.Region
	a.kmsKey = opts.KMSKey
	a.svc = s3.NewFromConfig(cfg)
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
// is how the key is found again, by Credentials and on deletion.
func awsKeyAlias(bucket string) string {
	return "alias/gitea-operator/" + aliasUnsafe.ReplaceAllString(bucket, "-")
}

func awsCode(err error, code string) bool {
	var ae smithy.APIError
	return errors.As(err, &ae) && ae.ErrorCode() == code
}

// bucketKey returns the ARN of the key that encrypts bucket: the configured
// key, or the one created for the bucket. With create it creates that key
// when missing; without, a missing key returns "".
func (a *AWSObjectClient) bucketKey(bucket string, create bool) (string, error) {
	id := a.kmsKey
	if id == "" {
		id = awsKeyAlias(bucket)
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
		Description: aws.String("gitea-operator: encrypts S3 bucket " + bucket),
		KeyUsage:    kmstypes.KeyUsageTypeEncryptDecrypt,
		KeySpec:     kmstypes.KeySpecSymmetricDefault,
		Tags:        []kmstypes.Tag{{TagKey: aws.String("gitea-operator/bucket"), TagValue: aws.String(bucket)}},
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
		Version: "2012-10-17",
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
			{Key: aws.String(configVersionTag), Value: aws.String(BucketConfigVersion)},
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
		Version: "2012-10-17",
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

func (a *AWSObjectClient) Credentials(userName, bucketName string) (string, string, error) {
	users, err := a.iam.ListUsers(a.ctx, &iam.ListUsersInput{})
	if err != nil {
		return "", "", err
	}
	found := false
	for _, user := range users.Users {
		if *user.UserName == userName {
			found = true
			break
		}
	}
	if !found {
		_, err := a.iam.CreateUser(a.ctx, &iam.CreateUserInput{
			UserName: &userName,
		})
		if err != nil {
			return "", "", err
		}
	}
	keyARN, err := a.bucketKey(bucketName, false)
	if err != nil {
		return "", "", fmt.Errorf("bucket key: %w", err)
	}
	policy, err := bucketAccess(bucketName, keyARN)
	if err != nil {
		return "", "", err
	}
	policies, err := a.iam.ListPolicies(a.ctx, &iam.ListPoliciesInput{})
	if err != nil {
		return "", "", err
	}
	found = false
	for _, p := range policies.Policies {
		if *p.PolicyName == userName {
			found = true
			break
		}
	}
	if !found {
		p, err := a.iam.CreatePolicy(a.ctx, &iam.CreatePolicyInput{
			PolicyName:     &userName,
			PolicyDocument: &policy,
		})
		if err != nil {
			return "", "", err
		}
		// Attach the role to the user
		_, err = a.iam.AttachUserPolicy(a.ctx, &iam.AttachUserPolicyInput{
			PolicyArn: p.Policy.Arn,
			UserName:  &userName,
		})
		if err != nil {
			return "", "", err
		}
	}
	return a.NewKey(userName)
}

func (a *AWSObjectClient) NewKey(userName string) (string, string, error) {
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
	var gone *iamtypes.NoSuchEntityException
	if errors.As(err, &gone) {
		return nil
	}
	return err
}

func (a *AWSObjectClient) DeleteUser(userName string) error {
	ret, err := a.iam.ListPolicies(a.ctx, &iam.ListPoliciesInput{
		Scope: iamtypes.PolicyScopeTypeLocal,
	})
	if err != nil {
		return err
	}
	policyArn := ""
	for _, p := range ret.Policies {
		if *p.PolicyName == userName {
			policyArn = *p.Arn
			break
		}
	}
	var awsErr *iamtypes.NoSuchEntityException
	if policyArn != "" {
		_, err = a.iam.DetachUserPolicy(a.ctx, &iam.DetachUserPolicyInput{
			PolicyArn: &policyArn,
			UserName:  &userName,
		})
		if err != nil && !errors.As(err, &awsErr) {
			return err
		}
		// Delete the policy
		_, err = a.iam.DeletePolicy(a.ctx, &iam.DeletePolicyInput{
			PolicyArn: &policyArn,
		})
		if err != nil && !errors.As(err, &awsErr) {
			return err
		}
	}
	// List all access keys
	keys, err := a.iam.ListAccessKeys(a.ctx, &iam.ListAccessKeysInput{
		UserName: &userName,
	})
	if err != nil && !errors.As(err, &awsErr) {
		return err
	}
	// Delete the access key
	if keys != nil && keys.AccessKeyMetadata != nil {
		for _, key := range keys.AccessKeyMetadata {
			_, err = a.iam.DeleteAccessKey(a.ctx, &iam.DeleteAccessKeyInput{
				AccessKeyId: key.AccessKeyId,
				UserName:    &userName,
			})
			if err != nil {
				return err
			}
		}
	}
	// Delete a user in AWS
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
// bucket.
func (a *AWSObjectClient) emptyAndDelete(bucket string) error {
	pages := s3.NewListObjectVersionsPaginator(a.svc, &s3.ListObjectVersionsInput{Bucket: &bucket})
	for pages.HasMorePages() {
		page, err := pages.NextPage(a.ctx)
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
		if len(ids) == 0 {
			continue
		}
		out, err := a.svc.DeleteObjects(a.ctx, &s3.DeleteObjectsInput{
			Bucket: &bucket,
			Delete: &types.Delete{Objects: ids, Quiet: aws.Bool(true)},
		})
		if err != nil {
			return err
		}
		if len(out.Errors) > 0 {
			e := out.Errors[0]
			return fmt.Errorf("delete %s: %s", aws.ToString(e.Key), aws.ToString(e.Message))
		}
	}
	_, err := a.svc.DeleteBucket(a.ctx, &s3.DeleteBucketInput{Bucket: &bucket})
	return err
}

func (a *AWSObjectClient) DeleteBucket(bucketName string) error {
	if err := a.emptyAndDelete(bucketName); err != nil && !awsCode(err, "NoSuchBucket") {
		return err
	}
	if a.kmsKey != "" {
		// A configured key is the user's, and outlives the bucket.
		return nil
	}
	alias := awsKeyAlias(bucketName)
	out, err := a.kms.DescribeKey(a.ctx, &kms.DescribeKeyInput{KeyId: &alias})
	var nf *kmstypes.NotFoundException
	if errors.As(err, &nf) {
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
