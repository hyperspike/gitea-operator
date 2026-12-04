# Object storage

With `spec.objectStorage` set to a cloud type, the operator creates the
Gitea's bucket, its encryption key and the credentials Gitea uses, rotates
those credentials, and deletes them with the Gitea. To do that, the operator
needs an identity in the cloud with the permissions listed on these pages, and
no more.

| `type`  | Cloud                | Gitea | Forgejo | Gitea authenticates with                       | Backups |
|---------|----------------------|-------|---------|------------------------------------------------|---------|
| `s3`    | [AWS](aws.md)        | yes   | yes     | an IAM user's access key, IRSA or Pod Identity | yes     |
| `gcs`   | [Google Cloud](gcp.md) | yes | yes     | an HMAC key of a service account                | yes     |
| `azure` | [Azure](azure.md)    | yes   | no      | a storage account key                          | yes     |

Whichever cloud you use:

- The operator authenticates with the cloud's workload identity: IRSA or EKS
  Pod Identity, GKE Workload Identity, or AKS workload identity. Static keys
  in the operator's environment work too, but aren't recommended.
- Keys Gitea uses live in the `<name>-object` Secret and are replaced every
  week. The replaced key keeps working for a day, while Gitea's pod rolls
  onto the new one.
- Each bucket is encrypted with a customer-managed key that the operator
  creates, unless you set `spec.objectStorage.kmsKey`. Buckets keep object
  versions for 30 days (repository archives for 1), and block public access.
- Deleting the Gitea deletes its bucket, with everything in it, and schedules
  the key the operator created for deletion. Backup buckets are kept.
- What the operator creates is named and tagged `forge-operator-*`. Storage
  created before the project was renamed from gitea-operator keeps its
  `gitea-operator-*` names; see
  [Upgrading from gitea-operator](../gitea/upgrading.md#object-storage-created-before-the-rename).

## Setting up the operator's identity

Each cloud's page gives the operator's least-privilege role or policy, and
three ways to create it and bind it to the operator's ServiceAccount:

| | AWS | Google Cloud | Azure |
|---|---|---|---|
| Terraform or OpenTofu module | [`terraform/aws`](../../terraform/aws) | [`terraform/gcp`](../../terraform/gcp) | [`terraform/azure`](../../terraform/azure) |
| The chart, through a cloud controller in the cluster | [ACK](aws.md#with-the-chart-and-ack) | [Config Connector](gcp.md#with-the-chart-and-config-connector) | [Azure Service Operator](azure.md#with-the-chart-and-azure-service-operator) |
| By hand | [policies](aws.md#the-operators-policy) | [custom role](gcp.md#the-operators-role) | [custom role](azure.md#the-operators-role) |

The modules output `helm_values` for the chart, and the chart's `cloud.*`
values set the operator's flags along with the identity, so either way the
operator is configured to match. The roles and policies live once, in
`terraform/<cloud>/policies`, and the docs, modules and chart all use them.

What keeps the operator's reach small:

- **Its own names.** On AWS every user, role, policy, bucket and key alias
  the operator touches is `forge-operator-*` (or the legacy
  `gitea-operator-*`), and its policy names nothing else. Name the
  operator's own role outside that prefix.
- **A permissions boundary (AWS).** With `--aws-permissions-boundary`, the
  operator can only create IAM users and roles under a boundary that allows
  object access to its own buckets, so it can't grant more than that.
- **Scoped assignments (Azure).** The custom role is assigned on the
  storage resource group, the encryption identity and the allowed subnets,
  not the subscription.
- **Its own project or resource group.** GCP's role and Azure's resource
  group assignment reach every bucket or storage account there, so give
  Gitea's storage one of its own.

The OpenTofu in `hack/aws` and `hack/gcp`, which builds test clusters, uses
the modules.
