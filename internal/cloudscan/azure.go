package cloudscan

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/arm"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/cloud"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/security/keyvault/azkeys"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/container"

	hclient "hyperspike.io/gitea-operator/internal/client"
)

const (
	azureProvider = "registry.terraform.io/hashicorp/azurerm"

	// SubscriptionID, ResourceGroup, KeyVault, EncryptionIdentity and Subnet
	// are the Azure settings the recorded resources are created with.
	SubscriptionID     = "00000000-0000-0000-0000-00000000c10d"
	ResourceGroup      = "cloudscan"
	KeyVault           = "/subscriptions/" + SubscriptionID + "/resourceGroups/" + ResourceGroup + "/providers/Microsoft.KeyVault/vaults/cloudscan"
	EncryptionIdentity = "/subscriptions/" + SubscriptionID + "/resourceGroups/" + ResourceGroup +
		"/providers/Microsoft.ManagedIdentity/userAssignedIdentities/cloudscan"
	Subnet = "/subscriptions/" + SubscriptionID + "/resourceGroups/" + ResourceGroup +
		"/providers/Microsoft.Network/virtualNetworks/cloudscan/subnets/nodes"

	attrID               = "id"
	attrTags             = "tags"
	attrStorageAccountID = "storage_account_id"

	// azureActiveKeyTag is the account tag the client keeps the name of the
	// key Gitea uses in.
	azureActiveKeyTag = "gitea-operator/active-key"
)

// AzureAccountName is the storage account the client makes for bucket
// with the recorder's Azure settings.
func AzureAccountName(bucket string) string {
	return hclient.AzureSettings{SubscriptionID: SubscriptionID, ResourceGroup: ResourceGroup}.AccountName(bucket)
}

// azureToken is the credential the Azure clients present to the fakes.
type azureToken struct{}

func (azureToken) GetToken(context.Context, policy.TokenRequestOptions) (azcore.AccessToken, error) {
	return azcore.AccessToken{Token: "cloudscan", ExpiresOn: time.Now().Add(time.Hour)}, nil
}

// azureClient builds the Azure object client against the fake Resource
// Manager and Key Vault.
func (r *Recorder) azureClient(ctx context.Context, opts *hclient.ObjectOpts) (hclient.ObjectClient, error) {
	base := policy.ClientOptions{
		InsecureAllowCredentialWithHTTP: true,
		Retry:                           policy.RetryOptions{MaxRetries: -1},
	}
	// Key Vault's challenge policy sends a token only over TLS.
	kv := base
	kv.Transport = r.azureKV.Client()
	armOpts := &arm.ClientOptions{ClientOptions: base, DisableRPRegistration: true}
	armOpts.Cloud = cloud.Configuration{
		ActiveDirectoryAuthorityHost: r.azureARM.URL,
		Services: map[cloud.ServiceName]cloud.ServiceConfiguration{
			cloud.ResourceManager: {Endpoint: r.azureARM.URL, Audience: "https://management.azure.com"},
		},
	}
	return hclient.NewAzureObjectClient(ctx, hclient.AzureSettings{
		SubscriptionID:     SubscriptionID,
		ResourceGroup:      ResourceGroup,
		KeyVault:           KeyVault,
		EncryptionIdentity: EncryptionIdentity,
		Subnets:            []string{Subnet},
		Credential:         azureToken{},
		ARM:                armOpts,
		KeyVaultURL:        r.azureKV.URL + "/",
		BlobURL:            func(account string) string { return r.azureBlob.URL + "/" + account + "/" },
		Blob:               &container.ClientOptions{ClientOptions: base},
		KeyVaultOptions:    &azkeys.ClientOptions{ClientOptions: kv, DisableChallengeResourceVerification: true},
	}, opts)
}

