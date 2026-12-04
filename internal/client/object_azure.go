package client

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/arm"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/storage/armstorage"
	"github.com/Azure/azure-sdk-for-go/sdk/security/keyvault/azkeys"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/container"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/sas"
)

const (
	// AzureContainer is the blob container Gitea's data goes in, inside the
	// storage account that stands for its bucket.
	AzureContainer = "gitea"
	// azureBucketTag, under the client's name prefix, names the bucket a
	// storage account stands for.
	azureBucketTag = "bucket"
	// azureActiveKeyTag, under the client's name prefix, names the account
	// key Gitea uses, key1 or key2, so rotation regenerates the other one.
	azureActiveKeyTag = "active-key"
	azureKey1         = "key1"
	azureKey2         = "key2"
	// azureKeyRotation is how often Key Vault rotates the keys the operator
	// creates, as an ISO 8601 duration; 90 days, as on GCP.
	azureKeyRotation = "P90D"
	// azureKeyExpiry is how long each key version is valid. Rotation makes a
	// new version long before that; Storage stops working with an expired
	// key, so the margin is wide.
	azureKeyExpiry     = "P2Y"
	azureKeyExpiryTime = 2 * 365 * 24 * time.Hour
	azureKeySize       = 3072
	// azureSoftDeleteDays is how long a deleted blob or container stays
	// recoverable, on top of the versions kept for noncurrentDays.
	azureSoftDeleteDays = 7
	// azureAccountKeyDays is the account key age Azure flags as overdue for
	// rotation: the operator replaces Gitea's key weekly, and regenerates the
	// replaced one a day later.
	azureAccountKeyDays = 8
)

// AzureSettings says where the operator creates Azure object storage. main
// sets it from the operator's flags.
type AzureSettings struct {
	// SubscriptionID and ResourceGroup hold the storage accounts.
	SubscriptionID string
	ResourceGroup  string
	// KeyVault is the ARM ID of the Key Vault that holds the keys the
	// operator creates for buckets. It needs purge protection.
	KeyVault string
	// EncryptionIdentity is the ARM ID of the user-assigned managed identity
	// storage accounts reach their key with. It needs the Key Vault Crypto
	// Service Encryption User role on KeyVault, and on any vault a Gitea's
	// kmsKey is in.
	EncryptionIdentity string
	// Subnets (ARM IDs, with the Microsoft.Storage service endpoint) and
	// IPRanges (addresses or CIDRs) may reach the storage accounts; every
	// other network is denied. Gitea's nodes must be in one of them.
	Subnets  []string
	IPRanges []string

	// Credential, ARM, KeyVaultURL, KeyVaultOptions, BlobURL and Blob
	// point the clients somewhere other than Azure, for tests: Credential
	// replaces DefaultAzureCredential, ARM, KeyVaultOptions and Blob are the
	// Resource Manager, Key Vault and blob client options, KeyVaultURL is
	// the vault's URL, otherwise derived from KeyVault, and BlobURL gives a
	// storage account's blob service URL, otherwise AzureBlobURL.
	Credential      azcore.TokenCredential
	ARM             *arm.ClientOptions
	KeyVaultURL     string
	KeyVaultOptions *azkeys.ClientOptions
	BlobURL         func(account string) string
	Blob            *container.ClientOptions
	// TokenProtocol is the protocol backup tokens allow. Empty means HTTPS
	// only; emulators without TLS need sas.ProtocolHTTPSandHTTP.
	TokenProtocol sas.Protocol
}

// Azure is the operator's Azure configuration.
var Azure AzureSettings

// AccountName is the storage account that stands for bucket. Account names
// are 3 to 24 lowercase letters and digits, unique across all of Azure, so
// the name is a hash of the bucket's, which is unique to the Gitea within
// the cluster, and of the subscription and resource group, so clusters with
// a Gitea of the same name, namespace and host don't collide.
func (s AzureSettings) AccountName(bucket string) string {
	sum := sha256.Sum256([]byte(s.SubscriptionID + "\x00" + s.ResourceGroup + "\x00" + bucket))
	return "gitea" + hex.EncodeToString(sum[:])[:19]
}

// AzureAccountName is the storage account that stands for bucket under the
// operator's Azure settings.
func AzureAccountName(bucket string) string {
	return Azure.AccountName(bucket)
}

