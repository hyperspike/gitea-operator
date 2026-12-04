# Object storage on Azure (Blob Storage)

```yaml
spec:
  objectStorage:
    type: azure
    region: westeurope   # the storage account's location; required
```

Azure Blob Storage works with Gitea only. Gitea's `azureblob` storage
authenticates with a storage account key, so Gitea gets one, rotated weekly.
Forgejo has no Azure storage, and Azure has no S3 API, so a Forgejo Gitea
can't use `type: azure`.

For each Gitea the operator creates:

- a StorageV2 account (zone-redundant) named `gitea` and a hash of the
  subscription, resource group and bucket name, in the operator's resource
  group, so another cluster with the same Gitea doesn't collide with it.
  Its bucket tag is set once it is fully set up; one left half done is
  finished at the next reconcile. It allows only HTTPS with
  TLS 1.2 or later, takes no anonymous access, local users or SFTP, keeps
  blob versions and soft-deletes blobs and containers for 7 days, and denies
  every network but the operator's `--azure-subnets` and `--azure-ip-ranges`;
- a lifecycle policy that deletes previous blob versions after 30 days, and
  those of repository archives after 1. Azure ages a version from when it
  was written, not when it was replaced;
- a container named `gitea`, which Gitea's data goes in;
- an RSA key in the operator's Key Vault, named after the account, which
  rotates every 90 days and encrypts the account through the encryption
  identity, unless `kmsKey` is set.

Gitea uses one of the account's two keys. Every week the operator
regenerates the other one and switches Gitea to it, then regenerates the old
one a day later; the account's key expiration policy flags a key older
than 8 days. Deleting the Gitea deletes the storage account, with
everything in it, and the key the operator created, which Key Vault keeps
for its soft-delete retention. A Gitea created again with the same name,
namespace and host recovers that key rather than creating a new one.

## Backups and restores

With `spec.backup`, the backup bucket is a storage account of its own, made
like the Gitea's but without a key expiration policy, since its keys aren't
handed out, and kept when the Gitea is deleted. Gitea's account key
can't reach it. Instead, the operator puts a stored access policy named
`backup` on its container, allowing read, create, write and list but not
delete, and keeps a SAS bound to that policy in the `<name>-backup-token`
Secret. anvil writes backups with it. Restoring works the same way: a
`restore-...` policy allows only read and list, and the restore init
container gets its token from the same Secret.

Revoking access deletes the policy, which stops its token working at once.
The operator renews each policy's expiry every 30 days, so tokens never run
out while they're granted. A container holds at most five policies: the
backup one and four restores at a time.

The operator deletes expired backups itself, and sets the policies, with
the backup account's key. Those are data-plane calls to the storage account,
so the operator's nodes must be in one of `--azure-subnets` or
`--azure-ip-ranges` too.

## Setting up

The operator needs a resource group, a Key Vault and an encryption identity
to work in, and an identity of its own with a custom role. Create them one
of three ways:

