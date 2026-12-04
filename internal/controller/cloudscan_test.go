/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controller

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/events"
	clocktesting "k8s.io/utils/clock/testing"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/yaml"

	hyperv1 "hyperspike.io/forge-operator/api/v1"
	hclient "hyperspike.io/forge-operator/internal/client"
	"hyperspike.io/forge-operator/internal/cloudscan"
)

const cloudScanIssuer = "https://oidc.eks.us-east-2.amazonaws.com/id/CLOUDSCAN"

var (
	awsBucket = []string{
		"aws_kms_key", "aws_kms_alias", "aws_s3_bucket",
		"aws_s3_bucket_public_access_block", "aws_s3_bucket_versioning",
		"aws_s3_bucket_server_side_encryption_configuration", "aws_s3_bucket_policy",
		"aws_s3_bucket_lifecycle_configuration",
	}
	awsKey  = []string{"aws_iam_user", "aws_iam_policy", "aws_iam_user_policy_attachment", "aws_iam_access_key"}
	awsRole = []string{"aws_iam_role", "aws_iam_role_policy"}

	// cloudScanResources are the resources each credentials mode must record,
	// and must not. They pin the recording to what the operator creates, so
	// a recorder that quietly stopped seeing a call fails here rather than
	// passing the scan.
	cloudScanResources = map[string]struct{ want, not []string }{
		S3 + "/" + credentialsAccessKey: {want: concat(awsBucket, awsKey), not: awsRole},
		S3 + "/" + credentialsIRSA:      {want: concat(awsBucket, awsRole), not: awsKey},
		S3 + "/" + credentialsPodIdentity: {
			want: concat(awsBucket, awsRole, []string{"aws_eks_pod_identity_association"}),
			not:  awsKey,
		},
		GCS + "/" + credentialsAccessKey: {want: []string{
			"google_kms_key_ring", "google_kms_crypto_key", "google_kms_crypto_key_iam_member",
			"google_storage_bucket", "google_service_account",
			"google_storage_bucket_iam_member", "google_storage_hmac_key",
		}},
		Azure + "/" + credentialsAccessKey: {want: []string{
			"azurerm_key_vault_key", "azurerm_storage_account",
			"azurerm_storage_management_policy", "azurerm_storage_container",
		}},
	}

	// cloudScanDeleted is what deleting a Gitea's object storage must remove.
	cloudScanDeleted = map[string][]string{
		S3 + "/" + credentialsAccessKey:    {"s3-bucket ", "kms-key ", "kms-alias ", "iam DeleteUser "},
		S3 + "/" + credentialsIRSA:         {"s3-bucket ", "kms-key ", "iam DeleteRole "},
		S3 + "/" + credentialsPodIdentity:  {"s3-bucket ", "kms-key ", "iam DeleteRole ", "pod-identity-association "},
		GCS + "/" + credentialsAccessKey:   {"gcs-bucket ", "kms-key-version ", "gcp-service-account "},
		Azure + "/" + credentialsAccessKey: {"storage-account-key ", "storage-account ", "key-vault-key "},
	}
)

func concat(lists ...[]string) []string { return slices.Concat(lists...) }

func hasPrefixed(list []string, prefix string) bool {
	return slices.ContainsFunc(list, func(s string) bool { return strings.HasPrefix(s, prefix) })
}

// cloudScanEnv is a Gitea from testdata/cloudscan with a reconciler whose
// object storage clients talk to a Recorder.
type cloudScanEnv struct {
	gitea *hyperv1.Forge
	r     *ForgeReconciler
	rec   *cloudscan.Recorder
	clock *clocktesting.FakeClock
}