// azureAccount is the subset of a storage account create request the plan
// carries.
type azureAccount struct {
	Kind     string `json:"kind"`
	Location string `json:"location"`
	SKU      struct {
		Name string `json:"name"`
	} `json:"sku"`
	Identity struct {
		Type                   string         `json:"type"`
		UserAssignedIdentities map[string]any `json:"userAssignedIdentities"`
	} `json:"identity"`
	Tags       map[string]string `json:"tags"`
	Properties struct {
		AccessTier                   string `json:"accessTier"`
		AllowBlobPublicAccess        *bool  `json:"allowBlobPublicAccess"`
		AllowCrossTenantReplication  *bool  `json:"allowCrossTenantReplication"`
		AllowSharedKeyAccess         *bool  `json:"allowSharedKeyAccess"`
		DefaultToOAuthAuthentication *bool  `json:"defaultToOAuthAuthentication"`
		SupportsHTTPSTrafficOnly     *bool  `json:"supportsHttpsTrafficOnly"`
		IsLocalUserEnabled           *bool  `json:"isLocalUserEnabled"`
		IsSftpEnabled                *bool  `json:"isSftpEnabled"`
		MinimumTLSVersion            string `json:"minimumTlsVersion"`
		PublicNetworkAccess          string `json:"publicNetworkAccess"`
		AllowedCopyScope             string `json:"allowedCopyScope"`
		NetworkAcls                  *struct {
			Bypass        string `json:"bypass"`
			DefaultAction string `json:"defaultAction"`
			IPRules       []struct {
				Value string `json:"value"`
			} `json:"ipRules"`
			VirtualNetworkRules []struct {
				ID string `json:"id"`
			} `json:"virtualNetworkRules"`
		} `json:"networkAcls"`
		KeyPolicy *struct {
			KeyExpirationPeriodInDays int `json:"keyExpirationPeriodInDays"`
		} `json:"keyPolicy"`
		Encryption *struct {
			KeySource          string `json:"keySource"`
			KeyVaultProperties *struct {
				KeyName     string `json:"keyname"`
				KeyVaultURI string `json:"keyvaulturi"`
				KeyVersion  string `json:"keyversion"`
			} `json:"keyvaultproperties"`
			Identity *struct {
				UserAssignedIdentity string `json:"userAssignedIdentity"`
			} `json:"identity"`
			RequireInfrastructureEncryption *bool `json:"requireInfrastructureEncryption"`
		} `json:"encryption"`
	} `json:"properties"`
}

// azureAccountState is what the fake keeps of an account between calls.
type azureAccountState struct {
	res  *resource
	tags map[string]string
	keys map[string]int
	// issued are the keys the operator has been handed and may be using;
	// regenerating one revokes it, which the delete path is checked for.
	issued map[string]bool
}

func boolOr(b *bool, def bool) bool {
	if b == nil {
		return def
	}
	return *b
}

// serveAzureARM answers the Storage resource provider of Azure Resource
// Manager.
func (r *Recorder) serveAzureARM(w http.ResponseWriter, req *http.Request, body []byte) error {
	prefix := "/subscriptions/" + SubscriptionID + "/resourceGroups/" + ResourceGroup + "/providers/Microsoft.Storage/storageAccounts"
	if !strings.HasPrefix(req.URL.Path, prefix) {
		return errUnmapped{call: "azure " + req.Method + " " + req.URL.Path}
	}
	parts := strings.Split(strings.Trim(strings.TrimPrefix(req.URL.Path, prefix), "/"), "/")
	if parts[0] == "" {
		if req.Method != http.MethodGet {
			return errUnmapped{call: "azure " + req.Method + " storageAccounts"}
		}
		var list []any
		for name, a := range r.azureAccounts {
			list = append(list, r.azureAccountJSON(name, a))
		}
		return writeJSON(w, map[string]any{"value": list})
	}
	name := parts[0]
	acct := r.azureAccounts[name]
	switch {
	case len(parts) == 1 && req.Method == http.MethodPut:
		return r.createAzureAccount(w, name, body)
	case acct == nil && req.Method == http.MethodDelete:
		w.WriteHeader(http.StatusNoContent)
		return nil
	case acct == nil:
		return azureError(w, http.StatusNotFound, "ResourceNotFound", name)
	case len(parts) == 1:
		return r.serveAzureAccount(w, req, body, name, acct)
	}
	return r.serveAzureAccountPart(w, req, body, name, acct, parts[1:])
}