| | What it creates | |
|---|---|---|
| [Terraform](#with-terraform) | all of it, except the subnets' service endpoints | `terraform/azure`, outside the cluster |
| [The chart, with Azure Service Operator](#with-the-chart-and-azure-service-operator) | the operator's identity, federated credential, role and role assignments | the resource group, vault and encryption identity must exist |
| [The Azure CLI](#with-the-azure-cli) | all of it | |

### With Terraform

```hcl
module "forge_operator" {
  # Pin ref to the release of the operator you install.
  source = "github.com/hyperspike/forge-operator//terraform/azure?ref=main"

  location        = "westeurope"
  key_vault_name  = "gitea-keys-abc123"   # unique across Azure
  oidc_issuer_url = azurerm_kubernetes_cluster.aks.oidc_issuer_url
  subnet_ids      = [azurerm_subnet.nodes.id]
}

resource "helm_release" "forge_operator" {
  name             = "forge-operator"
  namespace        = "forge-operator-system"
  create_namespace = true
  repository       = "oci://ghcr.io/hyperspike/charts"
  chart            = "forge-operator"
  values           = [yamlencode(module.forge_operator.helm_values)]
}
```

`helm_values` carries the operator's flags, the workload identity pod label
and the ServiceAccount's client ID annotation. Enable the `Microsoft.Storage`
service endpoint on the subnets
[as below](#letting-the-cluster-reach-the-storage-accounts); the module
leaves the subnets alone. Its variables are in
[`terraform/azure/variables.tf`](../../terraform/azure/variables.tf).

### With the chart and Azure Service Operator

With [Azure Service Operator v2](https://azure.github.io/azure-service-operator/)
running in the cluster, and the resource group, Key Vault and encryption
identity [made as below](#a-resource-group-key-vault-and-encryption-identity),
the chart creates the operator's identity and its role:

```yaml
# values.yaml
cloud:
  azure:
    serviceOperator:
      enabled: true
      subscriptionID: 00000000-0000-0000-0000-000000000000
      resourceGroup: gitea-storage
      location: westeurope
      oidcIssuer: https://westeurope.oic.prod-aks.azure.com/TENANT/ISSUER/
      keyVaultID: /subscriptions/.../providers/Microsoft.KeyVault/vaults/gitea-keys-abc123
      encryptionIdentityID: /subscriptions/.../userAssignedIdentities/gitea-storage-encryption
      subnets:
      - /subscriptions/.../subnets/nodes
```

It renders a `UserAssignedIdentity` and `FederatedIdentityCredential`, the
custom `RoleDefinition`, and a `RoleAssignment` for each scope, and passes
the operator its flags. Azure Service Operator writes the identity's client
ID to the `<release>-azure-identity` ConfigMap, which the manager reads as
`AZURE_CLIENT_ID`, so its pod starts once the identity exists. Azure Service
Operator's own identity needs to create role definitions and assignments
(`User Access Administrator`, or a role with
`Microsoft.Authorization/roleDefinitions/write` and
`roleAssignments/write`) at those scopes.

### With the Azure CLI

These steps use the Azure CLI; set the variables for your cluster.

```sh
SUB=$(az account show --query id -o tsv)
RG=gitea-storage          # where the operator creates storage accounts
LOCATION=westeurope
AKS_RG=my-aks-rg AKS=my-aks
NS=forge-operator-system  # the operator's namespace
SA=forge-operator-controller-manager
```

#### A resource group, Key Vault and encryption identity

The Key Vault needs Azure RBAC and purge protection, which customer-managed
keys for Storage require. The encryption identity is the user-assigned
managed identity every storage account reaches its key with; the operator
never needs to assign roles.

```sh
az group create -n $RG -l $LOCATION
az keyvault create -n gitea-keys-$RANDOM -g $RG -l $LOCATION \
  --enable-rbac-authorization --enable-purge-protection
VAULT_ID=$(az keyvault list -g $RG --query '[0].id' -o tsv)

az identity create -n gitea-storage-encryption -g $RG
ENC_ID=$(az identity show -n gitea-storage-encryption -g $RG --query id -o tsv)
ENC_PRINCIPAL=$(az identity show -n gitea-storage-encryption -g $RG --query principalId -o tsv)
az role assignment create --assignee-object-id $ENC_PRINCIPAL --assignee-principal-type ServicePrincipal \
  --role "Key Vault Crypto Service Encryption User" --scope $VAULT_ID
```

A `kmsKey` you supply (`https://VAULT.vault.azure.net/keys/NAME`, with a
version to pin one) must be in a vault that grants the encryption identity
the same role.

#### Letting the cluster reach the storage accounts

Storage accounts deny every network by default. Enable the
`Microsoft.Storage` service endpoint on the subnet of the nodes Gitea (and,
with backups, the operator) runs on, and pass that subnet to the operator. A cluster whose traffic leaves through
known public addresses can use `--azure-ip-ranges` as well or instead.

```sh
SUBNET=$(az aks show -g $AKS_RG -n $AKS --query 'agentPoolProfiles[0].vnetSubnetId' -o tsv)
az network vnet subnet update --ids $SUBNET --service-endpoints Microsoft.Storage
```

A cluster on the AKS-managed virtual network has no `vnetSubnetId`; find the
subnet in the node resource group's virtual network instead.

#### The operator's identity

The operator authenticates with `DefaultAzureCredential`, which uses AKS
workload identity when the pod has it. Create an identity for the operator
and federate it with the operator's ServiceAccount:

```sh
az identity create -n forge-operator -g $RG
OP_CLIENT=$(az identity show -n forge-operator -g $RG --query clientId -o tsv)
OP_PRINCIPAL=$(az identity show -n forge-operator -g $RG --query principalId -o tsv)
ISSUER=$(az aks show -g $AKS_RG -n $AKS --query oidcIssuerProfile.issuerUrl -o tsv)
az identity federated-credential create -n forge-operator -g $RG --identity-name forge-operator \
  --issuer $ISSUER --subject system:serviceaccount:$NS:$SA --audiences api://AzureADTokenExchange
```

#### Creating the operator's role

The [custom role below](#the-operators-role) covers the storage accounts.
Create it with the subscription as its assignable scope:

```sh
jq --arg sub "/subscriptions/$SUB" '. + {AssignableScopes: [$sub]}' \
  terraform/azure/policies/role.json > forge-operator-role.json
az role definition create --role-definition @forge-operator-role.json
```

Assign it where each action applies: the resource group for the storage
accounts, the encryption identity for `assign/action`, and the nodes' subnet
for `joinViaServiceEndpoint/action`. Then let the operator manage keys in the
vault:

```sh
for scope in /subscriptions/$SUB/resourceGroups/$RG $ENC_ID $SUBNET; do
  az role assignment create --assignee-object-id $OP_PRINCIPAL --assignee-principal-type ServicePrincipal \
    --role "Forge Operator" --scope $scope
done
az role assignment create --assignee-object-id $OP_PRINCIPAL --assignee-principal-type ServicePrincipal \
  --role "Key Vault Crypto Officer" --scope $VAULT_ID
```

The vault role isn't needed if every Gitea sets `kmsKey`.

#### Installing the operator

Label the pod and annotate the ServiceAccount for workload identity, and pass
the Azure settings as flags (or the environment variables named in
`--help`):

```yaml
# values.yaml for the Helm chart
manager:
  pod:
    labels:
      azure.workload.identity/use: "true"
  args:
  - --azure-subscription-id=SUB
  - --azure-resource-group=gitea-storage
  - --azure-key-vault=VAULT_ID
  - --azure-encryption-identity=ENC_ID
  - --azure-subnets=SUBNET
serviceAccount:
  annotations:
    azure.workload.identity/client-id: OP_CLIENT
```

| Flag | Environment | |
|------|-------------|---|
| `--azure-subscription-id` | `AZURE_SUBSCRIPTION_ID` | the subscription of the resource group |
| `--azure-resource-group` | `AZURE_RESOURCE_GROUP` | where storage accounts are created |
| `--azure-key-vault` | `AZURE_KEY_VAULT_ID` | resource ID of the vault keys are created in |
| `--azure-encryption-identity` | `AZURE_ENCRYPTION_IDENTITY_ID` | resource ID of the encryption identity |
| `--azure-subnets` | `AZURE_SUBNETS` | comma-separated subnet resource IDs allowed in |
| `--azure-ip-ranges` | `AZURE_IP_RANGES` | comma-separated public addresses or CIDRs allowed in |

The operator works with Azure's public cloud: it reaches Resource Manager at
`management.azure.com` and the vault at `VAULT.vault.azure.net`, and gives
Gitea the blob endpoint `https://ACCOUNT.blob.core.windows.net/`.
`spec.objectStorage.endpoint` replaces only that last one; backup accounts
are then reached on its domain too, for the operator's access policies,
anvil's backups and restores.

## The operator's role

[`terraform/azure/policies/role.json`](../../terraform/azure/policies/role.json),
which the Terraform module and the chart create:

```json
{
  "Name": "Forge Operator",
  "Description": "Creates, rotates the keys of and deletes Gitea's storage accounts.",
  "Actions": [
    "Microsoft.Storage/storageAccounts/read",
    "Microsoft.Storage/storageAccounts/write",
    "Microsoft.Storage/storageAccounts/delete",
    "Microsoft.Storage/storageAccounts/listKeys/action",
    "Microsoft.Storage/storageAccounts/regeneratekey/action",
    "Microsoft.Storage/storageAccounts/blobServices/read",
    "Microsoft.Storage/storageAccounts/blobServices/write",
    "Microsoft.Storage/storageAccounts/blobServices/containers/read",
    "Microsoft.Storage/storageAccounts/blobServices/containers/write",
    "Microsoft.Storage/storageAccounts/managementPolicies/read",
    "Microsoft.Storage/storageAccounts/managementPolicies/write",
    "Microsoft.ManagedIdentity/userAssignedIdentities/assign/action",
    "Microsoft.Network/virtualNetworks/subnets/joinViaServiceEndpoint/action"
  ],
  "NotActions": [],
  "DataActions": [],
  "NotDataActions": []
}
```

It has no data actions: the operator reaches blobs only through account keys
and SAS tokens it gets with `listKeys/action`. It is assigned only where each
action applies, so `assign/action` reaches the encryption identity and no
other, and `joinViaServiceEndpoint/action` only the subnets given. Storage
accounts in the resource group are the operator's to change and delete, so
give it a resource group of its own.