// AzureObjectClient keeps each bucket in a storage account of its own, with
// Gitea's data in its AzureContainer. Gitea reaches it with one of the
// account's two keys, so rotating means regenerating the key Gitea isn't
// using, and a principal is the account rather than a user.
type AzureObjectClient struct {
	ObjectClient
	ctx        context.Context
	accounts   *armstorage.AccountsClient
	blobs      *armstorage.BlobServicesClient
	containers *armstorage.BlobContainersClient
	policies   *armstorage.ManagementPoliciesClient
	keys       *azkeys.Client
	settings   AzureSettings
	vaultURL   string
	location   string
	kmsKey     string
	prefix     string
	// endpoint is spec.objectStorage.endpoint, the blob endpoint of the
	// Gitea's own account; other accounts are reached on its domain.
	endpoint string
	// account is the storage account of the Gitea's own bucket, whose keys
	// Credentials, NewKey, DeleteKey and DeleteUser manage.
	account string
}

// NewAzureObjectClient builds the client from settings rather than the
// package's Azure, for callers that point it at a fake.
func NewAzureObjectClient(ctx context.Context, settings AzureSettings, opts *ObjectOpts) (ObjectClient, error) {
	a := &AzureObjectClient{ctx: ctx}
	if err := a.auth(settings, opts); err != nil {
		return nil, err
	}
	return a, nil
}

func (a *AzureObjectClient) Auth(opts *ObjectOpts) error {
	return a.auth(Azure, opts)
}

func (a *AzureObjectClient) auth(settings AzureSettings, opts *ObjectOpts) error {
	if settings.SubscriptionID == "" || settings.ResourceGroup == "" {
		return errors.New("azure object storage needs the operator's --azure-subscription-id and --azure-resource-group")
	}
	if opts.KMSKey == "" && settings.KeyVault == "" {
		return errors.New("azure object storage needs the operator's --azure-key-vault, or spec.objectStorage.kmsKey")
	}
	if settings.EncryptionIdentity == "" {
		return errors.New("azure object storage needs the operator's --azure-encryption-identity")
	}
	if len(settings.Subnets) == 0 && len(settings.IPRanges) == 0 {
		return errors.New("azure object storage needs the operator's --azure-subnets or --azure-ip-ranges, " +
			"to let Gitea's nodes reach the storage account")
	}
	if opts.Region == "" {
		return errors.New("azure object storage needs spec.objectStorage.region")
	}
	cred := settings.Credential
	if cred == nil {
		c, err := azidentity.NewDefaultAzureCredential(nil)
		if err != nil {
			return fmt.Errorf("azure credentials: %w", err)
		}
		cred = c
	}
	factory, err := armstorage.NewClientFactory(settings.SubscriptionID, cred, settings.ARM)
	if err != nil {
		return err
	}
	a.accounts = factory.NewAccountsClient()
	a.blobs = factory.NewBlobServicesClient()
	a.containers = factory.NewBlobContainersClient()
	a.policies = factory.NewManagementPoliciesClient()

	a.settings = settings
	a.location = strings.ToLower(opts.Region)
	a.kmsKey = opts.KMSKey
	a.prefix = opts.NamePrefix
	a.endpoint = opts.Endpoint
	a.account = settings.AccountName(opts.Bucket)
	if opts.KMSKey == "" {
		a.vaultURL = settings.KeyVaultURL
		if a.vaultURL == "" {
			name := settings.KeyVault[strings.LastIndex(settings.KeyVault, "/")+1:]
			a.vaultURL = "https://" + name + ".vault.azure.net/"
		}
		a.keys, err = azkeys.NewClient(a.vaultURL, cred, settings.KeyVaultOptions)
		if err != nil {
			return err
		}
	}
	return nil
}

func (a *AzureObjectClient) Provider() string {
	return "azure"
}

func azureStatus(err error, code int) bool {
	var re *azcore.ResponseError
	return errors.As(err, &re) && re.StatusCode == code
}

