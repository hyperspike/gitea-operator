# The operator's least-privilege role, through IRSA, from the module users
# install it with. The cluster name also lets Gitea use Pod Identity.
module "forge_operator" {
	source = "../../terraform/aws"

	identity          = "irsa"
	oidc_provider_arn = aws_iam_openid_connect_provider.eks.arn
	cluster_name      = aws_eks_cluster.eks.name
}

output "forge_operator_helm_values" {
	value = module.forge_operator.helm_values
}