// serveAzureAccount answers calls on a storage account that exists.
func (r *Recorder) serveAzureAccount(w http.ResponseWriter, req *http.Request, body []byte,
	name string, acct *azureAccountState) error {
	switch req.Method {
	case http.MethodGet:
		return writeJSON(w, r.azureAccountJSON(name, acct))
	case http.MethodPatch:
		var update struct {
			Tags map[string]string `json:"tags"`
		}
		if err := json.Unmarshal(body, &update); err != nil {
			return err
		}
		acct.tags = update.Tags
		acct.res.values[attrTags] = update.Tags
		acct.issued[update.Tags[azureActiveKeyTag]] = true
		return writeJSON(w, r.azureAccountJSON(name, acct))
	case http.MethodDelete:
		delete(r.azureAccounts, name)
		r.deleted = append(r.deleted, "storage-account "+name)
		w.WriteHeader(http.StatusOK)
		return nil
	}
	return errUnmapped{call: "azure " + req.Method + " storageAccounts/" + name}
}

// serveAzureAccountPart answers calls on what is inside a storage account:
// its keys, blob service, lifecycle policy and containers.
func (r *Recorder) serveAzureAccountPart(w http.ResponseWriter, req *http.Request, body []byte,
	name string, acct *azureAccountState, parts []string) error {
	put := req.Method == http.MethodPut
	switch {
	case len(parts) == 1 && parts[0] == "listKeys":
		acct.issued[acct.tags[azureActiveKeyTag]] = true
		return writeJSON(w, r.azureKeys(acct))
	case len(parts) == 1 && parts[0] == "regenerateKey":
		return r.regenerateAzureKey(w, name, acct, body)
	case len(parts) == 2 && parts[0] == "blobServices" && put:
		return r.setAzureBlobService(w, acct, body)
	case len(parts) == 2 && parts[0] == "managementPolicies" && put:
		return r.createAzureLifecycle(w, name, acct, body)
	case len(parts) == 4 && parts[2] == "containers" && put:
		return r.createAzureContainer(w, name, acct, parts[3], body)
	}
	return errUnmapped{call: "azure " + req.Method + " " + strings.Join(parts, "/")}
}

// regenerateAzureKey gives one of the account's keys a new value. The
// replaced value is noted as deleted when the operator had been handed it.
func (r *Recorder) regenerateAzureKey(w http.ResponseWriter, name string, acct *azureAccountState, body []byte) error {
	var regen struct {
		KeyName string `json:"keyName"`
	}
	if err := json.Unmarshal(body, &regen); err != nil {
		return err
	}
	if _, ok := acct.keys[regen.KeyName]; !ok {
		return fmt.Errorf("azure regenerateKey: no key %q", regen.KeyName)
	}
	r.keyCount++
	acct.keys[regen.KeyName] = r.keyCount
	if acct.issued[regen.KeyName] {
		acct.issued[regen.KeyName] = false
		r.deleted = append(r.deleted, "storage-account-key "+name+" "+regen.KeyName)
	}
	return writeJSON(w, r.azureKeys(acct))
}