// ListBuckets lists the buckets the resource group's storage accounts stand
// for. CreateBucket tags an account with its bucket only once it has
// finished setting it up, so an account left half done isn't listed, and
// the next CreateBucket finishes it.
func (a *AzureObjectClient) ListBuckets() ([]string, error) {
	var buckets []string
	pager := a.accounts.NewListByResourceGroupPager(a.settings.ResourceGroup, nil)
	for pager.More() {
		page, err := pager.NextPage(a.ctx)
		if err != nil {
			return nil, err
		}
		for _, acct := range page.Value {
			// Accounts created under either prefix are listed, so the
			// controller can tell whether a Gitea's bucket predates the
			// rename to forge-operator.
			for _, prefix := range []string{NamePrefix, LegacyNamePrefix} {
				if b := acct.Tags[tagKey(prefix, azureBucketTag)]; b != nil {
					buckets = append(buckets, *b)
					break
				}
			}
		}
	}
	return buckets, nil
}

// azureKey is where a bucket's key is: its vault and name, and a version
// when kmsKey pins one.
type azureKey struct {
	vault, name, version string
}

// parseKeyID splits a Key Vault key identifier,
// https://<vault>.vault.azure.net/keys/<name>[/<version>].
func parseKeyID(id string) (azureKey, error) {
	u, err := url.Parse(id)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return azureKey{}, fmt.Errorf("kmsKey %q is not a Key Vault key identifier", id)
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) < 2 || len(parts) > 3 || parts[0] != "keys" || parts[1] == "" {
		return azureKey{}, fmt.Errorf("kmsKey %q is not a Key Vault key identifier", id)
	}
	k := azureKey{vault: "https://" + u.Host + "/", name: parts[1]}
	if len(parts) == 3 {
		k.version = parts[2]
	}
	return k, nil
}

// bucketKey returns the key that encrypts bucket's account: kmsKey, or one
// the operator creates for it in its vault, named after the account. A key
// the operator creates rotates every azureKeyRotation; the account follows
// the key's latest version, since no version is pinned.
func (a *AzureObjectClient) bucketKey(account string) (azureKey, error) {
	if a.kmsKey != "" {
		return parseKeyID(a.kmsKey)
	}
	k := azureKey{vault: a.vaultURL, name: account}
	_, err := a.keys.GetKey(a.ctx, account, "", nil)
	if err == nil {
		return k, nil
	}
	if !azureStatus(err, http.StatusNotFound) {
		return k, fmt.Errorf("key %s: %w", account, err)
	}
	expires := time.Now().Add(azureKeyExpiryTime)
	_, err = a.keys.CreateKey(a.ctx, account, azkeys.CreateKeyParameters{
		Kty:     new(azkeys.KeyTypeRSA),
		KeySize: new(int32(azureKeySize)),
		KeyOps:  []*azkeys.KeyOperation{new(azkeys.KeyOperationWrapKey), new(azkeys.KeyOperationUnwrapKey)},
		KeyAttributes: &azkeys.KeyAttributes{
			Enabled: new(true),
			Expires: &expires,
		},
		Tags: map[string]*string{tagKey(a.prefix, configVersionTag): new(BucketConfigVersion)},
	}, nil)
	if azureStatus(err, http.StatusConflict) {
		// The key of a deleted bucket of the same name, which purge
		// protection keeps for the vault's retention. Recovering it brings
		// its rotation policy back too. Key Vault finishes the recovery in
		// the background; until then the account can't use the key, and
		// creating it fails and is retried.
		if _, err := a.keys.RecoverDeletedKey(a.ctx, account, nil); err != nil &&
			!azureStatus(err, http.StatusConflict) {
			return k, fmt.Errorf("recover deleted key %s: %w", account, err)
		}
		return k, nil
	}
	if err != nil {
		return k, fmt.Errorf("create key %s: %w", account, err)
	}
	_, err = a.keys.UpdateKeyRotationPolicy(a.ctx, account, azkeys.KeyRotationPolicy{
		Attributes: &azkeys.KeyRotationPolicyAttributes{ExpiryTime: new(azureKeyExpiry)},
		LifetimeActions: []*azkeys.LifetimeAction{{
			Action:  &azkeys.LifetimeActionType{Type: new(azkeys.KeyRotationPolicyActionRotate)},
			Trigger: &azkeys.LifetimeActionTrigger{TimeAfterCreate: new(azureKeyRotation)},
		}},
	}, nil)
	if err != nil {
		return k, fmt.Errorf("set rotation of key %s: %w", account, err)
	}
	return k, nil
}

