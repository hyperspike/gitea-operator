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
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	hyperv1 "hyperspike.io/forge-operator/api/v1"
	hclient "hyperspike.io/forge-operator/internal/client"
	"hyperspike.io/forge-operator/internal/cloudscan"
)

// awsPolicies holds the operator's least-privilege AWS policy and the
// permissions boundary of what it creates for Gitea. The Terraform module,
// the chart's ACK resources and docs/object-storage/aws.md are built from
// them.
var awsPolicies = filepath.Join("..", "..", "terraform", "aws", "policies")

type iamStatement struct {
	Sid    string
	Effect string
	Action stringOrList
}

type stringOrList []string

func (s *stringOrList) UnmarshalJSON(b []byte) error {
	var one string
	if json.Unmarshal(b, &one) == nil {
		*s = []string{one}
		return nil
	}
	var many []string
	err := json.Unmarshal(b, &many)
	*s = many
	return err
}

func readStatements(t *testing.T, doc []byte) []iamStatement {
	t.Helper()
	var policy struct{ Statement []iamStatement }
	if err := json.Unmarshal(doc, &policy); err != nil {
		t.Fatalf("policy %s: %v", doc, err)
	}
	return policy.Statement
}

func readPolicyFile(t *testing.T, name string) []iamStatement {
	t.Helper()
	doc, err := os.ReadFile(filepath.Join(awsPolicies, name)) // #nosec G304 -- a file in the repo
	if err != nil {
		t.Fatal(err)
	}
	return readStatements(t, doc)
}

// iamActionPattern matches IAM action names the way IAM does: case
// insensitively, with * for any run of characters and ? for one.
func iamActionPattern(pattern string) *regexp.Regexp {
	quoted := regexp.QuoteMeta(pattern)
	quoted = strings.ReplaceAll(quoted, `\*`, ".*")
	quoted = strings.ReplaceAll(quoted, `\?`, ".")
	return regexp.MustCompile("(?i)^" + quoted + "$")
}

// allows reports whether an Allow statement names action. Resources and
// conditions aren't checked: that the operator stays within them is the
// recorded plans' business, scanned by trivy.
func allows(statements []iamStatement, action string) bool {
	return slices.ContainsFunc(statements, func(s iamStatement) bool {
		return s.Effect == "Allow" && slices.ContainsFunc(s.Action, func(p string) bool {
			return iamActionPattern(p).MatchString(action)
		})
	})
}

// TestCloudPolicyDocs checks the object storage docs show the roles and
// policies in terraform/*/policies as they are.
func TestCloudPolicyDocs(t *testing.T) {
	root := filepath.Join("..", "..")
	for doc, files := range map[string][]string{
		"aws.md":   {"aws/policies/operator.json", "aws/policies/boundary.json"},
		"gcp.md":   {"gcp/policies/role.yaml"},
		"azure.md": {"azure/policies/role.json"},
	} {
		text, err := os.ReadFile(filepath.Join(root, "docs", "object-storage", doc)) // #nosec G304 -- a file in the repo
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			want, err := os.ReadFile(filepath.Join(root, "terraform", f)) // #nosec G304 -- a file in the repo
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(text), strings.TrimRight(string(want), "\n")) {
				t.Errorf("docs/object-storage/%s doesn't show terraform/%s as it is; copy it in", doc, f)
			}
		}
	}
}

// TestAWSOperatorPolicy runs every AWS code path the operator has (access
// keys, IRSA and Pod Identity; rotation, backups, restores, a boundary added
// to existing users and roles, and deletion) against the fake AWS, and
// checks the documented operator policy allows each call it made, and the
// permissions boundary covers everything it granted Gitea.
func TestAWSOperatorPolicy(t *testing.T) {
	operator := readPolicyFile(t, "operator.json")
	boundary := readPolicyFile(t, "boundary.json")
	previous := hclient.AWS.PermissionsBoundary
	t.Cleanup(func() { hclient.AWS.PermissionsBoundary = previous })

	called := map[string]bool{}
	for _, fixture := range []string{"s3.yaml", "s3-irsa.yaml", "s3-pod-identity.yaml"} {
		t.Run(fixture, func(t *testing.T) {
			hclient.AWS.PermissionsBoundary = ""
			env := newCloudScanEnv(t, filepath.Join("testdata", "cloudscan", fixture))
			env.upsert(t)
			// Adding a boundary to what exists, then a week's rotation.
			hclient.AWS.PermissionsBoundary = "arn:aws:iam::" + cloudscan.AccountID + ":policy/ForgeOperatorBoundary"
			env.upsert(t)
			if objectCredentials(env.gitea) == credentialsAccessKey {
				ba := env.client(t).(hclient.BackupAccess)
				if err := ba.GrantBackup(hclient.Principal{User: objectUserName(env.gitea)}, backupBucketName(env.gitea)); err != nil {
					t.Fatalf("GrantBackup: %v (recorder: %v)", err, env.rec.Err())
				}
			}
			env.clock.Step(keyRotation)
			env.upsert(t)
			env.clock.Step(keyGrace)
			env.upsert(t)
			// A restore, granted and revoked.
			env.gitea.Spec.Restore = &hyperv1.GiteaRestoreSpec{Source: &hyperv1.BackupDestination{
				Type: S3, Bucket: backupBucketName(env.gitea), Path: "weekly/",
			}}
			env.upsert(t)
			env.r.markRestored(env.gitea)
			env.upsert(t)
			if err := env.r.deleteObject(context.Background(), env.gitea); err != nil {
				t.Fatalf("deleteObject: %v (recorder: %v)", err, env.rec.Err())
			}

			for _, action := range env.rec.AWSActions() {
				called[action] = true
				if !allows(operator, action) {
					t.Errorf("terraform/aws/policies/operator.json doesn't allow %s, which the operator called", action)
				}
			}
			for _, doc := range env.rec.AWSGrants() {
				for _, s := range readStatements(t, []byte(doc)) {
					for _, action := range s.Action {
						if !allows(boundary, action) {
							t.Errorf("terraform/aws/policies/boundary.json doesn't cover %s, which the operator granted Gitea", action)
						}
					}
				}
			}
		})
	}

	// Allowed but never called is worth knowing when trimming the policy,
	// but some actions only run on paths the fakes don't take, such as an
	// existing policy being updated or a kmsKey of the user's own.
	for _, s := range operator {
		for _, action := range s.Action {
			if s.Effect == "Allow" && !slices.ContainsFunc(slices.Collect(maps.Keys(called)), func(c string) bool {
				return iamActionPattern(action).MatchString(c)
			}) {
				t.Logf("operator.json allows %s (%s), which no test path called", action, s.Sid)
			}
		}
	}
}