func (r *Recorder) createAzureContainer(w http.ResponseWriter, name string, acct *azureAccountState,
	containerName string, body []byte) error {
	var c struct {
		Properties struct {
			PublicAccess string `json:"publicAccess"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(body, &c); err != nil {
		return err
	}
	access := "private"
	switch c.Properties.PublicAccess {
	case "Blob":
		access = "blob"
	case "Container":
		access = "container"
	}
	r.plan.add("azurerm_storage_container", azureProvider, name+"_"+containerName, map[string]any{
		attrName:                containerName,
		attrStorageAccountID:    ref{value: name, address: acct.res.address(), attr: attrID},
		"container_access_type": access,
	})
	return writeJSON(w, map[string]any{attrName: containerName})
}

func (r *Recorder) azureAccountJSON(name string, a *azureAccountState) map[string]any {
	return map[string]any{
		attrID: "/subscriptions/" + SubscriptionID + "/resourceGroups/" + ResourceGroup +
			"/providers/Microsoft.Storage/storageAccounts/" + name,
		attrName:     name,
		attrTags:     a.tags,
		"properties": map[string]any{"provisioningState": "Succeeded"},
	}
}

func (r *Recorder) azureKeys(a *azureAccountState) map[string]any {
	keys := make([]any, 0, 2)
	for _, k := range []string{"key1", "key2"} {
		keys = append(keys, map[string]any{
			// Account keys are base64, and sign the backup tokens.
			"keyName": k, "permissions": "FULL",
			"value": base64.StdEncoding.EncodeToString(fmt.Appendf(nil, "%sCLOUDSCAN%d", k, a.keys[k])),
		})
	}
	return map[string]any{"keys": keys}
}

func (r *Recorder) createAzureAccount(w http.ResponseWriter, name string, body []byte) error {
	var a azureAccount
	if err := json.Unmarshal(body, &a); err != nil {
		return err
	}
	if _, ok := r.azureAccounts[name]; ok {
		return writeJSON(w, r.azureAccountJSON(name, r.azureAccounts[name]))
	}
	p := a.Properties
	replication := strings.TrimPrefix(a.SKU.Name, "Standard_")
	tier := "Standard"
	if premium, ok := strings.CutPrefix(a.SKU.Name, "Premium_"); ok {
		tier, replication = "Premium", premium
	}
	ids := make([]any, 0, len(a.Identity.UserAssignedIdentities))
	for id := range a.Identity.UserAssignedIdentities {
		ids = append(ids, id)
	}
	values := map[string]any{
		attrName:                            name,
		"resource_group_name":               ResourceGroup,
		"location":                          a.Location,
		"account_kind":                      a.Kind,
		"account_tier":                      tier,
		"account_replication_type":          replication,
		"access_tier":                       p.AccessTier,
		"min_tls_version":                   p.MinimumTLSVersion,
		"https_traffic_only_enabled":        boolOr(p.SupportsHTTPSTrafficOnly, true),
		"allow_nested_items_to_be_public":   boolOr(p.AllowBlobPublicAccess, true),
		"cross_tenant_replication_enabled":  boolOr(p.AllowCrossTenantReplication, false),
		"shared_access_key_enabled":         boolOr(p.AllowSharedKeyAccess, true),
		"default_to_oauth_authentication":   boolOr(p.DefaultToOAuthAuthentication, false),
		"local_user_enabled":                boolOr(p.IsLocalUserEnabled, true),
		"sftp_enabled":                      boolOr(p.IsSftpEnabled, false),
		"public_network_access_enabled":     p.PublicNetworkAccess != "Disabled",
		"allowed_copy_scope":                p.AllowedCopyScope,
		"infrastructure_encryption_enabled": p.Encryption != nil && boolOr(p.Encryption.RequireInfrastructureEncryption, false),
		attrTags:                            a.Tags,
		"identity":                          []any{map[string]any{attrType: a.Identity.Type, "identity_ids": ids}},
	}
	if n := p.NetworkAcls; n != nil {
		ips, subnets := []any{}, []any{}
		for _, ip := range n.IPRules {
			ips = append(ips, ip.Value)
		}
		for _, s := range n.VirtualNetworkRules {
			subnets = append(subnets, s.ID)
		}
		bypass := []any{}
		for b := range strings.SplitSeq(n.Bypass, ",") {
			if b = strings.TrimSpace(b); b != "" && b != "None" {
				bypass = append(bypass, b)
			}
		}
		values["network_rules"] = []any{map[string]any{
			"default_action":             n.DefaultAction,
			"bypass":                     bypass,
			"ip_rules":                   ips,
			"virtual_network_subnet_ids": subnets,
		}}
	}
	if p.KeyPolicy != nil {
		values["key_policy"] = []any{map[string]any{"key_expiration_period_in_days": p.KeyPolicy.KeyExpirationPeriodInDays}}
	}
	if e := p.Encryption; e != nil && e.KeySource == "Microsoft.Keyvault" && e.KeyVaultProperties != nil {
		kv := e.KeyVaultProperties
		keyID := strings.TrimSuffix(kv.KeyVaultURI, "/") + "/keys/" + kv.KeyName
		if kv.KeyVersion != "" {
			keyID += "/" + kv.KeyVersion
		}
		cmk := map[string]any{"key_vault_key_id": r.link(r.azureVaultKeys, kv.KeyName, keyID, "versionless_id")}
		if e.Identity != nil {
			cmk["user_assigned_identity_id"] = e.Identity.UserAssignedIdentity
		}
		values["customer_managed_key"] = []any{cmk}
	}
	state := &azureAccountState{
		res:    r.plan.add("azurerm_storage_account", azureProvider, name, values),
		tags:   a.Tags,
		keys:   map[string]int{"key1": 0, "key2": 0},
		issued: map[string]bool{},
	}
	for _, k := range []string{"key1", "key2"} {
		r.keyCount++
		state.keys[k] = r.keyCount
	}
	r.azureAccounts[name] = state
	return writeJSON(w, r.azureAccountJSON(name, state))
}

// setAzureBlobService records the blob service properties on the account,
// where Terraform keeps them.
func (r *Recorder) setAzureBlobService(w http.ResponseWriter, a *azureAccountState, body []byte) error {
	var svc struct {
		Properties struct {
			IsVersioningEnabled   bool `json:"isVersioningEnabled"`
			DeleteRetentionPolicy *struct {
				Enabled bool `json:"enabled"`
				Days    int  `json:"days"`
			} `json:"deleteRetentionPolicy"`
			ContainerDeleteRetentionPolicy *struct {
				Enabled bool `json:"enabled"`
				Days    int  `json:"days"`
			} `json:"containerDeleteRetentionPolicy"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(body, &svc); err != nil {
		return err
	}
	blob := map[string]any{"versioning_enabled": svc.Properties.IsVersioningEnabled}
	if d := svc.Properties.DeleteRetentionPolicy; d != nil && d.Enabled {
		blob["delete_retention_policy"] = []any{map[string]any{"days": d.Days}}
	}
	if d := svc.Properties.ContainerDeleteRetentionPolicy; d != nil && d.Enabled {
		blob["container_delete_retention_policy"] = []any{map[string]any{"days": d.Days}}
	}
	a.res.values["blob_properties"] = []any{blob}
	return writeJSON(w, map[string]any{attrName: "default"})
}

func (r *Recorder) createAzureLifecycle(w http.ResponseWriter, name string, a *azureAccountState, body []byte) error {
	var mp struct {
		Properties struct {
			Policy struct {
				Rules []struct {
					Name       string `json:"name"`
					Enabled    bool   `json:"enabled"`
					Definition struct {
						Filters struct {
							BlobTypes   []string `json:"blobTypes"`
							PrefixMatch []string `json:"prefixMatch"`
						} `json:"filters"`
						Actions struct {
							Version *struct {
								Delete *struct {
									Days float64 `json:"daysAfterCreationGreaterThan"`
								} `json:"delete"`
							} `json:"version"`
						} `json:"actions"`
					} `json:"definition"`
				} `json:"rules"`
			} `json:"policy"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(body, &mp); err != nil {
		return err
	}
	rules := make([]any, 0, len(mp.Properties.Policy.Rules))
	for _, rule := range mp.Properties.Policy.Rules {
		actions := map[string]any{}
		if v := rule.Definition.Actions.Version; v != nil && v.Delete != nil {
			actions["version"] = []any{map[string]any{"delete_after_days_since_creation": v.Delete.Days}}
		}
		rules = append(rules, map[string]any{
			attrName:  rule.Name,
			"enabled": rule.Enabled,
			"filters": []any{map[string]any{
				"blob_types": rule.Definition.Filters.BlobTypes, "prefix_match": rule.Definition.Filters.PrefixMatch,
			}},
			"actions": []any{actions},
		})
	}
	r.plan.add("azurerm_storage_management_policy", azureProvider, name, map[string]any{
		attrStorageAccountID: ref{value: name, address: a.res.address(), attr: attrID},
		"rule":               rules,
	})
	return writeJSON(w, map[string]any{attrName: "default"})
}

// serveAzureBlob answers the Blob Storage calls backup access makes: reading
// and setting a container's stored access policies. Policies aren't
// Terraform resources, so they're kept, not recorded.
func (r *Recorder) serveAzureBlob(w http.ResponseWriter, req *http.Request, body []byte) error {
	q := req.URL.Query()
	parts := strings.Split(strings.Trim(req.URL.Path, "/"), "/")
	if len(parts) != 2 || q.Get("restype") != "container" || q.Get("comp") != "acl" {
		return errUnmapped{call: "blob " + req.Method + " " + req.URL.RequestURI()}
	}
	if _, ok := r.azureAccounts[parts[0]]; !ok {
		w.Header().Set("x-ms-error-code", "ContainerNotFound")
		w.WriteHeader(http.StatusNotFound)
		return nil
	}
	switch req.Method {
	case http.MethodGet:
		acl := r.azureACLs[req.URL.Path]
		if acl == "" {
			acl = "<SignedIdentifiers></SignedIdentifiers>"
		}
		w.Header().Set("Content-Type", "application/xml")
		_, err := io.WriteString(w, acl)
		return err
	case http.MethodPut:
		r.azureACLs[req.URL.Path] = string(body)
		w.WriteHeader(http.StatusOK)
		return nil
	}
	return errUnmapped{call: "blob " + req.Method + " " + req.URL.RequestURI()}
}

// AzureAccessPolicies returns the stored access policies on the container of
// the storage account, as Blob Storage returns them.
func (r *Recorder) AzureAccessPolicies(account string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.azureACLs["/"+account+"/"+hclient.AzureContainer]
}

// serveAzureKeyVault answers the Key Vault keys API. Like Key Vault, it
// challenges a request without a token, which is how the client learns
// the scope to ask for.
func (r *Recorder) serveAzureKeyVault(w http.ResponseWriter, req *http.Request, body []byte) error {
	if req.Header.Get("Authorization") == "" {
		w.Header().Set("WWW-Authenticate",
			`Bearer authorization="https://login.microsoftonline.com/cloudscan", resource="https://vault.azure.net"`)
		w.WriteHeader(http.StatusUnauthorized)
		return nil
	}
	parts := strings.Split(strings.Trim(req.URL.Path, "/"), "/")
	if len(parts) == 3 && parts[0] == "deletedkeys" && parts[2] == "recover" && req.Method == http.MethodPost {
		return r.recoverAzureKey(w, parts[1])
	}
	if len(parts) < 2 || parts[0] != "keys" {
		return errUnmapped{call: "keyvault " + req.Method + " " + req.URL.Path}
	}
	name := parts[1]
	keyID := r.azureKV.URL + "/keys/" + name
	switch {
	case len(parts) <= 3 && req.Method == http.MethodGet:
		if _, ok := r.azureVaultKeys[name]; !ok {
			return azureError(w, http.StatusNotFound, "KeyNotFound", name)
		}
		return writeJSON(w, map[string]any{"key": map[string]any{"kid": keyID + "/1"}})
	case len(parts) == 3 && parts[2] == "create" && req.Method == http.MethodPost:
		if _, ok := r.azureDeletedKeys[name]; ok {
			// Purge protection keeps a deleted key's name taken.
			return azureError(w, http.StatusConflict, "Conflict",
				"Key "+name+" is currently in a deleted but recoverable state")
		}
		var k struct {
			Kty        string   `json:"kty"`
			KeySize    int      `json:"key_size"`
			KeyOps     []string `json:"key_ops"`
			Attributes struct {
				Enabled *bool `json:"enabled"`
				Exp     int64 `json:"exp"`
			} `json:"attributes"`
			Tags map[string]string `json:"tags"`
		}
		if err := json.Unmarshal(body, &k); err != nil {
			return err
		}
		values := map[string]any{
			attrName:       name,
			"key_vault_id": KeyVault,
			"key_type":     k.Kty,
			"key_size":     k.KeySize,
			"key_opts":     k.KeyOps,
			attrTags:       k.Tags,
		}
		if k.Attributes.Exp != 0 {
			values["expiration_date"] = time.Unix(k.Attributes.Exp, 0).UTC().Format(time.RFC3339)
		}
		r.azureVaultKeys[name] = r.plan.add("azurerm_key_vault_key", azureProvider, name, values)
		return writeJSON(w, map[string]any{"key": map[string]any{"kid": keyID + "/1", "kty": k.Kty}})
	case len(parts) == 3 && parts[2] == "rotationpolicy" && req.Method == http.MethodPut:
		key, ok := r.azureVaultKeys[name]
		if !ok {
			return fmt.Errorf("keyvault rotation policy for unknown key %s", name)
		}
		var p struct {
			Attributes struct {
				ExpiryTime string `json:"expiryTime"`
			} `json:"attributes"`
			LifetimeActions []struct {
				Trigger struct {
					TimeAfterCreate  string `json:"timeAfterCreate"`
					TimeBeforeExpiry string `json:"timeBeforeExpiry"`
				} `json:"trigger"`
				Action struct {
					Type string `json:"type"`
				} `json:"action"`
			} `json:"lifetimeActions"`
		}
		if err := json.Unmarshal(body, &p); err != nil {
			return err
		}
		rotation := map[string]any{"expire_after": p.Attributes.ExpiryTime}
		for _, a := range p.LifetimeActions {
			if strings.EqualFold(a.Action.Type, "rotate") {
				rotation["automatic"] = []any{map[string]any{
					"time_after_creation": a.Trigger.TimeAfterCreate, "time_before_expiry": a.Trigger.TimeBeforeExpiry,
				}}
			}
		}
		key.values["rotation_policy"] = []any{rotation}
		return writeJSON(w, map[string]any{"id": keyID + "/rotationpolicy"})
	case len(parts) == 2 && req.Method == http.MethodDelete:
		if key, ok := r.azureVaultKeys[name]; ok {
			r.azureDeletedKeys[name] = key
		}
		delete(r.azureVaultKeys, name)
		r.deleted = append(r.deleted, "key-vault-key "+name)
		return writeJSON(w, map[string]any{"key": map[string]any{"kid": keyID}})
	}
	return errUnmapped{call: "keyvault " + req.Method + " " + req.URL.Path}
}

// azureError answers with an Azure error, which the SDKs read the code of.
func azureError(w http.ResponseWriter, status int, code, message string) error {
	w.WriteHeader(status)
	return writeJSON(w, map[string]any{"error": map[string]string{"code": code, "message": message}})
}

// recoverAzureKey brings back a deleted key, as Key Vault does in a vault
// with purge protection.
func (r *Recorder) recoverAzureKey(w http.ResponseWriter, name string) error {
	key, ok := r.azureDeletedKeys[name]
	if !ok {
		return azureError(w, http.StatusNotFound, "KeyNotFound", name)
	}
	delete(r.azureDeletedKeys, name)
	r.azureVaultKeys[name] = key
	return writeJSON(w, map[string]any{"key": map[string]any{"kid": r.azureKV.URL + "/keys/" + name + "/1"}})
}
