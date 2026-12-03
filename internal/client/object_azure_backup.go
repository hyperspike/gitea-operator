package client

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/blob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/bloberror"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/container"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/sas"
)

const (
	// azureBackupPolicy is the stored access policy that lets Gitea write
	// its backup bucket: read, create, write and list, but not delete.
	azureBackupPolicy  = "backup"
	azureBackupPerms   = "rcwl"
	azureRestorePerms  = "rl"
	azureRestorePrefix = "restore-"
	// azurePolicyLifetime is how long a stored access policy, and so the
	// tokens bound to it, lasts. Granting again extends it; the operator
	// does that well before it runs out (see AzureTokenRenewal).
	azurePolicyLifetime = 365 * 24 * time.Hour
	// AzureTokenRenewal is how often backup and restore grants are made
	// again, extending their policies' expiry.
	AzureTokenRenewal = 30 * 24 * time.Hour
	// azureClockSkew backdates a policy's start, so a token works at once on
	// a storage service whose clock is slightly behind.
	azureClockSkew = 5 * time.Minute
)

var (
	_ BackupAccess = (*AzureObjectClient)(nil)
	_ BackupTokens = (*AzureObjectClient)(nil)
)

// BackupTokens is implemented by clients that hand Gitea a token for a
// backup bucket, rather than granting its identity access: on Azure,
// Gitea's account key opens only its own storage account. A token is bound
// to what GrantBackup or GrantRestore made, so revoking that revokes it.
type BackupTokens interface {
	// BackupToken returns a token for who's access to bucket: what
	// GrantRestore gave with restore, else what GrantBackup gave.
	BackupToken(who Principal, bucket string, restore bool) (string, error)
	// BackupEndpoint is the URL the token is used at.
	BackupEndpoint(bucket string) string
}

// AzureBlobURL is the blob service URL of a storage account. endpoint is
// another account's blob endpoint (spec.objectStorage.endpoint), whose
// scheme and domain it shares; empty means Azure's public cloud.
func AzureBlobURL(account, endpoint string) string {
	if u, err := url.Parse(endpoint); err == nil && u.Scheme != "" {
		if _, domain, ok := strings.Cut(u.Host, "."); ok && domain != "" {
			return u.Scheme + "://" + account + "." + domain + "/"
		}
	}
	return "https://" + account + ".blob.core.windows.net/"
}

// ContainerURL is the URL of the container that holds bucket's data, on
// endpoint's domain as for AzureBlobURL.
func (s AzureSettings) ContainerURL(bucket, endpoint string) string {
	return AzureBlobURL(s.AccountName(bucket), endpoint) + AzureContainer
}

func (a *AzureObjectClient) blobURL(account string) string {
	if a.settings.BlobURL != nil {
		return a.settings.BlobURL(account)
	}
	return AzureBlobURL(account, a.endpoint)
}

func (a *AzureObjectClient) BackupEndpoint(bucket string) string {
	return strings.TrimSuffix(a.blobURL(a.settings.AccountName(bucket)), "/") + "/" + AzureContainer
}

// restorePolicy names the stored access policy that lets who read a backup
// bucket. A container holds at most five policies: the backup one and four
// restores at a time.
func restorePolicy(who Principal) string {
	sum := sha256.Sum256([]byte(who.User + "\x00" + who.Role))
	return azureRestorePrefix + hex.EncodeToString(sum[:])[:16]
}

// sharedKey returns the shared key credential of bucket's storage account.
// The operator never hands this key out: Gitea gets tokens signed with it.
func (a *AzureObjectClient) sharedKey(bucket string) (*container.SharedKeyCredential, error) {
	account := a.settings.AccountName(bucket)
	keys, err := a.accounts.ListKeys(a.ctx, a.settings.ResourceGroup, account, nil)
	if err != nil {
		return nil, err
	}
	for _, k := range keys.Keys {
		if k.KeyName != nil && *k.KeyName == azureKey1 && k.Value != nil {
			return container.NewSharedKeyCredential(account, *k.Value)
		}
	}
	return nil, fmt.Errorf("storage account %s has no key %s", account, azureKey1)
}

// containerClient returns a client for bucket's container, authenticated
// with the account's key.
func (a *AzureObjectClient) containerClient(bucket string) (*container.Client, error) {
	cred, err := a.sharedKey(bucket)
	if err != nil {
		return nil, err
	}
	return container.NewClientWithSharedKeyCredential(a.BackupEndpoint(bucket), cred, a.settings.Blob)
}

