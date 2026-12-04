package client

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"cloud.google.com/go/compute/metadata"
	gcpiam "cloud.google.com/go/iam"
	"cloud.google.com/go/storage"
	"google.golang.org/api/cloudkms/v1"
	giam "google.golang.org/api/iam/v1"
	"google.golang.org/api/iterator"
	"google.golang.org/api/option"
)

const (
	// gcpKeyRotation is how often Cloud KMS rotates the keys the operator
	// creates: 90 days, the longest the CIS benchmark allows.
	gcpKeyRotation = 90 * 24 * time.Hour
)

// GCPIAMOptions and GCPKMSOptions are extra options for the GCS client's IAM
// and Cloud KMS API clients. Cloud Storage and the metadata server can be
// redirected with STORAGE_EMULATOR_HOST and GCE_METADATA_HOST, but IAM and
// Cloud KMS have no such variable, so tests set an endpoint here to reach a
// fake.
var (
	GCPIAMOptions []option.ClientOption
	GCPKMSOptions []option.ClientOption
)

type GCPObjectClient struct {
	ObjectClient
	ctx        context.Context
	client     *storage.Client
	iam        *giam.Service
	kms        *cloudkms.Service
	projectID  string
	projectNum string
	location   string
	kmsKey     string
	// prefix names the key ring that holds the keys the client creates for
	// buckets. Key rings can't be deleted, and a Gitea's key stays in the
	// one it was created in.
	prefix string
}

// NewGCPObjectClient wraps already-configured Cloud Storage, IAM and Cloud
// KMS clients, for callers that point them somewhere other than Google's
// default endpoints, such as the recording fake the cloud security scan runs
// against.
func NewGCPObjectClient(ctx context.Context, client *storage.Client, iamSvc *giam.Service, kmsSvc *cloudkms.Service,
	projectID, projectNum string, opts *ObjectOpts) ObjectClient {
	return &GCPObjectClient{
		ctx: ctx, client: client, iam: iamSvc, kms: kmsSvc,
		projectID: projectID, projectNum: projectNum,
		location: gcsLocation(opts.Region), kmsKey: opts.KMSKey, prefix: namePrefix(opts.NamePrefix),
	}
}

// gcsLocation is the bucket location for a Gitea's region. Unset, and the
// "auto" Gitea's S3 client uses for GCS, mean the US multi-region.
func gcsLocation(region string) string {
	if region == "" || region == "auto" {
		return "US"
	}
	return strings.ToUpper(region)
}

func (gcp *GCPObjectClient) Auth(opts *ObjectOpts) error {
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
	gcp.kms, err = cloudkms.NewService(gcp.ctx, GCPKMSOptions...)
	if err != nil {
		return err
	}
	gcp.location = gcsLocation(opts.Region)
	gcp.kmsKey = opts.KMSKey
	gcp.prefix = namePrefix(opts.NamePrefix)
	return nil
}

func (gcp *GCPObjectClient) Provider() string {
	return "gcp"
}

var keyUnsafe = regexp.MustCompile(`[^a-zA-Z0-9_-]`)

// gcpKeyID names the key the operator creates for a bucket. Key IDs are at
// most 63 characters, so longer bucket names are cut and given a hash.
func gcpKeyID(bucket string) string {
	id := keyUnsafe.ReplaceAllString(bucket, "-")
	if len(id) > 63 {
		sum := sha256.Sum256([]byte(bucket))
		id = id[:54] + "-" + hex.EncodeToString(sum[:])[:8]
	}
	return id
}

// The key ring has to be in the bucket's location; Cloud KMS spells
// locations in lower case.
func (gcp *GCPObjectClient) keyLocation() string {
	return "projects/" + gcp.projectID + "/locations/" + strings.ToLower(gcp.location)
}

func (gcp *GCPObjectClient) createdKey(bucket string) string {
	return gcp.keyLocation() + "/keyRings/" + gcp.prefix + "/cryptoKeys/" + gcpKeyID(bucket)
}

