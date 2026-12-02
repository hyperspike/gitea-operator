package cloudscan

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

// A call the Recorder cannot map must fail, or the plan would quietly miss
// whatever it changed.
func TestUnmappedCallFails(t *testing.T) {
	rec := NewRecorder()
	defer rec.Close()
	svc := s3.New(s3.Options{
		Region:           "us-east-2",
		Credentials:      credentials.NewStaticCredentialsProvider("a", "b", ""),
		BaseEndpoint:     aws.String(rec.s3.URL),
		UsePathStyle:     true,
		RetryMaxAttempts: 1,
	})
	_, err := svc.PutBucketLogging(context.Background(), &s3.PutBucketLoggingInput{
		Bucket:              aws.String("b"),
		BucketLoggingStatus: &types.BucketLoggingStatus{},
	})
	if err == nil {
		t.Fatal("PutBucketLogging succeeded against the recorder")
	}
	var unmapped errUnmapped
	if !errors.As(rec.Err(), &unmapped) {
		t.Fatalf("Err() = %v, want an unmapped call", rec.Err())
	}
}

func TestPlanLinksResources(t *testing.T) {
	var p plan
	user := p.add("aws_iam_user", awsProvider, "gitea-operator-git", map[string]any{"name": "gitea-operator-git"})
	p.add("aws_iam_access_key", awsProvider, "gitea-operator-git", map[string]any{
		"user": ref{value: "gitea-operator-git", address: user.address(), attr: "name"},
	})
	path := filepath.Join(t.TempDir(), "plan.json")
	if err := p.writeFile(path); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path) // #nosec G304 -- test temp file
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		PlannedValues struct {
			RootModule struct {
				Resources []struct {
					Address string         `json:"address"`
					Values  map[string]any `json:"values"`
				} `json:"resources"`
			} `json:"root_module"`
		} `json:"planned_values"`
		Configuration struct {
			RootModule struct {
				Resources []struct {
					Expressions map[string]map[string]any `json:"expressions"`
				} `json:"resources"`
			} `json:"root_module"`
		} `json:"configuration"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	key := out.PlannedValues.RootModule.Resources[1]
	if key.Address != "aws_iam_access_key.gitea_operator_git" || key.Values["user"] != "gitea-operator-git" {
		t.Errorf("planned access key = %+v", key)
	}
	refs := out.Configuration.RootModule.Resources[1].Expressions["user"]["references"]
	if refs == nil || refs.([]any)[1] != "aws_iam_user.gitea_operator_git" {
		t.Errorf("access key user expression = %v, want a reference to the user", refs)
	}
}