func newCloudScanEnv(t *testing.T, fixture string) *cloudScanEnv {
	t.Helper()
	raw, err := os.ReadFile(fixture) // #nosec G304 -- fixtures from the repo
	if err != nil {
		t.Fatal(err)
	}
	gitea := &hyperv1.Forge{}
	if err := yaml.UnmarshalStrict(raw, gitea); err != nil {
		t.Fatal(err)
	}
	if gitea.Spec.ObjectStorage == nil {
		t.Fatal("fixture has no spec.objectStorage")
	}
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := hyperv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	rec := cloudscan.NewRecorder()
	t.Cleanup(rec.Close)
	rec.Prefix(strings.TrimSuffix(filepath.Base(fixture), ".yaml"))
	env := &cloudScanEnv{
		gitea: gitea,
		rec:   rec,
		clock: clocktesting.NewFakeClock(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)),
	}
	env.r = &ForgeReconciler{
		Client:          fake.NewClientBuilder().WithScheme(scheme).WithObjects(gitea).WithStatusSubresource(gitea).Build(),
		Scheme:          scheme,
		Recorder:        events.NewFakeRecorder(100),
		NewObjectClient: rec.ObjectClient,
		OIDCIssuer:      cloudScanIssuer,
		EKSClusterName:  "cloudscan",
		Clock:           env.clock,
	}
	if err := env.r.upsertGiteaSa(context.Background(), gitea); err != nil {
		t.Fatal(err)
	}
	return env
}

func (e *cloudScanEnv) upsert(t *testing.T) objectAccess {
	t.Helper()
	access, err := e.r.upsertObject(context.Background(), e.gitea)
	if err != nil {
		t.Fatalf("upsertObject: %v (recorder: %v)", err, e.rec.Err())
	}
	if err := e.rec.Err(); err != nil {
		t.Fatal(err)
	}
	return access
}

func (e *cloudScanEnv) sa(t *testing.T) *corev1.ServiceAccount {
	t.Helper()
	sa, err := e.r.giteaSa(context.Background(), e.gitea)
	if err != nil {
		t.Fatal(err)
	}
	return sa
}

