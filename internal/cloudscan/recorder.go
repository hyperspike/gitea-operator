package cloudscan

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"

	"cloud.google.com/go/storage"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/eks"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	"github.com/aws/aws-sdk-go-v2/service/kms"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"google.golang.org/api/cloudkms/v1"
	giam "google.golang.org/api/iam/v1"
	"google.golang.org/api/option"

	hclient "hyperspike.io/forge-operator/internal/client"
)

const (
	// AccountID is the AWS account the recorded resources live in.
	AccountID = "123456789012"
	// ProjectID and ProjectNumber identify the GCP project the recorded
	// resources live in.
	ProjectID     = "cloudscan"
	ProjectNumber = "123456789012"

	// fakeTime is when every recorded resource was created.
	fakeTime = "2026-01-01T00:00:00Z"
)

// Recorder fakes the AWS IAM, KMS and S3 APIs, the GCP Cloud Storage, IAM
// and Cloud KMS APIs, and Azure's Storage resource provider and Key Vault,
// recording what is created on them as a Terraform plan. It also answers the calls that delete what the operator created,
// and notes those deletions, so the delete path can be tested against it.
type Recorder struct {
	mu      sync.Mutex
	plan    plan
	errs    []error
	deleted []string
	// failMethod and failPath pick the next request FailOnce fails.
	failMethod, failPath string
	servers              []*httptest.Server

	awsIAM, awsKMS, awsSTS, eks, s3, gcs, gcpIAM, gcpKMS, azureARM, azureKV, azureBlob *httptest.Server

	azureAccounts  map[string]*azureAccountState // storage account name
	azureVaultKeys map[string]*resource          // Key Vault key name
	azureACLs      map[string]string             // container URL path to its stored access policies
	// azureDeletedKeys are deleted keys purge protection keeps recoverable.
	azureDeletedKeys map[string]*resource

	users     map[string]*resource // IAM user name
	roles     map[string]*resource // IAM role name
	podIDs    map[string]*resource // pod identity association ID
	keyCount  int                  // access and HMAC keys handed out
	policies  map[string]*resource // IAM policy ARN
	buckets   map[string]*resource // bucket name
	kmsKeys   map[string]*resource // KMS key ID
	aliases   map[string]string    // KMS alias name to key ID
	accounts  map[string]*resource // service account email
	keyRings  map[string]*resource // key ring resource name
	keys      map[string]*resource // crypto key resource name
	bucketIAM map[string]map[string]bool
	// awsActions are the IAM actions the AWS calls served need, such as
	// "s3:CreateBucket".
	awsActions map[string]bool
}

// NewRecorder starts the fake cloud APIs. Close it when done.
func NewRecorder() *Recorder {
	r := &Recorder{
		users:     map[string]*resource{},
		roles:     map[string]*resource{},
		podIDs:    map[string]*resource{},
		policies:  map[string]*resource{},
		buckets:   map[string]*resource{},
		kmsKeys:   map[string]*resource{},
		aliases:   map[string]string{},
		accounts:  map[string]*resource{},
		keyRings:  map[string]*resource{},
		keys:      map[string]*resource{},
		bucketIAM: map[string]map[string]bool{},

		awsActions: map[string]bool{},

		azureAccounts:    map[string]*azureAccountState{},
		azureVaultKeys:   map[string]*resource{},
		azureACLs:        map[string]string{},
		azureDeletedKeys: map[string]*resource{},
	}
	r.awsIAM = r.serve(r.serveAWSIAM)
	r.awsKMS = r.serve(r.serveAWSKMS)
	r.awsSTS = r.serve(r.serveAWSSTS)
	r.eks = r.serve(r.serveEKS)
	r.s3 = r.serve(r.serveS3)
	r.gcs = r.serve(r.serveGCS)
	r.gcpIAM = r.serve(r.serveGCPIAM)
	r.gcpKMS = r.serve(r.serveGCPKMS)
	r.azureARM = r.serve(r.serveAzureARM)
	r.azureKV = r.serveTLS(r.serveAzureKeyVault)
	r.azureBlob = r.serve(r.serveAzureBlob)
	return r
}