// CreateBucket creates the storage account that stands for bucket, and its
// container. The account takes no anonymous access, only TLS 1.2 or later
// and only the configured networks, keeps blob versions, and is encrypted
// with a customer-managed key, reached through the encryption identity. Its
// keys are the only way in besides Azure AD, since Gitea authenticates with
// one. Every step can be repeated, so the next CreateBucket finishes one
// that failed partway; the bucket tag ListBuckets looks for is set last.
func (a *AzureObjectClient) CreateBucket(bucket string) error {
	account := a.settings.AccountName(bucket)
	// Only the Gitea's own account has a key handed out, which the operator
	// rotates. A backup account's keys only sign its tokens, so Azure's key
	// expiration policy would flag it forever.
	tags := map[string]*string{tagKey(a.prefix, configVersionTag): new(BucketConfigVersion)}
	var keyPolicy *armstorage.KeyPolicy
	if account == a.account {
		tags[tagKey(a.prefix, azureActiveKeyTag)] = new(azureKey1)
		keyPolicy = &armstorage.KeyPolicy{KeyExpirationPeriodInDays: new(int32(azureAccountKeyDays))}
	}
	key, err := a.bucketKey(account)
	if err != nil {
		return err
	}
	keyVault := &armstorage.KeyVaultProperties{
		KeyName:     new(key.name),
		KeyVaultURI: new(key.vault),
	}
	if key.version != "" {
		keyVault.KeyVersion = new(key.version)
	}
	service := &armstorage.EncryptionService{Enabled: new(true), KeyType: new(armstorage.KeyTypeAccount)}
	poller, err := a.accounts.BeginCreate(a.ctx, a.settings.ResourceGroup, account, armstorage.AccountCreateParameters{
		Kind:     new(armstorage.KindStorageV2),
		Location: new(a.location),
		SKU:      &armstorage.SKU{Name: new(armstorage.SKUNameStandardZRS)},
		Identity: &armstorage.Identity{
			Type: new(armstorage.IdentityTypeUserAssigned),
			UserAssignedIdentities: map[string]*armstorage.UserAssignedIdentity{
				a.settings.EncryptionIdentity: {},
			},
		},
		Tags: tags,
		Properties: &armstorage.AccountPropertiesCreateParameters{
			AccessTier:                   new(armstorage.AccessTierHot),
			AllowBlobPublicAccess:        new(false),
			AllowCrossTenantReplication:  new(false),
			AllowSharedKeyAccess:         new(true),
			AllowedCopyScope:             new(armstorage.AllowedCopyScopeAAD),
			DefaultToOAuthAuthentication: new(false),
			EnableHTTPSTrafficOnly:       new(true),
			IsLocalUserEnabled:           new(false),
			IsSftpEnabled:                new(false),
			MinimumTLSVersion:            new(armstorage.MinimumTLSVersionTLS12),
			NetworkRuleSet:               a.networkRules(),
			KeyPolicy:                    keyPolicy,
			Encryption: &armstorage.Encryption{
				KeySource:                       new(armstorage.KeySourceMicrosoftKeyvault),
				KeyVaultProperties:              keyVault,
				EncryptionIdentity:              &armstorage.EncryptionIdentity{EncryptionUserAssignedIdentity: new(a.settings.EncryptionIdentity)},
				RequireInfrastructureEncryption: new(true),
				Services: &armstorage.EncryptionServices{
					Blob: service, File: service, Queue: service, Table: service,
				},
			},
		},
	}, nil)
	if err != nil {
		return fmt.Errorf("create storage account %s: %w", account, err)
	}
	if _, err := poller.PollUntilDone(a.ctx, nil); err != nil {
		return fmt.Errorf("create storage account %s: %w", account, err)
	}

	_, err = a.blobs.SetServiceProperties(a.ctx, a.settings.ResourceGroup, account, armstorage.BlobServiceProperties{
		BlobServiceProperties: &armstorage.BlobServicePropertiesProperties{
			IsVersioningEnabled: new(true),
			DeleteRetentionPolicy: &armstorage.DeleteRetentionPolicy{
				Enabled: new(true), Days: new(int32(azureSoftDeleteDays)),
			},
			ContainerDeleteRetentionPolicy: &armstorage.DeleteRetentionPolicy{
				Enabled: new(true), Days: new(int32(azureSoftDeleteDays)),
			},
		},
	}, nil)
	if err != nil {
		return fmt.Errorf("configure blob service of %s: %w", account, err)
	}

	if err := a.setLifecycle(account); err != nil {
		return err
	}

	_, err = a.containers.Create(a.ctx, a.settings.ResourceGroup, account, AzureContainer, armstorage.BlobContainer{
		ContainerProperties: &armstorage.ContainerProperties{PublicAccess: new(armstorage.PublicAccessNone)},
	}, nil)
	if err != nil && !azureStatus(err, http.StatusConflict) {
		return fmt.Errorf("create container in %s: %w", account, err)
	}

	tags[tagKey(a.prefix, azureBucketTag)] = new(bucket)
	if _, err := a.accounts.Update(a.ctx, a.settings.ResourceGroup, account,
		armstorage.AccountUpdateParameters{Tags: tags}, nil); err != nil {
		return fmt.Errorf("tag storage account %s: %w", account, err)
	}
	return nil
}

