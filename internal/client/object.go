package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"reflect"

	"cloud.google.com/go/compute/metadata"
	gcpiam "cloud.google.com/go/iam"
	"cloud.google.com/go/storage"
	"google.golang.org/api/googleapi"
	giam "google.golang.org/api/iam/v1"
	"google.golang.org/api/iterator"
	"google.golang.org/api/option"

	awssdk "github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	iamtypes "github.com/aws/aws-sdk-go-v2/service/iam/types"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

type ObjectClient interface {
	// Authenticate with the Cloud Provider.
	Auth(opts *ObjectOpts) error
	// ListBuckets lists all buckets.
	ListBuckets() ([]string, error)
	// CreateBucket creates a new bucket.
	CreateBucket(bucketName string) error
	// DeleteBucket deletes a bucket.
	DeleteBucket(bucketName string) error
	// Create Cloud Provider specific credentials.
	Credentials(userName, bucketName string) (string, string, error)
	// Delete a user
	DeleteUser(userName string) error
	// Get the Cloud Provider
	Provider() string
}

type ObjectOpts struct {
	CloudProvider string
	Endpoint      string
	Region        string
	AccessKey     string
	SecretKey     string
	TLS           bool
}

func NewObjectClient(ctx context.Context, opts *ObjectOpts) (ObjectClient, error) {
	switch opts.CloudProvider {
	case "gcs":
		g := &GCPObjectClient{ctx: ctx}
		if err := g.Auth(opts); err != nil {
			return nil, err
		}
		return g, nil
	case "s3":
		a := &AWSObjectClient{ctx: ctx}
		if err := a.Auth(opts); err != nil {
			return nil, err
		}
		return a, nil
	case "minio":
		m := &MinioObjectClient{ctx: ctx}
		if err := m.Auth(opts); err != nil {
			return nil, err
		}
		return m, nil
	default:
		return nil, fmt.Errorf("cloud provider %s, not supported", opts.CloudProvider)
	}
}

// GCPIAMOptions are extra options for the GCS client's IAM API client. Cloud
// Storage and the metadata server can be redirected with STORAGE_EMULATOR_HOST
// and GCE_METADATA_HOST, but IAM has no such variable, so integration tests
// set an endpoint here to reach a fake.
var GCPIAMOptions []option.ClientOption

type GCPObjectClient struct {
	ObjectClient
	// Add any GCP specific fields here
	ctx        context.Context
	client     *storage.Client
	iam        *giam.Service
	projectID  string
	projectNum string
}

func (gcp *GCPObjectClient) Auth(opts *ObjectOpts) error {
	// Authenticate with GCP
	client, err := storage.NewClient(gcp.ctx)
	if err != nil {
		return err
	}
	gcp.client = client
	gcp.projectID, err = metadata.ProjectIDWithContext(gcp.ctx)
	if err != nil {
		return err
	}
	gcp.projectNum, err = metadata.NumericProjectIDWithContext(gcp.ctx)
	if err != nil {
		return err
	}
	gcp.iam, err = giam.NewService(gcp.ctx, GCPIAMOptions...)
	if err != nil {
		return err
	}
	return nil
}

func (gcp *GCPObjectClient) Provider() string {
	return "gcp"
}

// errFound stops a paged listing once the item sought is found.
var errFound = errors.New("found")

// serviceAccount returns the project's service account whose display name is
// userName, or nil if there is none. ServiceAccounts.List returns 20 accounts
// a page by default, so every page is read.
func (gcp *GCPObjectClient) serviceAccount(userName string) (*giam.ServiceAccount, error) {
	var found *giam.ServiceAccount
	err := gcp.iam.Projects.ServiceAccounts.List("projects/"+gcp.projectNum).Pages(gcp.ctx,
		func(resp *giam.ListServiceAccountsResponse) error {
			for _, sa := range resp.Accounts {
				if sa.DisplayName == userName {
					found = sa
					return errFound
				}
			}
			return nil
		})
	if err != nil && !errors.Is(err, errFound) {
		return nil, err
	}
	return found, nil
}