// Close stops the fake cloud APIs.
func (r *Recorder) Close() {
	for _, s := range r.servers {
		s.Close()
	}
}

// Err reports the calls the Recorder could not map to a resource.
func (r *Recorder) Err() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return errors.Join(r.errs...)
}

// Types lists the Terraform resource types recorded, in creation order.
func (r *Recorder) Types() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.plan.types()
}

// AWSActions lists, sorted, the IAM actions the AWS calls served so far
// need, so a test can check the operator's documented policy allows them.
func (r *Recorder) AWSActions() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Sorted(maps.Keys(r.awsActions))
}

// AWSGrants returns the IAM policy documents the operator gave the users and
// roles it made, which their permissions boundary must cover.
func (r *Recorder) AWSGrants() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var docs []string
	for _, res := range r.plan.resources {
		switch res.typ {
		case "aws_iam_policy", "aws_iam_role_policy", "aws_iam_user_policy":
			if doc, ok := res.values["policy"].(string); ok {
				docs = append(docs, doc)
			}
		}
	}
	return docs
}

// Boundaries maps each IAM user and role recorded, as "user NAME" or
// "role NAME", to the ARN of its permissions boundary, "" when it has none.
func (r *Recorder) Boundaries() map[string]string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := map[string]string{}
	for kind, entities := range map[string]map[string]*resource{iamUser: r.users, "role": r.roles} {
		for name, res := range entities {
			pb, _ := res.values["permissions_boundary"].(string)
			out[kind+" "+name] = pb
		}
	}
	return out
}

// nextKey numbers the access keys handed out, so a rotated key differs from
// the one it replaces.
func (r *Recorder) nextKey(prefix string) string {
	r.keyCount++
	return fmt.Sprintf("%sCLOUDSCAN%d", prefix, r.keyCount)
}

// Prefix starts the name of every resource recorded from now on, so plans
// scanned together keep their resources apart and findings name their plan.
func (r *Recorder) Prefix(prefix string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.plan.prefix = prefix
}

// Deleted lists what was deleted, in order, as "<kind> <id>".
func (r *Recorder) Deleted() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.deleted...)
}

// WriteFile writes what was recorded as a Terraform plan in JSON.
func (r *Recorder) WriteFile(path string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.plan.writeFile(path)
}

// ObjectClient builds an object storage client against the fake APIs. It
// has the signature of hclient.NewObjectClient so it can replace it.
func (r *Recorder) ObjectClient(ctx context.Context, opts *hclient.ObjectOpts) (hclient.ObjectClient, error) {
	switch opts.CloudProvider {
	case "s3":
		cfg := aws.Config{
			Region:           opts.Region,
			Credentials:      credentials.NewStaticCredentialsProvider("AKIACLOUDSCAN", "cloudscan", ""),
			RetryMaxAttempts: 1,
		}
		svc := s3.NewFromConfig(cfg, func(o *s3.Options) {
			o.BaseEndpoint = aws.String(r.s3.URL)
			o.UsePathStyle = true
		})
		ic := iam.NewFromConfig(cfg, func(o *iam.Options) { o.BaseEndpoint = aws.String(r.awsIAM.URL) })
		return hclient.NewAWSObjectClient(ctx, hclient.AWSClients{
			S3:  svc,
			IAM: ic,
			KMS: kms.NewFromConfig(cfg, func(o *kms.Options) { o.BaseEndpoint = aws.String(r.awsKMS.URL) }),
			STS: sts.NewFromConfig(cfg, func(o *sts.Options) { o.BaseEndpoint = aws.String(r.awsSTS.URL) }),
			EKS: eks.NewFromConfig(cfg, func(o *eks.Options) { o.BaseEndpoint = aws.String(r.eks.URL) }),
		}, opts), nil
	case "gcs":
		sc, err := storage.NewClient(ctx, option.WithEndpoint(r.gcs.URL+"/storage/v1/"), option.WithoutAuthentication())
		if err != nil {
			return nil, err
		}
		ic, err := giam.NewService(ctx, option.WithEndpoint(r.gcpIAM.URL+"/"), option.WithoutAuthentication())
		if err != nil {
			return nil, err
		}
		kc, err := cloudkms.NewService(ctx, option.WithEndpoint(r.gcpKMS.URL+"/"), option.WithoutAuthentication())
		if err != nil {
			return nil, err
		}
		return hclient.NewGCPObjectClient(ctx, sc, ic, kc, ProjectID, ProjectNumber, opts), nil
	case "azure":
		return r.azureClient(ctx, opts)
	}
	return nil, fmt.Errorf("cloudscan: cloud provider %q is not recorded", opts.CloudProvider)
}

