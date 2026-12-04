package client

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	"google.golang.org/api/googleapi"
)

type ObjectClient interface {
	// Authenticate with the Cloud Provider.
	Auth(opts *ObjectOpts) error
	// ListBuckets lists all buckets.
	ListBuckets() ([]string, error)
	// CreateBucket creates a new bucket. On S3 and GCS the bucket blocks
	// public access, keeps object versions and is encrypted with a
	// customer-managed key (ObjectOpts.KMSKey, or one created for it).
	CreateBucket(bucketName string) error
	// DeleteBucket deletes a bucket with every object version in it, and
	// schedules deletion of the key created for it.
	DeleteBucket(bucketName string) error
	// Create Cloud Provider specific credentials.
	Credentials(userName, bucketName string) (string, string, error)
	// NewKey gives userName, made by Credentials, another access key, for
	// rotating current, the one Gitea uses. A NewKey whose key was lost, as
	// when storing it failed, may be repeated, and must leave current
	// working.
	NewKey(userName, current string) (string, string, error)
	// DeleteKey deletes one of userName's access keys.
	DeleteKey(userName, accessID string) error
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
	// KMSKey is the customer-managed key buckets are encrypted with. Empty
	// means a key is created per bucket.
	KMSKey string
	// Bucket is the Gitea's own bucket. On Azure its keys belong to the
	// bucket's storage account rather than to a user, so the key calls act
	// on it.
	Bucket string
	// NamePrefix begins the tag keys, labels, KMS key aliases and key ring
	// of what the client creates: NamePrefix, or LegacyNamePrefix for a
	// Gitea whose cloud resources were created under it. Empty means
	// NamePrefix.
	NamePrefix string
}

const (
	// NamePrefix begins the names and tags of the cloud resources the
	// operator creates.
	NamePrefix = "forge-operator"
	// LegacyNamePrefix is what releases before the rename to forge-operator
	// used. A Gitea whose resources were created then keeps it, so that its
	// bucket, key and user are still found.
	LegacyNamePrefix = "gitea-operator"
)

// namePrefix is prefix, or NamePrefix when it is unset.
func namePrefix(prefix string) string {
	if prefix == "" {
		return NamePrefix
	}
	return prefix
}

// tagKey is the key of the tag (or, with "/" replaced, the label) name
// under prefix.
func tagKey(prefix, name string) string {
	return namePrefix(prefix) + "/" + name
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
	case "azure":
		a := &AzureObjectClient{ctx: ctx}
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

// WorkloadIdentity is implemented by clients that can let Gitea's
// ServiceAccount reach the bucket through the cloud's workload identity,
// instead of an access key.
type WorkloadIdentity interface {
	// EnsureRole makes sure the role Gitea assumes exists, can use the bucket,
	// and is bound to its ServiceAccount, and returns the role's ARN.
	EnsureRole(opts *RoleOpts) (string, error)
	// DeleteRole removes what EnsureRole made. It tolerates missing pieces.
	DeleteRole(opts *RoleOpts) error
}

// BackupAccess is implemented by clients that can give Gitea a backup bucket
// beside its own. Gitea may write and read the backup bucket but not delete
// from it, so a compromised instance can't destroy its backups; the operator
// deletes expired ones with DeletePrefix.
type BackupAccess interface {
	// GrantBackup lets who write and read bucket, and use its key.
	GrantBackup(who Principal, bucket string) error
	// RevokeBackup removes what GrantBackup granted. It tolerates missing
	// pieces, including a bucket that no longer exists.
	RevokeBackup(who Principal, bucket string) error
	// GrantRestore lets who list and read bucket, and decrypt with its key,
	// for restoring a backup from it.
	GrantRestore(who Principal, bucket string) error
	// RevokeRestore removes what GrantRestore granted, tolerating missing
	// pieces.
	RevokeRestore(who Principal, bucket string) error
	// DeletePrefix deletes the objects under prefix in bucket. The bucket
	// keeps their versions for its noncurrent expiry, so a deleted backup
	// stays recoverable for that long.
	DeletePrefix(bucket, prefix string) error
}

// Principal is the identity Gitea reaches object storage as: the cloud user
// its access key belongs to, or the IAM role its ServiceAccount assumes.
// Exactly one is set.
type Principal struct {
	// User is the IAM user, or GCP service account (by display name).
	User string
	// Role is the name of an IAM role the operator created.
	Role string
}

// RoleOpts describes the role Gitea's ServiceAccount assumes.
type RoleOpts struct {
	// Name of the role the operator creates, unless RoleARN is set.
	Name   string
	Bucket string
	// Namespace and ServiceAccount identify Gitea's pod.
	Namespace      string
	ServiceAccount string
	// OIDCIssuer is the cluster's service account issuer, for IRSA.
	OIDCIssuer string
	// Cluster is the EKS cluster name, for Pod Identity. When set the role
	// trusts EKS Pod Identity and is associated with the ServiceAccount.
	Cluster string
	// ClusterRegion is the EKS cluster's region, when it is not the bucket's.
	ClusterRegion string
	// RoleARN is an existing role to use instead of creating one.
	RoleARN string
}

const (
	// BucketConfigVersion identifies the configuration the operator gives the
	// buckets it creates, and is tagged (S3) or labelled (GCS) on them. Raise
	// it when that configuration changes, so buckets made by older versions
	// can be found and brought up to date.
	BucketConfigVersion = "1"
	// configVersionTag is the tag, under the client's name prefix, that
	// BucketConfigVersion is recorded in.
	configVersionTag = "config-version"

	// keyDeletionDays is how long the key of a deleted bucket stays
	// recoverable.
	keyDeletionDays = 30
	// noncurrentDays is how long a deleted or overwritten object stays
	// recoverable. Gitea and Forgejo delete objects themselves (attachments,
	// archives, packages, Actions logs and artifacts), so with versioning on,
	// noncurrent versions would otherwise be kept forever.
	noncurrentDays = 30
	// archiveNoncurrentDays is the same for repository archives, which are a
	// cache: Gitea and Forgejo regenerate them on demand and delete them
	// after a day.
	archiveNoncurrentDays = 1
	archivePrefix         = "repo-archive/"
	// multipartDays is how long an unfinished multipart upload is kept.
	multipartDays = 7
)

// allow is a policy statement's Allow effect.
const allow = "Allow"

// policyVersion is the IAM policy language version.
const policyVersion = "2012-10-17"

// policyDocument is an AWS IAM or S3 bucket policy.
type policyDocument struct {
	Version   string            `json:"Version"`
	Statement []policyStatement `json:"Statement"`
}

type policyStatement struct {
	Sid       string   `json:"Sid"`
	Effect    string   `json:"Effect"`
	Principal any      `json:"Principal,omitempty"`
	Action    []string `json:"Action"`
	Resource  []string `json:"Resource,omitempty"`
	Condition any      `json:"Condition,omitempty"`
}

func googleStatus(err error, code int) bool {
	var ge *googleapi.Error
	return errors.As(err, &ge) && ge.Code == code
}

func isConflict(err error) bool { return googleStatus(err, http.StatusConflict) }
func isNotFound(err error) bool { return googleStatus(err, http.StatusNotFound) }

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

func (mc *MinioObjectClient) NewKey(userName, _ string) (string, string, error) {
	return "", "", nil
}

func (mc *MinioObjectClient) DeleteKey(userName, accessID string) error {
	return nil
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