func (e *cloudScanEnv) secret(t *testing.T) map[string]string {
	t.Helper()
	_, data, err := e.r.objectSecret(context.Background(), e.gitea)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// TestCloudScan provisions object storage for each Gitea in
// testdata/cloudscan against fake cloud APIs and writes the cloud resources
// the operator created as a Terraform plan, <name>.tfplan.json, for trivy.
// The plans go to $CLOUDSCAN_OUT when set, and are discarded otherwise.
func TestCloudScan(t *testing.T) {
	out := os.Getenv("CLOUDSCAN_OUT")
	if out == "" {
		out = t.TempDir()
	} else if err := os.MkdirAll(out, 0o750); err != nil {
		t.Fatal(err)
	}
	fixtures, err := filepath.Glob(filepath.Join("testdata", "cloudscan", "*.yaml"))
	if err != nil || len(fixtures) == 0 {
		t.Fatalf("no fixtures in testdata/cloudscan: %v", err)
	}
	for _, fixture := range fixtures {
		name := strings.TrimSuffix(filepath.Base(fixture), ".yaml")
		t.Run(name, func(t *testing.T) {
			env := newCloudScanEnv(t, fixture)
			mode := env.gitea.Spec.ObjectStorage.Type + "/" + objectCredentials(env.gitea)
			expect, ok := cloudScanResources[mode]
			if !ok {
				t.Fatalf("no expected resources for %s", mode)
			}

			access := env.upsert(t)
			got := env.rec.Types()
			for _, want := range expect.want {
				if !slices.Contains(got, want) {
					t.Errorf("recorded %v, missing %s", got, want)
				}
			}
			for _, not := range expect.not {
				if slices.Contains(got, not) {
					t.Errorf("recorded %v, which should not include %s", got, not)
				}
			}
			annotations := env.sa(t).Annotations
			switch objectCredentials(env.gitea) {
			case credentialsAccessKey:
				if access.access == "" || access.role != "" {
					t.Errorf("access key mode gave %+v", access)
				}
			case credentialsIRSA:
				if access.access != "" || annotations[irsaRoleAnnotation] != access.role || access.role == "" {
					t.Errorf("irsa gave %+v, ServiceAccount annotations %v", access, annotations)
				}
			case credentialsPodIdentity:
				if access.access != "" || annotations[objectRoleAnnotation] != access.role || annotations[irsaRoleAnnotation] != "" {
					t.Errorf("podIdentity gave %+v, ServiceAccount annotations %v", access, annotations)
				}
			}
			if err := env.rec.WriteFile(filepath.Join(out, name+".tfplan.json")); err != nil {
				t.Fatal(err)
			}

			// Deleting must remove the bucket and everything made for it.
			if err := env.r.deleteObject(context.Background(), env.gitea); err != nil {
				t.Fatalf("deleteObject: %v (recorder: %v)", err, env.rec.Err())
			}
			deleted := env.rec.Deleted()
			for _, want := range cloudScanDeleted[mode] {
				if !hasPrefixed(deleted, want) {
					t.Errorf("deleted %v, missing %s", deleted, want)
				}
			}
			// Backups outlive the Gitea.
			for _, d := range deleted {
				if strings.Contains(d, backupBucketName(env.gitea)) && !strings.Contains(d, "iam") {
					t.Errorf("deleting the Gitea deleted %s from its backups", d)
				}
			}
		})
	}
}

// TestObjectKeyRotation rotates the access key weekly, and deletes the old
// key a day later, once Gitea's pod has rolled onto the new one.
func TestObjectKeyRotation(t *testing.T) {
	for _, fixture := range []string{"s3.yaml", "gcs.yaml", "azure.yaml"} {
		t.Run(fixture, func(t *testing.T) {
			env := newCloudScanEnv(t, filepath.Join("testdata", "cloudscan", fixture))
			first := env.upsert(t)
			if first.requeue != keyRotation {
				t.Errorf("requeue after a new key = %s, want %s", first.requeue, keyRotation)
			}

			env.clock.Step(keyRotation - time.Hour)
			if again := env.upsert(t); again.access != first.access {
				t.Fatal("key rotated early")
			}

			env.clock.Step(time.Hour)
			rotated := env.upsert(t)
			data := env.secret(t)
			if rotated.access == first.access || data[objectPreviousKey] != first.access {
				t.Fatalf("after a week access %q, secret %v; want a new key replacing %q", rotated.access, data, first.access)
			}
			if rotated.requeue != keyGrace {
				t.Errorf("requeue after rotating = %s, want %s", rotated.requeue, keyGrace)
			}
			if hasPrefixed(env.rec.Deleted(), "") {
				t.Fatalf("deleted %v before the grace period", env.rec.Deleted())
			}

			env.clock.Step(keyGrace)
			env.upsert(t)
			deleted := env.rec.Deleted()
			if !slices.ContainsFunc(deleted, func(d string) bool { return strings.HasSuffix(d, first.access) }) {
				t.Errorf("deleted %v, want the replaced key %s", deleted, first.access)
			}
			if data := env.secret(t); data[objectPreviousKey] != "" || data[objectAccessKey] != rotated.access {
				t.Errorf("secret after the grace period = %v", data)
			}
		})
	}
}

// TestObjectCredentialsSwitch removes the user and key when a Gitea moves to
// IRSA, and the role when it moves back.
func TestObjectCredentialsSwitch(t *testing.T) {
	env := newCloudScanEnv(t, filepath.Join("testdata", "cloudscan", "s3.yaml"))
	env.upsert(t)

	env.gitea.Spec.ObjectStorage.Credentials = credentialsIRSA
	keyless := env.upsert(t)
	if keyless.access != "" || keyless.role == "" {
		t.Fatalf("after switching to irsa got %+v", keyless)
	}
	if !hasPrefixed(env.rec.Deleted(), "iam DeleteUser ") {
		t.Errorf("deleted %v, want the IAM user", env.rec.Deleted())
	}
	if data := env.secret(t); data != nil {
		t.Errorf("the key Secret survived: %v", data)
	}

	env.gitea.Spec.ObjectStorage.Credentials = credentialsAccessKey
	keyed := env.upsert(t)
	if keyed.access == "" || keyed.role != "" {
		t.Fatalf("after switching back got %+v", keyed)
	}
	if !hasPrefixed(env.rec.Deleted(), "iam DeleteRole ") {
		t.Errorf("deleted %v, want the role", env.rec.Deleted())
	}
	sa := env.sa(t)
	for _, a := range []string{objectRoleAnnotation, objectRoleHashAnnotation, irsaRoleAnnotation} {
		if _, ok := sa.Annotations[a]; ok {
			t.Errorf("ServiceAccount kept annotation %s", a)
		}
	}
}

// An IRSA annotation from spec.serviceAccountAnnotations survives dropping
// the operator's role when a Gitea goes back to an access key.
func TestObjectDropRoleKeepsUserIRSA(t *testing.T) {
	ctx := context.Background()
	env := newCloudScanEnv(t, filepath.Join("testdata", "cloudscan", "s3.yaml"))
	const mine = "arn:aws:iam::123456789012:role/mine"
	env.gitea.Spec.ServiceAccountAnnotations = map[string]string{irsaRoleAnnotation: mine}
	env.gitea.Spec.ObjectStorage.Credentials = credentialsIRSA
	if err := env.r.upsertGiteaSa(ctx, env.gitea); err != nil {
		t.Fatal(err)
	}
	if role := env.upsert(t).role; role == "" || env.sa(t).Annotations[irsaRoleAnnotation] != role {
		t.Fatalf("IRSA annotation = %q, want the operator's role %q", env.sa(t).Annotations[irsaRoleAnnotation], role)
	}

	env.gitea.Spec.ObjectStorage.Credentials = credentialsAccessKey
	if err := env.r.upsertGiteaSa(ctx, env.gitea); err != nil {
		t.Fatal(err)
	}
	env.upsert(t)
	sa := env.sa(t)
	if got := sa.Annotations[irsaRoleAnnotation]; got != mine {
		t.Errorf("IRSA annotation = %q, want the spec's %q", got, mine)
	}
	if _, ok := sa.Annotations[objectRoleAnnotation]; ok {
		t.Error("ServiceAccount kept the operator's role annotation")
	}
}

// A role the user supplies is bound but never created or deleted.
func TestObjectSuppliedRole(t *testing.T) {
	env := newCloudScanEnv(t, filepath.Join("testdata", "cloudscan", "s3-pod-identity.yaml"))
	const role = "arn:aws:iam::123456789012:role/mine"
	env.gitea.Spec.ObjectStorage.RoleARN = role
	if got := env.upsert(t).role; got != role {
		t.Fatalf("role = %q, want %q", got, role)
	}
	if slices.Contains(env.rec.Types(), "aws_iam_role") {
		t.Error("created a role though one was supplied")
	}
	if err := env.r.deleteObject(context.Background(), env.gitea); err != nil {
		t.Fatal(err)
	}
	if hasPrefixed(env.rec.Deleted(), "iam DeleteRole") {
		t.Errorf("deleted the supplied role: %v", env.rec.Deleted())
	}
	if !hasPrefixed(env.rec.Deleted(), "pod-identity-association ") {
		t.Errorf("deleted %v, want the association", env.rec.Deleted())
	}
}

// checkTokens checks an Azure Gitea's <name>-backup-token Secret holds a
// backup and a restore token exactly when wanted, and that the backup
// bucket's container has the stored access policies they're bound to.
func (e *cloudScanEnv) checkTokens(t *testing.T, backup, restore bool) {
	t.Helper()
	bucket := backupBucketName(e.gitea)
	scrt := &corev1.Secret{}
	err := e.r.Get(context.Background(), types.NamespacedName{Name: backupTokenSecret(e.gitea), Namespace: e.gitea.Namespace}, scrt)
	if !backup && !restore {
		if !apierrors.IsNotFound(err) {
			t.Errorf("token Secret kept with nothing to hold: %v", err)
		}
	} else if err != nil {
		t.Fatalf("token Secret: %v", err)
	}
	policies := e.rec.AzureAccessPolicies(cloudscan.AzureAccountName(bucket))
	for _, c := range []struct {
		want                   bool
		key, bucketKey, policy string
	}{
		{backup, backupTokenKey, backupTokenBucketKey, "<Id>backup</Id>"},
		{restore, restoreTokenKey, restoreTokenBucketKey, "<Id>restore-"},
	} {
		token := string(scrt.Data[c.key])
		if c.want != (token != "") {
			t.Errorf("%s token present = %v, want %v", c.key, token != "", c.want)
		}
		// A token bound to a stored access policy names it, as si=.
		if c.want && (string(scrt.Data[c.bucketKey]) != bucket || !strings.Contains(token, "si=")) {
			t.Errorf("%s token %q for bucket %q", c.key, token, scrt.Data[c.bucketKey])
		}
		if c.want != strings.Contains(policies, c.policy) {
			t.Errorf("container policies %s: %s present = %v", policies, c.policy, !c.want)
		}
	}
}

// TestCloudScanRestore grants and revokes read access to a backup bucket for
// each credentials mode, against the fake clouds, so every cloud call a
// restore makes is one the recorder knows.
func TestCloudScanRestore(t *testing.T) {
	fixtures, err := filepath.Glob(filepath.Join("testdata", "cloudscan", "*.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, fixture := range fixtures {
		t.Run(strings.TrimSuffix(filepath.Base(fixture), ".yaml"), func(t *testing.T) {
			env := newCloudScanEnv(t, fixture)
			azure := env.gitea.Spec.ObjectStorage.Type == Azure
			bucket := backupBucketName(env.gitea)
			env.upsert(t)
			if azure {
				env.checkTokens(t, true, false)
			}
			// Restore from the instance's own backup bucket, which exists in
			// the fake cloud.
			env.gitea.Spec.Restore = &hyperv1.GiteaRestoreSpec{Source: &hyperv1.BackupDestination{
				Type: env.gitea.Spec.ObjectStorage.Type, Bucket: bucket, Path: "nightly/",
			}}
			env.upsert(t)
			if got := env.sa(t).Annotations[restoreBucketAnnotation]; got != bucket {
				t.Fatalf("restore bucket annotation = %q", got)
			}
			if azure {
				env.checkTokens(t, true, true)
			}
			env.r.markRestored(env.gitea)
			env.upsert(t)
			if _, ok := env.sa(t).Annotations[restoreBucketAnnotation]; ok {
				t.Error("restore access not revoked")
			}
			if azure {
				env.checkTokens(t, true, false)
				env.gitea.Spec.Backup = nil
				env.upsert(t)
				env.checkTokens(t, false, false)
			}
		})
	}
}

// TestBackupTokenRenewal grants an Azure Gitea's backup access again once
// hclient.AzureTokenRenewal has passed, extending its token, and leaves it
// alone before.
func TestBackupTokenRenewal(t *testing.T) {
	env := newCloudScanEnv(t, filepath.Join("testdata", "cloudscan", "azure.yaml"))
	env.upsert(t)
	renewed := func() string {
		t.Helper()
		scrt := &corev1.Secret{}
		if err := env.r.Get(context.Background(), types.NamespacedName{
			Name: backupTokenSecret(env.gitea), Namespace: env.gitea.Namespace,
		}, scrt); err != nil {
			t.Fatal(err)
		}
		return string(scrt.Data[tokenRenewedKey])
	}
	first := renewed()

	env.clock.Step(hclient.AzureTokenRenewal - time.Hour)
	env.upsert(t)
	if got := renewed(); got != first {
		t.Fatalf("renewed early: %s, then %s", first, got)
	}

	env.clock.Step(time.Hour)
	env.upsert(t)
	if got := renewed(); got == first {
		t.Fatalf("not renewed after %s", hclient.AzureTokenRenewal)
	}
	env.checkTokens(t, true, false)
}

func (e *cloudScanEnv) client(t *testing.T) hclient.ObjectClient {
	t.Helper()
	c, err := e.rec.ObjectClient(context.Background(), objectStorageOpts(e.gitea))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func (e *cloudScanEnv) buckets(t *testing.T) []string {
	t.Helper()
	b, err := e.client(t).ListBuckets()
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestAzureIncompleteBucket finishes a storage account whose setup failed
// partway: it isn't listed as a bucket until it is done, so the next
// reconcile creates it again.
func TestAzureIncompleteBucket(t *testing.T) {
	env := newCloudScanEnv(t, filepath.Join("testdata", "cloudscan", "azure.yaml"))
	env.rec.FailOnce("PUT", "/containers/")
	if _, err := env.r.upsertObject(context.Background(), env.gitea); err == nil {
		t.Fatal("upsertObject succeeded with the container's creation failing")
	}
	bucket := objectBucketName(env.gitea)
	if slices.Contains(env.buckets(t), bucket) {
		t.Fatal("a storage account without its container is listed as a bucket")
	}
	env.upsert(t)
	if !slices.Contains(env.buckets(t), bucket) {
		t.Fatal("bucket not listed once finished")
	}
	if !slices.Contains(env.rec.Types(), "azurerm_storage_container") {
		t.Fatalf("recorded %v, missing the container", env.rec.Types())
	}
}

// TestAzureRecreate creates a Gitea's storage again after it was deleted:
// its account's Key Vault key, deleted with it but kept by purge
// protection, is recovered rather than created.
func TestAzureRecreate(t *testing.T) {
	env := newCloudScanEnv(t, filepath.Join("testdata", "cloudscan", "azure.yaml"))
	env.upsert(t)
	keys := func() int {
		return len(slices.DeleteFunc(env.rec.Types(), func(s string) bool { return s != "azurerm_key_vault_key" }))
	}
	before := keys()
	if err := env.r.deleteObject(context.Background(), env.gitea); err != nil {
		t.Fatalf("deleteObject: %v (recorder: %v)", err, env.rec.Err())
	}
	env.upsert(t)
	if !slices.Contains(env.buckets(t), objectBucketName(env.gitea)) {
		t.Fatal("bucket not created again")
	}
	if after := keys(); after != before {
		t.Errorf("%d keys created, then %d: the deleted key wasn't recovered", before, after)
	}
}

// TestAzureRotationRetry repeats a rotation whose new key never reached
// Gitea, as when storing it failed: the key Gitea still uses is kept.
func TestAzureRotationRetry(t *testing.T) {
	env := newCloudScanEnv(t, filepath.Join("testdata", "cloudscan", "azure.yaml"))
	env.upsert(t)
	current := env.secret(t)[objectAccessKey]
	c := env.client(t)
	user := objectUserName(env.gitea)
	first, _, err := c.NewKey(user, current)
	if err != nil {
		t.Fatal(err)
	}
	again, _, err := c.NewKey(user, current)
	if err != nil {
		t.Fatal(err)
	}
	if first == current || again != first {
		t.Fatalf("Gitea uses %s; rotating gave %s, then %s", current, first, again)
	}
	for _, d := range env.rec.Deleted() {
		if strings.HasSuffix(d, " "+current) {
			t.Fatalf("revoked %s, which Gitea still uses", d)
		}
	}
}

// TestAWSPermissionsBoundary sets --aws-permissions-boundary on the IAM
// users and roles the operator creates, and on ones made before the boundary
// was configured before granting them anything: the operator's
// least-privilege policy only lets it grant bounded users and roles.
func TestAWSPermissionsBoundary(t *testing.T) {
	const boundary = "arn:aws:iam::" + cloudscan.AccountID + ":policy/ForgeOperatorBoundary"
	setBoundary := func(t *testing.T, arn string) {
		previous := hclient.AWS.PermissionsBoundary
		hclient.AWS.PermissionsBoundary = arn
		t.Cleanup(func() { hclient.AWS.PermissionsBoundary = previous })
	}
	bounded := func(t *testing.T, rec *cloudscan.Recorder, entity string) {
		t.Helper()
		if got := rec.Boundaries()[entity]; got != boundary {
			t.Errorf("%s has boundary %q, want %q (recorded %v)", entity, got, boundary, rec.Boundaries())
		}
	}

	t.Run("created", func(t *testing.T) {
		setBoundary(t, boundary)
		for _, fixture := range []string{"s3.yaml", "s3-irsa.yaml", "s3-pod-identity.yaml"} {
			env := newCloudScanEnv(t, filepath.Join("testdata", "cloudscan", fixture))
			env.upsert(t)
			if objectCredentials(env.gitea) == credentialsAccessKey {
				bounded(t, env.rec, "user "+objectUserName(env.gitea))
			} else {
				bounded(t, env.rec, "role "+env.r.roleOpts(env.gitea).Name)
			}
		}
	})

	t.Run("existing role", func(t *testing.T) {
		setBoundary(t, "")
		env := newCloudScanEnv(t, filepath.Join("testdata", "cloudscan", "s3-irsa.yaml"))
		env.upsert(t)
		role := "role " + env.r.roleOpts(env.gitea).Name
		if got := env.rec.Boundaries()[role]; got != "" {
			t.Fatalf("%s has boundary %q with none configured", role, got)
		}
		// The boundary is part of the role's hash, so configuring one
		// brings the next reconcile back to the role.
		setBoundary(t, boundary)
		env.upsert(t)
		bounded(t, env.rec, role)
	})

	t.Run("existing user", func(t *testing.T) {
		setBoundary(t, "")
		env := newCloudScanEnv(t, filepath.Join("testdata", "cloudscan", "s3.yaml"))
		env.upsert(t)
		user := objectUserName(env.gitea)
		setBoundary(t, boundary)
		ba, ok := env.client(t).(hclient.BackupAccess)
		if !ok {
			t.Fatal("the S3 client grants no backups")
		}
		if err := ba.GrantBackup(hclient.Principal{User: user}, backupBucketName(env.gitea)); err != nil {
			t.Fatalf("GrantBackup: %v (recorder: %v)", err, env.rec.Err())
		}
		bounded(t, env.rec, "user "+user)
	})
}
