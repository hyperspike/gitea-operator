data "aws_partition" "current" {}
data "aws_caller_identity" "current" {}
data "aws_region" "current" {}

locals {
  partition    = data.aws_partition.current.partition
  account_id   = data.aws_caller_identity.current.account_id
  boundary_arn = "arn:${local.partition}:iam::${local.account_id}:policy/${var.boundary_name}"
  eks_region   = coalesce(var.cluster_region, data.aws_region.current.region)
  pod_identity = var.cluster_name != ""

  # policies/ is what docs/object-storage/aws.md shows and the chart's ACK
  # resources render; TestAWSOperatorPolicy checks it against every AWS call
  # the operator makes.
  vars = {
    partition    = local.partition
    account_id   = local.account_id
    boundary_arn = local.boundary_arn
    eks_region   = local.eks_region
    cluster_name = var.cluster_name
  }
  operator_policy = jsondecode(templatefile("${path.module}/policies/operator.json", local.vars))
  # Without a cluster there is no Pod Identity to give Gitea.
  operator_statements = [
    for s in local.operator_policy.Statement : s
    if local.pod_identity || !startswith(s.Sid, "PodIdentity")
  ]
}

check "identity" {
  assert {
    condition     = var.identity != "pod_identity" || var.cluster_name != ""
    error_message = "identity = pod_identity needs cluster_name."
  }
  assert {
    condition     = var.identity != "irsa" || var.oidc_provider_arn != ""
    error_message = "identity = irsa needs oidc_provider_arn."
  }
}

resource "aws_iam_policy" "boundary" {
  name        = var.boundary_name
  description = "Permissions boundary of the IAM users and roles forge-operator creates for Gitea: their buckets and keys, nothing else."
  policy      = templatefile("${path.module}/policies/boundary.json", local.vars)
  tags        = var.tags
}

resource "aws_iam_policy" "operator" {
  name        = var.name
  description = "forge-operator: creates, rotates and deletes Gitea's buckets, keys and IAM users or roles."
  policy = jsonencode({
    Version   = local.operator_policy.Version
    Statement = local.operator_statements
  })
  tags = var.tags
}

data "aws_iam_policy_document" "trust" {
  dynamic "statement" {
    for_each = var.identity == "pod_identity" ? [1] : []
    content {
      actions = ["sts:AssumeRole", "sts:TagSession"]
      principals {
        type        = "Service"
        identifiers = ["pods.eks.amazonaws.com"]
      }
      condition {
        test     = "StringEquals"
        variable = "aws:SourceAccount"
        values   = [local.account_id]
      }
      condition {
        test     = "ArnEquals"
        variable = "aws:SourceArn"
        values   = ["arn:${local.partition}:eks:${local.eks_region}:${local.account_id}:cluster/${var.cluster_name}"]
      }
    }
  }
  dynamic "statement" {
    for_each = var.identity == "irsa" ? [1] : []
    content {
      actions = ["sts:AssumeRoleWithWebIdentity"]
      principals {
        type        = "Federated"
        identifiers = [var.oidc_provider_arn]
      }
      condition {
        test     = "StringEquals"
        variable = "${local.issuer}:sub"
        values   = ["system:serviceaccount:${var.namespace}:${var.service_account}"]
      }
      condition {
        test     = "StringEquals"
        variable = "${local.issuer}:aud"
        values   = ["sts.amazonaws.com"]
      }
    }
  }
}

locals {
  # The issuer's host and path, which IRSA's condition keys begin with.
  issuer = element(split(":oidc-provider/", var.oidc_provider_arn), 1)
}

resource "aws_iam_role" "operator" {
  name                 = var.name
  description          = "forge-operator's controller manager, ${var.namespace}/${var.service_account}."
  assume_role_policy   = data.aws_iam_policy_document.trust.json
  permissions_boundary = var.role_permissions_boundary
  tags                 = var.tags
}

resource "aws_iam_role_policy_attachment" "operator" {
  role       = aws_iam_role.operator.name
  policy_arn = aws_iam_policy.operator.arn
}

resource "aws_eks_pod_identity_association" "operator" {
  count           = var.identity == "pod_identity" ? 1 : 0
  cluster_name    = var.cluster_name
  namespace       = var.namespace
  service_account = var.service_account
  role_arn        = aws_iam_role.operator.arn
  tags            = var.tags
}