// setPolicy adds or replaces the stored access policy id on bucket's
// container, keeping the others.
func (a *AzureObjectClient) setPolicy(bucket, id, perms string) error {
	c, err := a.containerClient(bucket)
	if err != nil {
		return err
	}
	acl, err := a.accessPolicies(c)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	acl = slices.DeleteFunc(acl, func(s *container.SignedIdentifier) bool { return s.ID != nil && *s.ID == id })
	acl = append(acl, &container.SignedIdentifier{
		ID: new(id),
		AccessPolicy: &container.AccessPolicy{
			Start:      new(now.Add(-azureClockSkew).Truncate(time.Second)),
			Expiry:     new(now.Add(azurePolicyLifetime).Truncate(time.Second)),
			Permission: new(perms),
		},
	})
	_, err = c.SetAccessPolicy(a.ctx, &container.SetAccessPolicyOptions{ContainerACL: acl})
	return err
}

// deletePolicy removes the stored access policy id, revoking every token
// bound to it. A bucket that's gone has nothing to revoke.
func (a *AzureObjectClient) deletePolicy(bucket, id string) error {
	c, err := a.containerClient(bucket)
	if azureStatus(err, http.StatusNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	acl, err := a.accessPolicies(c)
	if bloberror.HasCode(err, bloberror.ContainerNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	kept := slices.DeleteFunc(acl, func(s *container.SignedIdentifier) bool { return s.ID != nil && *s.ID == id })
	if len(kept) == len(acl) {
		return nil
	}
	_, err = c.SetAccessPolicy(a.ctx, &container.SetAccessPolicyOptions{ContainerACL: kept})
	return err
}

func (a *AzureObjectClient) accessPolicies(c *container.Client) ([]*container.SignedIdentifier, error) {
	resp, err := c.GetAccessPolicy(a.ctx, nil)
	if err != nil {
		return nil, err
	}
	return resp.SignedIdentifiers, nil
}

// GrantBackup lets the holder of BackupToken write and read bucket, but
// not delete from it. Who holds it is up to the caller: Gitea's account key
// can't reach another account, so who itself is granted nothing.
func (a *AzureObjectClient) GrantBackup(_ Principal, bucket string) error {
	return a.setPolicy(bucket, azureBackupPolicy, azureBackupPerms)
}

func (a *AzureObjectClient) RevokeBackup(_ Principal, bucket string) error {
	return a.deletePolicy(bucket, azureBackupPolicy)
}

// GrantRestore lets the holder of who's restore token list and read
// bucket.
func (a *AzureObjectClient) GrantRestore(who Principal, bucket string) error {
	return a.setPolicy(bucket, restorePolicy(who), azureRestorePerms)
}

func (a *AzureObjectClient) RevokeRestore(who Principal, bucket string) error {
	return a.deletePolicy(bucket, restorePolicy(who))
}

// BackupToken returns a SAS for bucket's container bound to the stored
// access policy GrantBackup or GrantRestore made, which sets what it allows
// and until when.
func (a *AzureObjectClient) BackupToken(who Principal, bucket string, restore bool) (string, error) {
	cred, err := a.sharedKey(bucket)
	if err != nil {
		return "", err
	}
	id := azureBackupPolicy
	if restore {
		id = restorePolicy(who)
	}
	protocol := a.settings.TokenProtocol
	if protocol == "" {
		protocol = sas.ProtocolHTTPS
	}
	q, err := sas.BlobSignatureValues{
		Protocol:      protocol,
		ContainerName: AzureContainer,
		Identifier:    id,
	}.SignWithSharedKey(cred)
	if err != nil {
		return "", err
	}
	return q.Encode(), nil
}

// DeletePrefix deletes the blobs under prefix. Blob versioning keeps them
// recoverable for noncurrentDays.
func (a *AzureObjectClient) DeletePrefix(bucket, prefix string) error {
	c, err := a.containerClient(bucket)
	if azureStatus(err, http.StatusNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	pager := c.NewListBlobsFlatPager(&container.ListBlobsFlatOptions{Prefix: &prefix})
	for pager.More() {
		page, err := pager.NextPage(a.ctx)
		if bloberror.HasCode(err, bloberror.ContainerNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		for _, item := range page.Segment.BlobItems {
			if item.Name == nil {
				continue
			}
			_, err := c.NewBlobClient(*item.Name).Delete(a.ctx, &blob.DeleteOptions{})
			if err != nil && !bloberror.HasCode(err, bloberror.BlobNotFound) {
				return fmt.Errorf("delete %s: %w", *item.Name, err)
			}
		}
	}
	return nil
}
