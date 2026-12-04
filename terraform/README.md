# Terraform modules

Modules that create forge-operator's least-privilege cloud identity, for
object storage on S3, GCS or Azure Blob Storage, and bind it to the
operator's Kubernetes ServiceAccount through the cloud's workload identity.
They work with Terraform and OpenTofu.

| Module | Creates | Guide |
|--------|---------|-------|
| [`aws`](aws) | the operator's policy, the permissions boundary for what it creates, its role, and an EKS Pod Identity association or IRSA trust | [AWS](../docs/object-storage/aws.md) |
| [`gcp`](gcp) | the operator's custom role, bound to its Workload Identity Federation principal | [Google Cloud](../docs/object-storage/gcp.md) |
| [`azure`](azure) | a resource group, Key Vault, encryption identity, the operator's managed identity and federated credential, its custom role and scoped assignments | [Azure](../docs/object-storage/azure.md) |

Each has a `helm_values` output to pass to the chart:

```hcl
module "forge_operator" {
  # Pin ref to the release of the operator you install.
  source       = "github.com/hyperspike/forge-operator//terraform/aws?ref=main"
  cluster_name = "my-eks"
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

The roles and policies are in each module's `policies/` directory. The docs
show them, the chart's ACK, Config Connector and Azure Service Operator
resources render copies (`make helm-chart` refreshes those), and
`TestAWSOperatorPolicy` checks the AWS ones against every call the operator
makes, so change them here.
