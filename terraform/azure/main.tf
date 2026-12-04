data "azurerm_client_config" "current" {}
data "azurerm_subscription" "current" {}

locals {
  role           = jsondecode(file("${path.module}/policies/role.json"))
  resource_group = var.create_resource_group ? azurerm_resource_group.storage[0] : data.azurerm_resource_group.storage[0]
  vault          = var.key_vault_name != ""
}

resource "azurerm_resource_group" "storage" {
  count    = var.create_resource_group ? 1 : 0
  name     = var.resource_group_name
  location = var.location
  tags     = var.tags
}

data "azurerm_resource_group" "storage" {
  count = var.create_resource_group ? 0 : 1
  name  = var.resource_group_name
}

# Customer-managed keys for Storage need Azure RBAC and purge protection.
resource "azurerm_key_vault" "keys" {
  count                      = local.vault ? 1 : 0
  name                       = var.key_vault_name
  location                   = var.location
  resource_group_name        = local.resource_group.name
  tenant_id                  = data.azurerm_client_config.current.tenant_id
  sku_name                   = "standard"
  rbac_authorization_enabled = true
  purge_protection_enabled   = true
  soft_delete_retention_days = 90
  tags                       = var.tags
}

# Every storage account reaches its key through this identity; the operator
# assigns it to accounts, never roles to it.
resource "azurerm_user_assigned_identity" "encryption" {
  name                = "${var.name}-encryption"
  location            = var.location
  resource_group_name = local.resource_group.name
  tags                = var.tags
}

resource "azurerm_role_assignment" "encryption" {
  count                = local.vault ? 1 : 0
  scope                = azurerm_key_vault.keys[0].id
  role_definition_name = "Key Vault Crypto Service Encryption User"
  principal_id         = azurerm_user_assigned_identity.encryption.principal_id
  principal_type       = "ServicePrincipal"
}

resource "azurerm_user_assigned_identity" "operator" {
  name                = var.name
  location            = var.location
  resource_group_name = local.resource_group.name
  tags                = var.tags
}

resource "azurerm_federated_identity_credential" "operator" {
  name                      = var.name
  user_assigned_identity_id = azurerm_user_assigned_identity.operator.id
  issuer                    = var.oidc_issuer_url
  subject                   = "system:serviceaccount:${var.namespace}:${var.service_account}"
  audience                  = ["api://AzureADTokenExchange"]
}

resource "azurerm_role_definition" "operator" {
  name              = var.role_name
  scope             = data.azurerm_subscription.current.id
  description       = local.role.Description
  assignable_scopes = [data.azurerm_subscription.current.id]
  permissions {
    actions          = local.role.Actions
    not_actions      = local.role.NotActions
    data_actions     = local.role.DataActions
    not_data_actions = local.role.NotDataActions
  }
}

# The custom role is assigned only where each of its actions applies: the
# resource group for storage accounts, the encryption identity for
# assign/action, and the subnets for joinViaServiceEndpoint/action.
resource "azurerm_role_assignment" "operator" {
  for_each = merge(
    { resource_group = local.resource_group.id, encryption = azurerm_user_assigned_identity.encryption.id },
    { for i, id in var.subnet_ids : "subnet-${i}" => id },
  )
  scope              = each.value
  role_definition_id = azurerm_role_definition.operator.role_definition_resource_id
  principal_id       = azurerm_user_assigned_identity.operator.principal_id
  principal_type     = "ServicePrincipal"
}

resource "azurerm_role_assignment" "operator_keys" {
  count                = local.vault ? 1 : 0
  scope                = azurerm_key_vault.keys[0].id
  role_definition_name = "Key Vault Crypto Officer"
  principal_id         = azurerm_user_assigned_identity.operator.principal_id
  principal_type       = "ServicePrincipal"
}
