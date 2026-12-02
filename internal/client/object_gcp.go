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
)

const (
	// gcpKeyRing holds the keys the operator creates for buckets.
	gcpKeyRing = "gitea-operator"
	// gcpKeyRotation is how often Cloud KMS rotates the keys the operator
	// creates: 90 days, the longest the CIS benchmark allows.
	gcpKeyRotation = 90 * 24 * time.Hour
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
		location: gcsLocation(opts.Region), kmsKey: opts.KMSKey,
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
	gcp.iam, err = giam.NewService(gcp.ctx)
	if err != nil {
		return err
	}
	gcp.kms, err = cloudkms.NewService(gcp.ctx)
	if err != nil {
		return err
	}
	gcp.location = gcsLocation(opts.Region)
	gcp.kmsKey = opts.KMSKey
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
	return gcp.keyLocation() + "/keyRings/" + gcpKeyRing + "/cryptoKeys/" + gcpKeyID(bucket)
}

// bucketKey returns the key that encrypts bucket: the configured key, or one
// it creates for the bucket, which it lets Cloud Storage use.
func (gcp *GCPObjectClient) bucketKey(bucket string) (string, error) {
	if gcp.kmsKey != "" {
		return gcp.kmsKey, nil
	}
	rings := gcp.kms.Projects.Locations.KeyRings
	if _, err := rings.Create(gcp.keyLocation(), &cloudkms.KeyRing{}).
		KeyRingId(gcpKeyRing).Context(gcp.ctx).Do(); err != nil && !isConflict(err) {
		return "", fmt.Errorf("key ring: %w", err)
	}
	key := gcp.createdKey(bucket)
	if _, err := rings.CryptoKeys.Create(gcp.keyLocation()+"/keyRings/"+gcpKeyRing, &cloudkms.CryptoKey{
		Purpose:          "ENCRYPT_DECRYPT",
		RotationPeriod:   fmt.Sprintf("%ds", int64(gcpKeyRotation.Seconds())),
		NextRotationTime: time.Now().Add(gcpKeyRotation).UTC().Format(time.RFC3339),
		Labels:           map[string]string{"gitea-operator": "true"},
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

func (gcp *GCPObjectClient) Credentials(userName, bucketName string) (string, string, error) {
	found := false
	resp, err := gcp.iam.Projects.ServiceAccounts.List("projects/" + gcp.projectNum).Do()
	if err != nil {
		return "", "", err
	}
	for _, sa := range resp.Accounts {
		if sa.DisplayName == userName {
			found = true
			break
		}
	}
	if !found {
		// Create a service account
		_, err = gcp.iam.Projects.ServiceAccounts.Create("projects/"+gcp.projectID, &giam.CreateServiceAccountRequest{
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
	id := "serviceAccount:" + gcp.serviceAccountEmail(userName)
	// objectUser reads, writes and deletes objects; unlike objectAdmin it
	// cannot change who else may.
	var role gcpiam.RoleName = "roles/storage.objectUser"
	policy.Add(id, role)
	if err := bucket.IAM().SetPolicy(gcp.ctx, policy); err != nil {
		return "", "", err
	}
	return gcp.NewKey(userName)
}

func (gcp *GCPObjectClient) DeleteUser(userName string) error {
	// Delete a user in GCP
	resp, err := gcp.iam.Projects.ServiceAccounts.List("projects/" + gcp.projectNum).Do()
	if err != nil {
		return err
	}
	for _, sa := range resp.Accounts {
		if sa.DisplayName == userName {
			_, err := gcp.iam.Projects.ServiceAccounts.Delete("projects/" + gcp.projectID + "/serviceAccounts/" + sa.Email).Do()
			if err != nil {
				return err
			}
			break
		}
	}
	return nil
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
		Labels: map[string]string{strings.ReplaceAll(configVersionTag, "/", "_"): BucketConfigVersion},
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

func (gcp *GCPObjectClient) serviceAccountEmail(userName string) string {
	return userName + "@" + gcp.projectID + ".iam.gserviceaccount.com"
}

func (gcp *GCPObjectClient) NewKey(userName string) (string, string, error) {
	key, err := gcp.client.CreateHMACKey(gcp.ctx, gcp.projectID, gcp.serviceAccountEmail(userName))
	if err != nil {
		return "", "", err
	}
	return key.AccessID, key.Secret, nil
}

// DeleteKey deactivates the HMAC key first, as Cloud Storage requires.
func (gcp *GCPObjectClient) DeleteKey(userName, accessID string) error {
	h := gcp.client.HMACKeyHandle(gcp.projectID, accessID)
	if _, err := h.Update(gcp.ctx, storage.HMACKeyAttrsToUpdate{State: storage.Inactive}); err != nil {
		if isNotFound(err) {
			return nil
		}
		return err
	}
	return h.Delete(gcp.ctx)
}

func bucketGone(err error) bool {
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
		if bucketGone(err) {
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
	if err := bucket.Delete(gcp.ctx); err != nil && !bucketGone(err) {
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
