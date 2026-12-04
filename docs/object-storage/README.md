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

The OpenTofu in `hack/aws` and `hack/gcp` builds test clusters with these
permissions.
