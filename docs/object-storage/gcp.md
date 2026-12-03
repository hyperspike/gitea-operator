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
- a key in the `gitea-operator` key ring in the bucket's location, rotated
  every 90 days, unless `kmsKey` is set, and grants the project's Cloud
  Storage service agent `roles/cloudkms.cryptoKeyEncrypterDecrypter` on it;
- a service account `gitea-operator-<name>-<namespace>` (shortened with a
  hash past 30 characters) with `roles/storage.objectUser` on the bucket only,
  and an HMAC key for it that rotates weekly;
- with `spec.backup`, a backup bucket the service account may write to but
  not delete from.

Deleting the Gitea destroys the versions of the key the operator created;
Cloud KMS keeps destroyed versions recoverable for its scheduled-destruction
period.

## The operator's identity

Bind the operator's Kubernetes ServiceAccount through GKE Workload Identity
Federation. Its principal is:

```
principal://iam.googleapis.com/projects/PROJECT_NUMBER/locations/global/workloadIdentityPools/PROJECT_ID.svc.id.goog/subject/ns/NAMESPACE/sa/gitea-operator-controller-manager
```

## The operator's role

Create a custom role with these permissions and grant it to that principal on
the project:

```yaml
# gitea-operator-role.yaml
title: Gitea Operator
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

```sh
gcloud iam roles create giteaOperator --project PROJECT_ID --file gitea-operator-role.yaml
gcloud projects add-iam-policy-binding PROJECT_ID \
  --role projects/PROJECT_ID/roles/giteaOperator \
  --member "principal://iam.googleapis.com/projects/PROJECT_NUMBER/locations/global/workloadIdentityPools/PROJECT_ID.svc.id.goog/subject/ns/NAMESPACE/sa/gitea-operator-controller-manager"
```

Predefined roles cover the same ground more broadly:
`roles/storage.admin`, `roles/storage.hmacKeyAdmin` (Storage Admin has no
HMAC key permissions), `roles/iam.serviceAccountCreator`,
`roles/iam.serviceAccountDeleter`, `roles/cloudkms.admin` and
`roles/browser` (for `resourcemanager.projects.get`).

A `kmsKey` you supply must grant the project's Cloud Storage service agent
(`service-PROJECT_NUMBER@gs-project-accounts.iam.gserviceaccount.com`)
`roles/cloudkms.cryptoKeyEncrypterDecrypter`; the operator doesn't change its
policy.

`hack/gcp/gitea-operator.tf` grants roles to the operator of a test GKE
cluster.
