variable "location" {
  description = "Region of the resource group, Key Vault and identities."
  type        = string
}

variable "resource_group_name" {
  description = "Resource group the operator creates storage accounts in. The module creates it unless create_resource_group is false."
  type        = string
  default     = "forge-operator-storage"
}

variable "create_resource_group" {
  description = "Create resource_group_name, rather than use an existing one."
  type        = bool
  default     = true
}

variable "key_vault_name" {
  description = "Name of the Key Vault the operator creates bucket keys in: 3 to 24 characters, unique across Azure. Empty leaves the vault out, for when every Gitea sets spec.objectStorage.kmsKey."
  type        = string
}

variable "oidc_issuer_url" {
  description = "The AKS cluster's OIDC issuer (oidc_issuer_url of azurerm_kubernetes_cluster), which needs workload identity enabled."
  type        = string
}

variable "subnet_ids" {
  description = "Subnets that may reach the storage accounts: Gitea's nodes, and the operator's with backups. Each needs the Microsoft.Storage service endpoint, which this module doesn't manage."
  type        = list(string)
  default     = []
}

variable "ip_ranges" {
  description = "Public addresses or CIDRs that may reach the storage accounts, such as the cluster's egress, as well as subnet_ids."
  type        = list(string)
  default     = []
}

variable "namespace" {
  description = "Namespace the operator is installed in."
  type        = string
  default     = "forge-operator-system"
}

variable "service_account" {
  description = "The operator's ServiceAccount. The chart names it <release>-controller-manager, or the fullnameOverride."
  type        = string
  default     = "forge-operator-controller-manager"
}

variable "name" {
  description = "Name of the operator's managed identity; the encryption identity is <name>-encryption."
  type        = string
  default     = "forge-operator"
}

variable "role_name" {
  description = "Name of the operator's custom role. Role names are unique in the tenant, so give a second installation its own."
  type        = string
  default     = "Forge Operator"
}

variable "tags" {
  description = "Tags for what the module creates."
  type        = map(string)
  default     = {}
}
