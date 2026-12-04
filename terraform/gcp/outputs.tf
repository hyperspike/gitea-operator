output "role" {
  description = "The operator's custom role."
  value       = google_project_iam_custom_role.operator.name
}

output "principal" {
  description = "The operator's Workload Identity Federation principal."
  value       = local.principal
}

output "helm_values" {
  description = "Values for the forge-operator chart. GKE Workload Identity Federation needs no ServiceAccount annotation, so there is nothing to set."
  value       = {}
}