// errUnmapped is returned for a call the Recorder has no mapping for.
type errUnmapped struct{ call string }

func (e errUnmapped) Error() string {
	return "cloudscan: no Terraform mapping for " + e.call +
		"; teach internal/cloudscan the resource it creates or, if it only reads, answer it"
}

func (r *Recorder) serve(handle func(w http.ResponseWriter, req *http.Request, body []byte) error) *httptest.Server {
	s := httptest.NewServer(r.handler(handle))
	r.servers = append(r.servers, s)
	return s
}

// serveTLS is serve over HTTPS, for clients that won't send a token over
// plain HTTP. Its Client trusts the server's certificate.
func (r *Recorder) serveTLS(handle func(w http.ResponseWriter, req *http.Request, body []byte) error) *httptest.Server {
	s := httptest.NewTLSServer(r.handler(handle))
	r.servers = append(r.servers, s)
	return s
}

func (r *Recorder) handler(handle func(w http.ResponseWriter, req *http.Request, body []byte) error) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, err := io.ReadAll(req.Body)
		if err == nil {
			r.mu.Lock()
			if r.failPath != "" && req.Method == r.failMethod && strings.Contains(req.URL.Path, r.failPath) {
				r.failMethod, r.failPath = "", ""
				r.mu.Unlock()
				http.Error(w, "cloudscan: injected failure", http.StatusBadRequest)
				return
			}
			err = handle(w, req, body)
			r.mu.Unlock()
		}
		if err != nil {
			r.mu.Lock()
			r.errs = append(r.errs, err)
			r.mu.Unlock()
			// 400, not 501: SDKs retry 5xx, some indefinitely, which would
			// hang a test instead of failing it.
			http.Error(w, err.Error(), http.StatusBadRequest)
		}
	})
}

// FailOnce fails the next request with method whose path contains path,
// with 400 Bad Request, which no client retries, and doesn't serve it.
func (r *Recorder) FailOnce(method, path string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.failMethod, r.failPath = method, path
}

// link refers to a recorded resource when there is one, and falls back to
// the literal for resources the operator did not create.
func (r *Recorder) link(index map[string]*resource, key, value, attr string) any {
	if res, ok := index[key]; ok {
		return ref{value: value, address: res.address(), attr: attr}
	}
	return value
}

func writeXML(w http.ResponseWriter, body string) error {
	w.Header().Set("Content-Type", "text/xml")
	_, err := io.WriteString(w, xml.Header+body)
	return err
}

func writeJSON(w http.ResponseWriter, v any) error {
	w.Header().Set("Content-Type", "application/json")
	return json.NewEncoder(w).Encode(v)
}

func xmlEscape(s string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

// normalisePolicy compacts a JSON policy document, so the plan holds the
// document the way Terraform's jsonencode would.
func normalisePolicy(doc string) string {
	var v any
	if json.Unmarshal([]byte(doc), &v) != nil {
		return doc
	}
	b, _ := json.Marshal(v)
	return string(b)
}