func (gcp *GCPObjectClient) Credentials(userName, bucketName string) (string, string, error) {
	serviceAccount, err := gcp.serviceAccount(userName)
	if err != nil {
		return "", "", err
	}
	if serviceAccount == nil {
		// Create a service account
		serviceAccount, err = gcp.iam.Projects.ServiceAccounts.Create("projects/"+gcp.projectID, &giam.CreateServiceAccountRequest{
			AccountId: userName,
			ServiceAccount: &giam.ServiceAccount{
				DisplayName: userName,
			},
		}).Do()
		if err != nil {
			return "", "", err
		}
	}

	// Attach the service account to the bucket
	bucket := gcp.client.Bucket(bucketName)
	policy, err := bucket.IAM().Policy(gcp.ctx)
	if err != nil {
		return "", "", err
	}
	id := "serviceAccount:" + userName + "@" + gcp.projectID + ".iam.gserviceaccount.com"
	var role gcpiam.RoleName = "roles/storage.objectAdmin"
	policy.Add(id, role)
	if err := bucket.IAM().SetPolicy(gcp.ctx, policy); err != nil {
		return "", "", err
	}
	if err := gcp.deleteHMACKeys(serviceAccount.Email); err != nil {
		return "", "", err
	}
	key, err := gcp.client.CreateHMACKey(gcp.ctx, gcp.projectID, serviceAccount.Email)
	if err != nil {
		return "", "", err
	}

	return key.AccessID, key.Secret, nil
}

// deleteHMACKeys deletes the service account's HMAC keys. Credentials is
// called when the operator has no stored key, so existing keys are unused,
// and GCS allows only ten a service account. A key must be deactivated
// before it can be deleted.
func (gcp *GCPObjectClient) deleteHMACKeys(email string) error {
	it := gcp.client.ListHMACKeys(gcp.ctx, gcp.projectID, storage.ForHMACKeyServiceAccountEmail(email))
	for {
		key, err := it.Next()
		if errors.Is(err, iterator.Done) {
			return nil
		}
		if err != nil {
			return err
		}
		handle := gcp.client.HMACKeyHandle(gcp.projectID, key.AccessID)
		if key.State == storage.Active {
			if _, err := handle.Update(gcp.ctx, storage.HMACKeyAttrsToUpdate{State: storage.Inactive}); err != nil {
				return err
			}
		}
		if err := handle.Delete(gcp.ctx); err != nil && !isGCSNotFound(err) {
			return err
		}
	}
}

func (gcp *GCPObjectClient) DeleteUser(userName string) error {
	sa, err := gcp.serviceAccount(userName)
	if err != nil || sa == nil {
		return err
	}
	if err := gcp.deleteHMACKeys(sa.Email); err != nil {
		return err
	}
	_, err = gcp.iam.Projects.ServiceAccounts.Delete("projects/" + gcp.projectID + "/serviceAccounts/" + sa.Email).Do()
	return err
}

func (gcp *GCPObjectClient) ListBuckets() ([]string, error) {
	// List all buckets in GCP
	it := gcp.client.Buckets(gcp.ctx, gcp.projectID)
	var buckets []string
	for {
		bucketAttrs, err := it.Next()
		if err == iterator.Done {
			break
		}
		if err != nil {
			return nil, err
		}
		buckets = append(buckets, bucketAttrs.Name)
	}
	return buckets, nil
}

func (gcp *GCPObjectClient) CreateBucket(bucketName string) error {
	// Create a bucket in GCP
	return gcp.client.Bucket(bucketName).Create(gcp.ctx, gcp.projectID, nil)
}

// DeleteBucket deletes every object in the bucket, including noncurrent
// versions, which GCS requires before it deletes a bucket, then the bucket. A
// bucket that doesn't exist is already deleted, so it isn't an error.
func (gcp *GCPObjectClient) DeleteBucket(bucketName string) error {
	bucket := gcp.client.Bucket(bucketName)
	it := bucket.Objects(gcp.ctx, &storage.Query{Versions: true})
	for {
		attrs, err := it.Next()
		if errors.Is(err, iterator.Done) {
			break
		}
		if isGCSNotFound(err) {
			return nil
		}
		if err != nil {
			return err
		}
		err = bucket.Object(attrs.Name).Generation(attrs.Generation).Delete(gcp.ctx)
		if err != nil && !errors.Is(err, storage.ErrObjectNotExist) {
			return err
		}
	}
	if err := bucket.Delete(gcp.ctx); err != nil && !isGCSNotFound(err) {
		return err
	}
	return nil
}