// bucketKey returns the key that encrypts bucket: the configured key, or one
// it creates for the bucket, which it lets Cloud Storage use.
func (gcp *GCPObjectClient) bucketKey(bucket string) (string, error) {
	if gcp.kmsKey != "" {
		return gcp.kmsKey, nil
	}
	rings := gcp.kms.Projects.Locations.KeyRings
	if _, err := rings.Create(gcp.keyLocation(), &cloudkms.KeyRing{}).
		KeyRingId(gcp.prefix).Context(gcp.ctx).Do(); err != nil && !isConflict(err) {
		return "", fmt.Errorf("key ring: %w", err)
	}
	key := gcp.createdKey(bucket)
	if _, err := rings.CryptoKeys.Create(gcp.keyLocation()+"/keyRings/"+gcp.prefix, &cloudkms.CryptoKey{
		Purpose:          "ENCRYPT_DECRYPT",
		RotationPeriod:   fmt.Sprintf("%ds", int64(gcpKeyRotation.Seconds())),
		NextRotationTime: time.Now().Add(gcpKeyRotation).UTC().Format(time.RFC3339),
		Labels:           map[string]string{gcp.prefix: "true"},
	}).CryptoKeyId(gcpKeyID(bucket)).Context(gcp.ctx).Do(); err != nil && !isConflict(err) {
		return "", fmt.Errorf("crypto key: %w", err)
	}
	// Cloud Storage encrypts with the key as the project's service agent.
	agent, err := gcp.client.ServiceAccount(gcp.ctx, gcp.projectID)
	if err != nil {
		return "", fmt.Errorf("storage service agent: %w", err)
	}
	if err := gcp.grantKey(key, "serviceAccount:"+agent); err != nil {
		return "", fmt.Errorf("grant key: %w", err)
	}
	return key, nil
}

func (gcp *GCPObjectClient) grantKey(key, member string) error {
	const role = "roles/cloudkms.cryptoKeyEncrypterDecrypter"
	keys := gcp.kms.Projects.Locations.KeyRings.CryptoKeys
	policy, err := keys.GetIamPolicy(key).Context(gcp.ctx).Do()
	if err != nil {
		return err
	}
	for _, b := range policy.Bindings {
		if b.Role == role && slices.Contains(b.Members, member) {
			return nil
		}
	}
	policy.Bindings = append(policy.Bindings, &cloudkms.Binding{Role: role, Members: []string{member}})
	_, err = keys.SetIamPolicy(key, &cloudkms.SetIamPolicyRequest{Policy: policy}).Context(gcp.ctx).Do()
	return err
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
	// objectUser reads, writes and deletes objects; unlike objectAdmin it
	// cannot change who else may.
	var role gcpiam.RoleName = "roles/storage.objectUser"
	policy.Add("serviceAccount:"+serviceAccount.Email, role)
	if err := bucket.IAM().SetPolicy(gcp.ctx, policy); err != nil {
		return "", "", err
	}
	if err := gcp.deleteHMACKeys(serviceAccount.Email); err != nil {
		return "", "", err
	}
	return gcp.newKey(serviceAccount.Email)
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
	key, err := gcp.bucketKey(bucketName)
	if err != nil {
		return fmt.Errorf("bucket key: %w", err)
	}
	// One call sets everything, so there is never an unsecured bucket.
	return gcp.client.Bucket(bucketName).Create(gcp.ctx, gcp.projectID, &storage.BucketAttrs{
		Location:                 gcp.location,
		UniformBucketLevelAccess: storage.UniformBucketLevelAccess{Enabled: true},
		PublicAccessPrevention:   storage.PublicAccessPreventionEnforced,
		VersioningEnabled:        true,
		Encryption:               &storage.BucketEncryption{DefaultKMSKeyName: key},
		Lifecycle:                gcsLifecycle(),
		// Label keys allow neither "/" nor upper case.
		Labels: map[string]string{strings.ReplaceAll(tagKey(gcp.prefix, configVersionTag), "/", "_"): BucketConfigVersion},
	})
}

