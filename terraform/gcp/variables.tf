variable "project_id" {
  description = "The project Gitea's buckets, keys and service accounts are created in, and whose GKE cluster runs the operator with Workload Identity Federation."
  type        = string
}

variable "role_id" {
  description = "ID of the operator's custom role."
  type        = string
  default     = "forgeOperator"
}

variable "namespace" {
  description = "Namespace the operator is installed in."
  type        = string
  default     = "forge-operator-system"
}

variable "service_account" {
  description = "The operator's Kubernetes ServiceAccount. The chart names it <release>-controller-manager, or the fullnameOverride."
  type        = string
  default     = "forge-operator-controller-manager"
}

variable "enable_services" {
  description = "Enable the Cloud Storage, Cloud KMS and IAM APIs the operator calls."
  type        = bool
  default     = true
}
