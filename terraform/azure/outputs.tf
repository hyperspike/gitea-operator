output "client_id" {
  description = "Client ID of the operator's managed identity."
  value       = azurerm_user_assigned_identity.operator.client_id
}

output "key_vault_id" {
  description = "The Key Vault bucket keys are created in, or null without one."
  value       = local.vault ? azurerm_key_vault.keys[0].id : null
}

output "encryption_identity_id" {
  description = "The identity storage accounts reach their key with."
  value       = azurerm_user_assigned_identity.encryption.id
}

output "helm_values" {
  description = "Values for the forge-operator chart that use this identity. Pass yamlencode(...) of it to helm_release, or merge it into your own."
  value = {
    manager = {
      pod = { labels = { "azure.workload.identity/use" = "true" } }
      args = concat(
        [
          "--azure-subscription-id=${data.azurerm_client_config.current.subscription_id}",
          "--azure-resource-group=${local.resource_group.name}",
          "--azure-encryption-identity=${azurerm_user_assigned_identity.encryption.id}",
        ],
        local.vault ? ["--azure-key-vault=${azurerm_key_vault.keys[0].id}"] : [],
        length(var.subnet_ids) > 0 ? ["--azure-subnets=${join(",", var.subnet_ids)}"] : [],
        length(var.ip_ranges) > 0 ? ["--azure-ip-ranges=${join(",", var.ip_ranges)}"] : [],
      )
    }
    serviceAccount = {
      annotations = { "azure.workload.identity/client-id" = azurerm_user_assigned_identity.operator.client_id }
    }
  }
}