// gcsLifecycle expires noncurrent versions, repository archives sooner, and
// abandoned multipart uploads.
func gcsLifecycle() storage.Lifecycle {
	return storage.Lifecycle{Rules: []storage.LifecycleRule{
		{
			Action:    storage.LifecycleAction{Type: storage.DeleteAction},
			Condition: storage.LifecycleCondition{Liveness: storage.Archived, DaysSinceNoncurrentTime: noncurrentDays},
		},
		{
			Action: storage.LifecycleAction{Type: storage.DeleteAction},
			Condition: storage.LifecycleCondition{
				Liveness: storage.Archived, DaysSinceNoncurrentTime: archiveNoncurrentDays,
				MatchesPrefix: []string{archivePrefix},
			},
		},
		{
			Action:    storage.LifecycleAction{Type: storage.AbortIncompleteMPUAction},
			Condition: storage.LifecycleCondition{AgeInDays: multipartDays},
		},
	}}
}

func (gcp *GCPObjectClient) NewKey(userName, _ string) (string, string, error) {
	sa, err := gcp.serviceAccount(userName)
	if err != nil {
		return "", "", err
	}
	if sa == nil {
		return "", "", fmt.Errorf("service account %s not found", userName)
	}
	return gcp.newKey(sa.Email)
}

func (gcp *GCPObjectClient) newKey(email string) (string, string, error) {
	key, err := gcp.client.CreateHMACKey(gcp.ctx, gcp.projectID, email)
	if err != nil {
		return "", "", err
	}
	return key.AccessID, key.Secret, nil
}

// DeleteKey deactivates the HMAC key first, as Cloud Storage requires.
func (gcp *GCPObjectClient) DeleteKey(userName, accessID string) error {
	h := gcp.client.HMACKeyHandle(gcp.projectID, accessID)
	if _, err := h.Update(gcp.ctx, storage.HMACKeyAttrsToUpdate{State: storage.Inactive}); err != nil {
		if isGCSNotFound(err) {
			return nil
		}
		return err
	}
	return h.Delete(gcp.ctx)
}

// isGCSNotFound reports whether err means the bucket doesn't exist. Object
// listings return storage.ErrBucketNotExist; a bucket delete returns the API's
// 404.
func isGCSNotFound(err error) bool {
	return errors.Is(err, storage.ErrBucketNotExist) || isNotFound(err)
}

func (gcp *GCPObjectClient) DeleteBucket(bucketName string) error {
	// Cloud Storage only deletes an empty bucket, and in a versioned bucket
	// that includes the noncurrent versions.
	bucket := gcp.client.Bucket(bucketName)
	it := bucket.Objects(gcp.ctx, &storage.Query{Versions: true})
	for {
		attrs, err := it.Next()
		if err == iterator.Done {
			break
		}
		if isGCSNotFound(err) {
			return gcp.destroyCreatedKey(bucketName)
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
	return gcp.destroyCreatedKey(bucketName)
}

// destroyCreatedKey destroys the versions of the key created for a bucket.
// Cloud KMS keys cannot be deleted, and a key without versions is unusable.
// Destruction is scheduled, so it can be undone for a while.
func (gcp *GCPObjectClient) destroyCreatedKey(bucketName string) error {
	if gcp.kmsKey != "" {
		// A configured key is the user's, and outlives the bucket.
		return nil
	}
	versions := gcp.kms.Projects.Locations.KeyRings.CryptoKeys.CryptoKeyVersions
	err := versions.List(gcp.createdKey(bucketName)).Pages(gcp.ctx, func(page *cloudkms.ListCryptoKeyVersionsResponse) error {
		for _, v := range page.CryptoKeyVersions {
			if v.State != "ENABLED" && v.State != "DISABLED" {
				continue
			}
			if _, err := versions.Destroy(v.Name, &cloudkms.DestroyCryptoKeyVersionRequest{}).Context(gcp.ctx).Do(); err != nil {
				return err
			}
		}
		return nil
	})
	if isNotFound(err) {
		return nil
	}
	return err
}
