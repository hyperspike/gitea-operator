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
	// rotating the one Gitea uses.
	NewKey(userName string) (string, string, error)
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
	configVersionTag    = "gitea-operator/config-version"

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

func (mc *MinioObjectClient) NewKey(userName string) (string, string, error) {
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