// isGCSNotFound reports whether err means the bucket doesn't exist. Object
// listings return storage.ErrBucketNotExist; a bucket delete returns the API's
// 404.
func isGCSNotFound(err error) bool {
	var apiErr *googleapi.Error
	return errors.Is(err, storage.ErrBucketNotExist) ||
		(errors.As(err, &apiErr) && apiErr.Code == http.StatusNotFound)
}

type AWSObjectClient struct {
	ObjectClient
	ctx    context.Context
	svc    *s3.Client
	iam    *iam.Client
	region string
}

func (aws *AWSObjectClient) Auth(opts *ObjectOpts) error {
	// Authenticate with AWS
	cfg, err := config.LoadDefaultConfig(aws.ctx, config.WithRegion(opts.Region))
	if err != nil {
		return err
	}
	// The region the SDK resolved: opts.Region, or if that is empty,
	// AWS_REGION or the shared config. CreateBucket needs the one requests go
	// to.
	aws.region = cfg.Region

	aws.svc = s3.NewFromConfig(cfg, func(o *s3.Options) {
		// An endpoint set with AWS_ENDPOINT_URL is S3-compatible storage
		// or an emulator, not AWS. Address buckets by path there: a
		// virtual-hosted bucket is a subdomain of the endpoint's host,
		// which only AWS's DNS resolves, and the bucket names carry the
		// ingress host's dots.
		if o.BaseEndpoint != nil {
			o.UsePathStyle = true
		}
	})
	aws.iam = iam.NewFromConfig(cfg)

	return nil
}

func (aws *AWSObjectClient) Provider() string {
	return "aws"
}

// Credentials makes sure userName exists with a policy granting it the
// bucket, and returns a new access key for it. It is called when the
// operator has no stored key for the user, so the user's existing keys are
// unused: they are deleted first, which also keeps the user under IAM's limit
// of two keys.
func (aws *AWSObjectClient) Credentials(userName, bucketName string) (string, string, error) {
	found, err := aws.userExists(userName)
	if err != nil {
		return "", "", err
	}
	if !found {
		_, err := aws.iam.CreateUser(aws.ctx, &iam.CreateUserInput{
			UserName: &userName,
		})
		if err != nil {
			return "", "", err
		}
	}
	policy := bucketPolicy(bucketName)
	existing, err := aws.localPolicy(userName)
	if err != nil {
		return "", "", err
	}
	var policyArn string
	if existing == nil {
		p, err := aws.iam.CreatePolicy(aws.ctx, &iam.CreatePolicyInput{
			PolicyName:     &userName,
			PolicyDocument: &policy,
		})
		if err != nil {
			return "", "", err
		}
		policyArn = *p.Policy.Arn
	} else {
		policyArn = *existing.Arn
		if err := aws.updatePolicy(existing, policy); err != nil {
			return "", "", err
		}
	}
	// Attaching is idempotent, and an existing policy may have been left
	// detached by an interrupted DeleteUser.
	_, err = aws.iam.AttachUserPolicy(aws.ctx, &iam.AttachUserPolicyInput{
		PolicyArn: &policyArn,
		UserName:  &userName,
	})
	if err != nil {
		return "", "", err
	}
	if err := aws.deleteAccessKeys(userName); err != nil {
		return "", "", err
	}
	key, err := aws.iam.CreateAccessKey(aws.ctx, &iam.CreateAccessKeyInput{
		UserName: &userName,
	})
	if err != nil {
		return "", "", err
	}
	return *key.AccessKey.AccessKeyId, *key.AccessKey.SecretAccessKey, nil
}

// bucketPolicy is the IAM policy document granting access to bucketName and
// its objects.
func bucketPolicy(bucketName string) string {
	return fmt.Sprintf(`{
    "Version": "2012-10-17",
    "Statement": [
        {
            "Sid": "ListObjectsInBucket",
            "Effect": "Allow",
            "Action": ["s3:ListBucket"],
            "Resource": ["arn:aws:s3:::%s"]
        },
        {
            "Sid": "AllObjectActions",
            "Effect": "Allow",
            "Action": "s3:*Object",
            "Resource": ["arn:aws:s3:::%s/*"]
        }
    ]
}`, bucketName, bucketName)
}

