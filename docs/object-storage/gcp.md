# Object storage on Google Cloud (GCS)

```yaml
spec:
  objectStorage:
    type: gcs
    region: europe-west1   # the bucket's location; defaults to the US multi-region
```

The operator runs on GKE (or GCE) and reads the project from the metadata
server. For each Gitea it creates:

- a Cloud Storage bucket with uniform bucket-level access, public access
  prevention and versioning, encrypted with a Cloud KMS key;
- a key in the `forge-operator` key ring in the bucket's location, rotated
  every 90 days, unless `kmsKey` is set, and grants the project's Cloud
  Storage service agent `roles/cloudkms.cryptoKeyEncrypterDecrypter` on it;
- a service account `forge-operator-<name>-<namespace>` (shortened with a
  hash past 30 characters) with `roles/storage.objectUser` on the bucket only,
  and an HMAC key for it that rotates weekly;
- with `spec.backup`, a backup bucket the service account may write to but
  not delete from.

Deleting the Gitea destroys the versions of the key the operator created;
Cloud KMS keeps destroyed versions recoverable for its scheduled-destruction
period.

## Setting up

The operator authenticates through GKE Workload Identity Federation: its
Kubernetes ServiceAccount is the principal, with no Google service account
to impersonate and nothing to annotate. Its principal is:

```
principal://iam.googleapis.com/projects/PROJECT_NUMBER/locations/global/workloadIdentityPools/PROJECT_ID.svc.id.goog/subject/ns/NAMESPACE/sa/forge-operator-controller-manager
```

Grant it the [custom role below](#the-operators-role) on the project, one of
three ways.

### With Terraform

```hcl
module "forge_operator" {
  # Pin ref to the release of the operator you install.
  source = "github.com/hyperspike/forge-operator//terraform/gcp?ref=main"

  project_id = "my-project"
}
```

It enables the Cloud Storage, Cloud KMS and IAM APIs, creates the role and
binds it to the principal; set `namespace` and `service_account` if you
install the chart under another name.

### With the chart and Config Connector

With [Config Connector](https://cloud.google.com/config-connector/docs/overview)
running in the cluster, the chart creates an `IAMCustomRole` and an
`IAMPolicyMember` for the operator:

```yaml
# values.yaml
cloud:
  gcp:
    configConnector:
      enabled: true
      projectID: my-project
      projectNumber: "123456789012"   # quoted
      # namespace: config-connector    # where Config Connector watches; the release's by default
```

Config Connector's own service account needs `roles/iam.roleAdmin` and
`roles/resourcemanager.projectIamAdmin` (or the narrower permissions in
them) to create these.

### By hand

```sh
gcloud iam roles create forgeOperator --project PROJECT_ID --file terraform/gcp/policies/role.yaml
gcloud projects add-iam-policy-binding PROJECT_ID \
  --role projects/PROJECT_ID/roles/forgeOperator \
  --member "principal://iam.googleapis.com/projects/PROJECT_NUMBER/locations/global/workloadIdentityPools/PROJECT_ID.svc.id.goog/subject/ns/NAMESPACE/sa/forge-operator-controller-manager"
```

## The operator's role

[`terraform/gcp/policies/role.yaml`](../../terraform/gcp/policies/role.yaml):

```yaml
# The forge-operator's custom role. docs/object-storage/gcp.md shows it, the
# Terraform module in terraform/gcp creates it, and the chart's Config
# Connector resources render it.
title: Forge Operator
description: Creates, rotates the HMAC keys of and deletes Gitea's buckets, keys and service accounts.
stage: GA
includedPermissions:
# Buckets, and the objects in them when a bucket or backup is deleted.
- storage.buckets.create
- storage.buckets.delete
- storage.buckets.get
- storage.buckets.list
- storage.buckets.getIamPolicy
- storage.buckets.setIamPolicy
- storage.objects.list
- storage.objects.delete
# Gitea's HMAC keys.
- storage.hmacKeys.create
- storage.hmacKeys.delete
- storage.hmacKeys.get
- storage.hmacKeys.list
- storage.hmacKeys.update
# Reading the Cloud Storage service agent, to grant it the bucket's key.
- resourcemanager.projects.get
# Gitea's service accounts.
- iam.serviceAccounts.create
- iam.serviceAccounts.delete
- iam.serviceAccounts.list
# Bucket keys.
- cloudkms.keyRings.create
- cloudkms.cryptoKeys.create
- cloudkms.cryptoKeys.getIamPolicy
- cloudkms.cryptoKeys.setIamPolicy
- cloudkms.cryptoKeyVersions.list
- cloudkms.cryptoKeyVersions.destroy
```

Predefined roles cover the same ground more broadly:
`roles/storage.admin`, `roles/storage.hmacKeyAdmin` (Storage Admin has no
HMAC key permissions), `roles/iam.serviceAccountCreator`,
`roles/iam.serviceAccountDeleter`, `roles/cloudkms.admin` and
`roles/browser` (for `resourcemanager.projects.get`). Avoid `roles/editor`
and `roles/owner`.

Bucket permissions in the role apply to every bucket in the project, and
`cloudkms.cryptoKeys.setIamPolicy` to every key. To keep the operator away
from other buckets and keys, give Gitea's storage a project of its own.

A `kmsKey` you supply must grant the project's Cloud Storage service agent
(`service-PROJECT_NUMBER@gs-project-accounts.iam.gserviceaccount.com`)
`roles/cloudkms.cryptoKeyEncrypterDecrypter`; the operator doesn't change its
policy.