// networkRules denies the storage account to every network but the
// configured subnets and IP ranges. Trusted Azure services, such as Azure
// Monitor, still get in.
func (a *AzureObjectClient) networkRules() *armstorage.NetworkRuleSet {
	rules := &armstorage.NetworkRuleSet{
		DefaultAction: new(armstorage.DefaultActionDeny),
		Bypass:        new(armstorage.BypassAzureServices),
	}
	for _, s := range a.settings.Subnets {
		rules.VirtualNetworkRules = append(rules.VirtualNetworkRules, &armstorage.VirtualNetworkRule{
			VirtualNetworkResourceID: new(s), Action: new("Allow"),
		})
	}
	for _, ip := range a.settings.IPRanges {
		rules.IPRules = append(rules.IPRules, &armstorage.IPRule{IPAddressOrRange: new(ip), Action: new("Allow")})
	}
	return rules
}

// setLifecycle expires previous blob versions, as the S3 and GCS buckets
// do. Azure ages a version from when it was written rather than when it was
// replaced, so a version that was current longer than noncurrentDays goes
// at the next run once it's replaced; soft delete still keeps it for
// azureSoftDeleteDays. Uncommitted blocks, Azure's unfinished uploads, are
// discarded by Azure after seven days.
func (a *AzureObjectClient) setLifecycle(account string) error {
	blockBlob := []*string{new("blockBlob")}
	rule := func(name string, days int, prefix ...string) *armstorage.ManagementPolicyRule {
		filters := &armstorage.ManagementPolicyFilter{BlobTypes: blockBlob}
		for _, p := range prefix {
			filters.PrefixMatch = append(filters.PrefixMatch, new(AzureContainer+"/"+p))
		}
		return &armstorage.ManagementPolicyRule{
			Name:    new(name),
			Enabled: new(true),
			Type:    new(armstorage.RuleTypeLifecycle),
			Definition: &armstorage.ManagementPolicyDefinition{
				Filters: filters,
				Actions: &armstorage.ManagementPolicyAction{
					Version: &armstorage.ManagementPolicyVersion{
						Delete: &armstorage.DateAfterCreation{DaysAfterCreationGreaterThan: new(float32(days))},
					},
				},
			},
		}
	}
	_, err := a.policies.CreateOrUpdate(a.ctx, a.settings.ResourceGroup, account, armstorage.ManagementPolicyNameDefault,
		armstorage.ManagementPolicy{Properties: &armstorage.ManagementPolicyProperties{
			Policy: &armstorage.ManagementPolicySchema{Rules: []*armstorage.ManagementPolicyRule{
				rule("expire-noncurrent", noncurrentDays),
				rule("expire-noncurrent-archives", archiveNoncurrentDays, archivePrefix),
			}},
		}}, nil)
	if err != nil {
		return fmt.Errorf("set lifecycle of %s: %w", account, err)
	}
	return nil
}

// DeleteBucket deletes the storage account that stands for bucket, with
// everything in it, and the key the operator created for it. Key Vault
// keeps a deleted key for the vault's soft-delete retention.
func (a *AzureObjectClient) DeleteBucket(bucket string) error {
	account := a.settings.AccountName(bucket)
	if _, err := a.accounts.Delete(a.ctx, a.settings.ResourceGroup, account, nil); err != nil &&
		!azureStatus(err, http.StatusNotFound) {
		return fmt.Errorf("delete storage account %s: %w", account, err)
	}
	if a.kmsKey != "" {
		return nil
	}
	if _, err := a.keys.DeleteKey(a.ctx, account, nil); err != nil && !azureStatus(err, http.StatusNotFound) {
		return fmt.Errorf("delete key %s: %w", account, err)
	}
	return nil
}

