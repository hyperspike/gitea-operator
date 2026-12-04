output "role_arn" {
  description = "The operator's IAM role."
  value       = aws_iam_role.operator.arn
}

output "policy_arn" {
  description = "The operator's policy."
  value       = aws_iam_policy.operator.arn
}

output "boundary_arn" {
  description = "The permissions boundary to pass as --aws-permissions-boundary."
  value       = aws_iam_policy.boundary.arn
}

output "helm_values" {
  description = "Values for the forge-operator chart that use this identity. Pass yamlencode(...) of it to helm_release, or merge it into your own."
  value = {
    manager = {
      args = concat(
        ["--aws-permissions-boundary=${aws_iam_policy.boundary.arn}"],
        var.cluster_name != "" ? ["--eks-cluster-name=${var.cluster_name}", "--eks-cluster-region=${local.eks_region}"] : [],
      )
    }
    serviceAccount = {
      annotations = var.identity == "irsa" ? { "eks.amazonaws.com/role-arn" = aws_iam_role.operator.arn } : {}
    }
  }
}
