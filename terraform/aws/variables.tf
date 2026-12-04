variable "name" {
  description = "Name of the operator's IAM role and policy. It must not start with forge-operator- or gitea-operator-, the prefixes of what the operator manages, or the operator could change its own role."
  type        = string
  default     = "forge-operator"
  validation {
    condition     = !startswith(var.name, "forge-operator-") && !startswith(var.name, "gitea-operator-")
    error_message = "The name must not start with forge-operator- or gitea-operator-."
  }
}

variable "boundary_name" {
  description = "Name of the permissions boundary policy the operator sets on the IAM users and roles it creates for Gitea. Like name, it must be outside the operator's prefixes."
  type        = string
  default     = "ForgeOperatorBoundary"
  validation {
    condition     = !startswith(var.boundary_name, "forge-operator-") && !startswith(var.boundary_name, "gitea-operator-")
    error_message = "The boundary_name must not start with forge-operator- or gitea-operator-."
  }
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

variable "identity" {
  description = "How the operator's pod gets the role: pod_identity (EKS Pod Identity, needs the eks-pod-identity-agent add-on) or irsa (IAM roles for service accounts, needs oidc_provider_arn)."
  type        = string
  default     = "pod_identity"
  validation {
    condition     = contains(["pod_identity", "irsa"], var.identity)
    error_message = "The identity must be pod_identity or irsa."
  }
}

variable "cluster_name" {
  description = "The EKS cluster. Needed for identity = pod_identity, and to let the operator give Gitea Pod Identity (spec.objectStorage.credentials: podIdentity). Empty leaves the EKS permissions out."
  type        = string
  default     = ""
}

variable "cluster_region" {
  description = "The EKS cluster's region. Empty means the provider's."
  type        = string
  default     = ""
}

variable "oidc_provider_arn" {
  description = "ARN of the cluster's IAM OIDC provider, for identity = irsa."
  type        = string
  default     = ""
}

variable "role_permissions_boundary" {
  description = "ARN of a permissions boundary for the operator's own role, where an organisation requires one on every role. Unrelated to the boundary the operator sets on what it creates."
  type        = string
  default     = null
}

variable "tags" {
  description = "Tags for the role and policies."
  type        = map(string)
  default     = {}
}