// activeKey returns the account key Gitea uses, and the account's tags.
func (a *AzureObjectClient) activeKey() (string, map[string]*string, error) {
	props, err := a.accounts.GetProperties(a.ctx, a.settings.ResourceGroup, a.account, nil)
	if err != nil {
		return "", nil, err
	}
	active := azureKey1
	if t := props.Tags[tagKey(a.prefix, azureActiveKeyTag)]; t != nil && *t == azureKey2 {
		active = azureKey2
	}
	return active, props.Tags, nil
}

func (a *AzureObjectClient) setActiveKey(tags map[string]*string, key string) error {
	merged := make(map[string]*string, len(tags)+1)
	maps.Copy(merged, tags)
	merged[tagKey(a.prefix, azureActiveKeyTag)] = new(key)
	_, err := a.accounts.Update(a.ctx, a.settings.ResourceGroup, a.account,
		armstorage.AccountUpdateParameters{Tags: merged}, nil)
	return err
}

// accountKey returns the value of one of the account's keys.
func (a *AzureObjectClient) accountKey(name string, keys []*armstorage.AccountKey) (string, error) {
	for _, k := range keys {
		if k.KeyName != nil && *k.KeyName == name && k.Value != nil {
			return *k.Value, nil
		}
	}
	return "", fmt.Errorf("storage account %s has no key %s", a.account, name)
}

// Credentials returns the name and value of the account key Gitea uses.
// userName is unused: the key belongs to the account.
func (a *AzureObjectClient) Credentials(_, bucket string) (string, string, error) {
	if a.settings.AccountName(bucket) != a.account {
		return "", "", fmt.Errorf("bucket %s isn't the Gitea's own", bucket)
	}
	active, _, err := a.activeKey()
	if err != nil {
		return "", "", err
	}
	keys, err := a.accounts.ListKeys(a.ctx, a.settings.ResourceGroup, a.account, nil)
	if err != nil {
		return "", "", err
	}
	value, err := a.accountKey(active, keys.Keys)
	return active, value, err
}

// NewKey regenerates the account key Gitea isn't using and makes it the one
// it uses, so the key it replaces, current, keeps working until DeleteKey.
// It goes by current rather than the account's tag, which an earlier NewKey
// whose key never reached Gitea may have moved, so repeating it never
// regenerates the key Gitea has.
func (a *AzureObjectClient) NewKey(_, current string) (string, string, error) {
	active, tags, err := a.activeKey()
	if err != nil {
		return "", "", err
	}
	if current == azureKey1 || current == azureKey2 {
		active = current
	}
	next := azureKey2
	if active == azureKey2 {
		next = azureKey1
	}
	res, err := a.accounts.RegenerateKey(a.ctx, a.settings.ResourceGroup, a.account,
		armstorage.AccountRegenerateKeyParameters{KeyName: new(next)}, nil)
	if err != nil {
		return "", "", err
	}
	value, err := a.accountKey(next, res.Keys)
	if err != nil {
		return "", "", err
	}
	return next, value, a.setActiveKey(tags, next)
}

// DeleteKey regenerates accessID, so its old value stops working. It won't
// touch the key Gitea uses.
func (a *AzureObjectClient) DeleteKey(_, accessID string) error {
	active, _, err := a.activeKey()
	if azureStatus(err, http.StatusNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if accessID == active {
		return fmt.Errorf("key %s of %s is the one Gitea uses", accessID, a.account)
	}
	_, err = a.accounts.RegenerateKey(a.ctx, a.settings.ResourceGroup, a.account,
		armstorage.AccountRegenerateKeyParameters{KeyName: new(accessID)}, nil)
	return err
}

// DeleteUser regenerates both account keys, so neither works any more. It
// tolerates the account being gone.
func (a *AzureObjectClient) DeleteUser(_ string) error {
	for _, k := range []string{azureKey1, azureKey2} {
		_, err := a.accounts.RegenerateKey(a.ctx, a.settings.ResourceGroup, a.account,
			armstorage.AccountRegenerateKeyParameters{KeyName: new(k)}, nil)
		if azureStatus(err, http.StatusNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
	}
	return nil
}
