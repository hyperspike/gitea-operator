package client

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestBackupAccessCannotDelete pins the property the backup bucket rests on:
// Gitea can write backups but not delete or expire them.
func TestBackupAccessCannotDelete(t *testing.T) {
	doc, err := backupAccess("forge-operator-backup-git", "arn:aws:kms:us-east-2:123456789012:key/k")
	if err != nil {
		t.Fatal(err)
	}
	var policy policyDocument
	if err := json.Unmarshal([]byte(doc), &policy); err != nil {
		t.Fatal(err)
	}
	var actions []string
	for _, s := range policy.Statement {
		if s.Effect != allow {
			t.Errorf("statement %s has effect %s", s.Sid, s.Effect)
		}
		actions = append(actions, s.Action...)
		for _, r := range s.Resource {
			if !strings.Contains(r, "forge-operator-backup-git") && !strings.HasPrefix(r, "arn:aws:kms:") {
				t.Errorf("statement %s grants %s", s.Sid, r)
			}
		}
	}
	for _, a := range actions {
		if strings.Contains(a, "*") || strings.Contains(a, "Delete") || strings.Contains(a, "Lifecycle") ||
			strings.Contains(a, "Policy") || strings.Contains(a, "Versioning") {
			t.Errorf("backup access allows %s", a)
		}
	}
	for _, want := range []string{"s3:PutObject", "s3:GetObject", "s3:ListBucket", "kms:GenerateDataKey"} {
		found := false
		for _, a := range actions {
			found = found || a == want
		}
		if !found {
			t.Errorf("backup access lacks %s", want)
		}
	}
}

// TestRestoreAccessReadOnly pins that restoring only reads the backup.
func TestRestoreAccessReadOnly(t *testing.T) {
	doc, err := restoreAccess("forge-operator-backup-old", "arn:aws:kms:us-east-2:123456789012:key/k")
	if err != nil {
		t.Fatal(err)
	}
	var policy policyDocument
	if err := json.Unmarshal([]byte(doc), &policy); err != nil {
		t.Fatal(err)
	}
	for _, s := range policy.Statement {
		for _, a := range s.Action {
			if !strings.HasPrefix(a, "s3:Get") && !strings.HasPrefix(a, "s3:List") && a != "kms:Decrypt" {
				t.Errorf("restore access allows %s", a)
			}
		}
	}
}