// updatePolicy makes document the default version of policy, unless it
// already is. IAM keeps at most five versions of a policy, so the old
// non-default versions are deleted first.
func (aws *AWSObjectClient) updatePolicy(policy *iamtypes.Policy, document string) error {
	current, err := aws.iam.GetPolicyVersion(aws.ctx, &iam.GetPolicyVersionInput{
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
	if err := aws.deletePolicyVersions(*policy.Arn); err != nil {
		return err
	}
	_, err = aws.iam.CreatePolicyVersion(aws.ctx, &iam.CreatePolicyVersionInput{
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
	var a, b any
	if json.Unmarshal([]byte(stored), &a) != nil || json.Unmarshal([]byte(want), &b) != nil {
		return false
	}
	return reflect.DeepEqual(a, b)
}

// deletePolicyVersions deletes every version of the policy except the
// default, which IAM requires before it deletes a policy.
func (aws *AWSObjectClient) deletePolicyVersions(policyArn string) error {
	pages := iam.NewListPolicyVersionsPaginator(aws.iam, &iam.ListPolicyVersionsInput{PolicyArn: &policyArn})
	for pages.HasMorePages() {
		page, err := pages.NextPage(aws.ctx)
		if err != nil {
			return err
		}
		for _, v := range page.Versions {
			if v.IsDefaultVersion {
				continue
			}
			if _, err := aws.iam.DeletePolicyVersion(aws.ctx, &iam.DeletePolicyVersionInput{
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
func (aws *AWSObjectClient) deleteAccessKeys(userName string) error {
	pages := iam.NewListAccessKeysPaginator(aws.iam, &iam.ListAccessKeysInput{UserName: &userName})
	for pages.HasMorePages() {
		page, err := pages.NextPage(aws.ctx)
		if err != nil {
			return err
		}
		for _, key := range page.AccessKeyMetadata {
			if _, err := aws.iam.DeleteAccessKey(aws.ctx, &iam.DeleteAccessKeyInput{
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
func (aws *AWSObjectClient) userExists(userName string) (bool, error) {
	pages := iam.NewListUsersPaginator(aws.iam, &iam.ListUsersInput{})
	for pages.HasMorePages() {
		page, err := pages.NextPage(aws.ctx)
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
func (aws *AWSObjectClient) localPolicy(name string) (*iamtypes.Policy, error) {
	pages := iam.NewListPoliciesPaginator(aws.iam, &iam.ListPoliciesInput{Scope: iamtypes.PolicyScopeTypeLocal})
	for pages.HasMorePages() {
		page, err := pages.NextPage(aws.ctx)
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

func (aws *AWSObjectClient) DeleteUser(userName string) error {
	policy, err := aws.localPolicy(userName)
	if err != nil {
		return err
	}
	var awsErr *iamtypes.NoSuchEntityException
	if policy != nil {
		_, err = aws.iam.DetachUserPolicy(aws.ctx, &iam.DetachUserPolicyInput{
			PolicyArn: policy.Arn,
			UserName:  &userName,
		})
		if err != nil && !errors.As(err, &awsErr) {
			return err
		}
		if err := aws.deletePolicyVersions(*policy.Arn); err != nil && !errors.As(err, &awsErr) {
			return err
		}
		_, err = aws.iam.DeletePolicy(aws.ctx, &iam.DeletePolicyInput{
			PolicyArn: policy.Arn,
		})
		if err != nil && !errors.As(err, &awsErr) {
			return err
		}
	}
	if err := aws.deleteAccessKeys(userName); err != nil && !errors.As(err, &awsErr) {
		return err
	}
	_, err = aws.iam.DeleteUser(aws.ctx, &iam.DeleteUserInput{
		UserName: &userName,
	})
	if err != nil && !errors.As(err, &awsErr) {
		return err
	}

	return nil
}

func (aws *AWSObjectClient) ListBuckets() ([]string, error) {
	buckets, err := aws.svc.ListBuckets(aws.ctx, &s3.ListBucketsInput{})
	if err != nil {
		return nil, err
	}
	bucketNames := []string{}
	for _, bucket := range buckets.Buckets {
		bucketNames = append(bucketNames, *bucket.Name)
	}
	return bucketNames, nil
}

func (aws *AWSObjectClient) CreateBucket(bucketName string) error {
	// Create a bucket in AWS
	input := &s3.CreateBucketInput{Bucket: &bucketName}
	// us-east-1 is S3's default location and is rejected as a
	// LocationConstraint; buckets there are created without one.
	if aws.region != "" && aws.region != "us-east-1" {
		input.CreateBucketConfiguration = &types.CreateBucketConfiguration{
			LocationConstraint: types.BucketLocationConstraint(aws.region),
		}
	}
	_, err := aws.svc.CreateBucket(aws.ctx, input)
	if err != nil {
		return err
	}
	return nil
}

// DeleteBucket empties the bucket and deletes it. It deletes every object
// version and delete marker, so that a versioned bucket is emptied too; an
// unversioned bucket lists each object once, with the version ID "null". A
// bucket that doesn't exist is already deleted, so it isn't an error, as with
// DeleteUser.
func (aws *AWSObjectClient) DeleteBucket(bucketName string) error {
	// ListObjectVersions returns at most 1000 entries a page, and
	// DeleteObjects takes at most 1000 keys.
	pages := s3.NewListObjectVersionsPaginator(aws.svc, &s3.ListObjectVersionsInput{Bucket: &bucketName})
	for pages.HasMorePages() {
		page, err := pages.NextPage(aws.ctx)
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
		if err := aws.deleteObjects(bucketName, ids); err != nil {
			return err
		}
	}
	_, err := aws.svc.DeleteBucket(aws.ctx, &s3.DeleteBucketInput{Bucket: &bucketName})
	if isNoSuchBucket(err) {
		return nil
	}
	return err
}

// deleteObjects deletes up to 1000 object versions in one request.
// DeleteObjects reports per-key failures in its response, not as an error.
func (aws *AWSObjectClient) deleteObjects(bucketName string, ids []types.ObjectIdentifier) error {
	if len(ids) == 0 {
		return nil
	}
	out, err := aws.svc.DeleteObjects(aws.ctx, &s3.DeleteObjectsInput{
		Bucket: &bucketName,
		Delete: &types.Delete{Objects: ids, Quiet: awssdk.Bool(true)},
	})
	if err != nil {
		return err
	}
	if len(out.Errors) > 0 {
		e := out.Errors[0]
		return fmt.Errorf("deleting %s from bucket %s: %s: %s (%d failed)",
			awssdk.ToString(e.Key), bucketName, awssdk.ToString(e.Code), awssdk.ToString(e.Message), len(out.Errors))
	}
	return nil
}

// isNoSuchBucket reports whether err is S3's NoSuchBucket. Only some
// operations model it as types.NoSuchBucket, so the error code is checked.
func isNoSuchBucket(err error) bool {
	var apiErr smithy.APIError
	return errors.As(err, &apiErr) && apiErr.ErrorCode() == "NoSuchBucket"
}

type MinioObjectClient struct {
	ObjectClient
	ctx    context.Context
	client *minio.Client
}

func (mc *MinioObjectClient) Auth(opts *ObjectOpts) error {
	// Authenticate with Minio
	var err error
	mc.client, err = minio.New(opts.Endpoint, &minio.Options{
		Creds:  credentials.NewStaticV4(opts.AccessKey, opts.SecretKey, ""),
		Secure: opts.TLS,
	})
	if err != nil {
		return err
	}
	return nil
}

func (mc *MinioObjectClient) Provider() string {
	return "minio"
}

func (mc *MinioObjectClient) Credentials(userName, bucketName string) (string, string, error) {
	// Get Minio credentials
	return "", "", nil
}

func (mc *MinioObjectClient) DeleteUser(userName string) error {
	// Delete a user in Minio
	return nil
}

func (mc *MinioObjectClient) ListBuckets() ([]string, error) {
	// List all buckets in Minio
	buckets, err := mc.client.ListBuckets(mc.ctx)
	if err != nil {
		return nil, err
	}
	bucketNames := []string{}
	for _, bucket := range buckets {
		bucketNames = append(bucketNames, bucket.Name)
	}
	return bucketNames, nil
}

func (mc *MinioObjectClient) CreateBucket(bucketName string) error {
	// Create a bucket in Minio
	return mc.client.MakeBucket(mc.ctx, bucketName, minio.MakeBucketOptions{})
}

func (mc *MinioObjectClient) DeleteBucket(bucketName string) error {
	// Delete a bucket in Minio
	return mc.client.RemoveBucket(mc.ctx, bucketName)
}
