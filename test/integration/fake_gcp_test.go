//go:build integration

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

package integration

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strings"
	"sync"

	. "github.com/onsi/ginkgo/v2"
)

// fakeGCP is an in-memory stand-in for the parts of Google Cloud the GCS
// object client uses: the GCE metadata server (project ID and number), the
// Cloud Storage JSON API (buckets, bucket IAM policies, HMAC keys) and the IAM
// API (service accounts). No emulator covers bucket IAM, HMAC keys or service
// accounts, so this is a fake rather than a container.
//
// Like GCP, it accepts a project by either its ID or its number. Requests it
// doesn't implement get a 501 and are recorded in unhandled, so a client
// change that needs a new endpoint fails clearly.
type fakeGCP struct {
	*httptest.Server
	projectID  string
	projectNum string

	mu              sync.Mutex
	buckets         map[string]*fakeBucket
	serviceAccounts map[string]map[string]any // by email
	hmacKeys        map[string]string         // access ID -> service account email
	unhandled       []string
}

// fakeGCPTime is the creation and update time of everything the fake makes;
// the storage client parses these.
const fakeGCPTime = "2026-01-01T00:00:00Z"

type fakeBucket struct {
	bindings map[string][]string // role -> members
	etag     int
}

func newFakeGCP(projectID, projectNum string) *fakeGCP {
	f := &fakeGCP{
		projectID:       projectID,
		projectNum:      projectNum,
		buckets:         map[string]*fakeBucket{},
		serviceAccounts: map[string]map[string]any{},
		hmacKeys:        map[string]string{},
	}
	f.Server = httptest.NewServer(http.HandlerFunc(f.serve))
	return f
}

// metadataHost is the value for GCE_METADATA_HOST, which takes a host:port.
func (f *fakeGCP) metadataHost() string { return strings.TrimPrefix(f.URL, "http://") }

func (f *fakeGCP) isProject(p string) bool { return p == f.projectID || p == f.projectNum }

func (f *fakeGCP) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	path := r.URL.EscapedPath()
	switch {
	case strings.HasPrefix(path, "/computeMetadata/v1/"):
		f.serveMetadata(w, r, strings.TrimPrefix(path, "/computeMetadata/v1/"))
		return
	case strings.HasPrefix(path, "/storage/v1/"):
		if f.serveStorage(w, r, strings.Split(strings.TrimPrefix(path, "/storage/v1/"), "/")) {
			return
		}
	case strings.HasPrefix(path, "/v1/projects/"):
		if f.serveIAM(w, r, strings.Split(strings.TrimPrefix(path, "/v1/projects/"), "/")) {
			return
		}
	}
	route := r.Method + " " + path
	f.unhandled = append(f.unhandled, route)
	GinkgoWriter.Printf("fake GCP: unhandled %s\n", route)
	writeGCPError(w, http.StatusNotImplemented, "fake GCP does not implement "+route)
}

func (f *fakeGCP) serveMetadata(w http.ResponseWriter, r *http.Request, path string) {
	if r.Header.Get("Metadata-Flavor") != "Google" {
		http.Error(w, "missing Metadata-Flavor header", http.StatusForbidden)
		return
	}
	w.Header().Set("Metadata-Flavor", "Google")
	switch path {
	case "project/project-id":
		_, _ = fmt.Fprint(w, f.projectID)
	case "project/numeric-project-id":
		_, _ = fmt.Fprint(w, f.projectNum)
	case "universe/universe-domain":
		_, _ = fmt.Fprint(w, "googleapis.com")
	default:
		http.NotFound(w, r)
	}
}

// serveStorage handles b, b/{bucket}, b/{bucket}/iam and
// projects/{project}/hmacKeys.
func (f *fakeGCP) serveStorage(w http.ResponseWriter, r *http.Request, parts []string) bool {
	switch {
	case len(parts) <= 2 && parts[0] == "b":
		return f.serveBuckets(w, r, parts[1:])
	case len(parts) == 3 && parts[0] == "b" && parts[2] == "iam":
		return f.serveBucketIAM(w, r, parts[1])
	case len(parts) == 3 && parts[0] == "projects" && parts[2] == "hmacKeys" && r.Method == http.MethodPost:
		f.createHMACKey(w, parts[1], r.URL.Query().Get("serviceAccountEmail"))
		return true
	}
	return false
}

// serveBuckets lists and creates buckets, or with a name, deletes one.
func (f *fakeGCP) serveBuckets(w http.ResponseWriter, r *http.Request, name []string) bool {
	switch {
	case len(name) == 0 && r.Method == http.MethodGet:
		if !f.isProject(r.URL.Query().Get("project")) {
			writeGCPError(w, http.StatusForbidden, "unknown project")
			return true
		}
		names := make([]string, 0, len(f.buckets))
		for n := range f.buckets {
			names = append(names, n)
		}
		sort.Strings(names)
		items := make([]map[string]any, 0, len(names))
		for _, n := range names {
			items = append(items, bucketJSON(n))
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": items})
	case len(name) == 0 && r.Method == http.MethodPost:
		var body struct{ Name string }
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Name == "" {
			writeGCPError(w, http.StatusBadRequest, "bucket name required")
			return true
		}
		if !f.isProject(r.URL.Query().Get("project")) {
			writeGCPError(w, http.StatusForbidden, "unknown project")
			return true
		}
		if _, ok := f.buckets[body.Name]; ok {
			writeGCPError(w, http.StatusConflict, "bucket already exists")
			return true
		}
		f.buckets[body.Name] = &fakeBucket{bindings: map[string][]string{}, etag: 1}
		writeJSON(w, http.StatusOK, bucketJSON(body.Name))
	case len(name) == 1 && r.Method == http.MethodDelete:
		if _, ok := f.buckets[name[0]]; !ok {
			writeGCPError(w, http.StatusNotFound, "no such bucket")
			return true
		}
		delete(f.buckets, name[0])
		w.WriteHeader(http.StatusNoContent)
	default:
		return false
	}
	return true
}

// serveBucketIAM gets or replaces a bucket's IAM policy.
func (f *fakeGCP) serveBucketIAM(w http.ResponseWriter, r *http.Request, name string) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodPut {
		return false
	}
	b, ok := f.buckets[name]
	if !ok {
		writeGCPError(w, http.StatusNotFound, "no such bucket")
		return true
	}
	if r.Method == http.MethodPut {
		var body struct {
			Bindings []struct {
				Role    string   `json:"role"`
				Members []string `json:"members"`
			} `json:"bindings"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeGCPError(w, http.StatusBadRequest, err.Error())
			return true
		}
		b.bindings = map[string][]string{}
		for _, bind := range body.Bindings {
			b.bindings[bind.Role] = append(b.bindings[bind.Role], bind.Members...)
		}
		b.etag++
	}
	writeJSON(w, http.StatusOK, b.policyJSON(name))
	return true
}

// createHMACKey issues an HMAC key for an existing service account.
func (f *fakeGCP) createHMACKey(w http.ResponseWriter, project, email string) {
	if !f.isProject(project) {
		writeGCPError(w, http.StatusForbidden, "unknown project")
		return
	}
	if _, ok := f.serviceAccounts[email]; !ok {
		writeGCPError(w, http.StatusNotFound, "no such service account "+email)
		return
	}
	accessID := fmt.Sprintf("GOOG1E%04d", len(f.hmacKeys)+1)
	f.hmacKeys[accessID] = email
	writeJSON(w, http.StatusOK, map[string]any{
		"secret": "secret-" + accessID,
		"metadata": map[string]any{
			"id":                  f.projectID + "/" + accessID,
			"accessId":            accessID,
			"projectId":           f.projectID,
			"serviceAccountEmail": email,
			"state":               "ACTIVE",
			"timeCreated":         fakeGCPTime,
			"updated":             fakeGCPTime,
			"etag":                "CAE=",
		},
	})
}

// serveIAM handles projects/{project}/serviceAccounts and
// projects/{project}/serviceAccounts/{email}.
func (f *fakeGCP) serveIAM(w http.ResponseWriter, r *http.Request, parts []string) bool {
	if len(parts) < 2 || parts[1] != "serviceAccounts" {
		return false
	}
	if !f.isProject(parts[0]) {
		writeGCPError(w, http.StatusForbidden, "unknown project")
		return true
	}
	switch {
	case len(parts) == 2 && r.Method == http.MethodGet:
		emails := make([]string, 0, len(f.serviceAccounts))
		for e := range f.serviceAccounts {
			emails = append(emails, e)
		}
		sort.Strings(emails)
		accounts := make([]map[string]any, 0, len(emails))
		for _, e := range emails {
			accounts = append(accounts, f.serviceAccounts[e])
		}
		writeJSON(w, http.StatusOK, map[string]any{"accounts": accounts})
	case len(parts) == 2 && r.Method == http.MethodPost:
		var body struct {
			AccountID      string `json:"accountId"`
			ServiceAccount struct {
				DisplayName string `json:"displayName"`
			} `json:"serviceAccount"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.AccountID == "" {
			writeGCPError(w, http.StatusBadRequest, "accountId required")
			return true
		}
		email := body.AccountID + "@" + f.projectID + ".iam.gserviceaccount.com"
		if _, ok := f.serviceAccounts[email]; ok {
			writeGCPError(w, http.StatusConflict, "service account already exists")
			return true
		}
		sa := map[string]any{
			"name":        "projects/" + f.projectID + "/serviceAccounts/" + email,
			"projectId":   f.projectID,
			"email":       email,
			"displayName": body.ServiceAccount.DisplayName,
		}
		f.serviceAccounts[email] = sa
		writeJSON(w, http.StatusOK, sa)
	case len(parts) == 3 && r.Method == http.MethodDelete:
		email, _ := url.PathUnescape(parts[2])
		if _, ok := f.serviceAccounts[email]; !ok {
			writeGCPError(w, http.StatusNotFound, "no such service account")
			return true
		}
		delete(f.serviceAccounts, email)
		writeJSON(w, http.StatusOK, map[string]any{})
	default:
		return false
	}
	return true
}

// members returns the members bound to role on bucket.
func (f *fakeGCP) members(bucket, role string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if b, ok := f.buckets[bucket]; ok {
		return append([]string(nil), b.bindings[role]...)
	}
	return nil
}

func (f *fakeGCP) serviceAccountEmails() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, 0, len(f.serviceAccounts))
	for e := range f.serviceAccounts {
		out = append(out, e)
	}
	return out
}

func (f *fakeGCP) unhandledRequests() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.unhandled...)
}

func (b *fakeBucket) policyJSON(name string) map[string]any {
	roles := make([]string, 0, len(b.bindings))
	for r := range b.bindings {
		roles = append(roles, r)
	}
	sort.Strings(roles)
	bindings := make([]map[string]any, 0, len(roles))
	for _, r := range roles {
		bindings = append(bindings, map[string]any{"role": r, "members": b.bindings[r]})
	}
	return map[string]any{
		"resourceId": "projects/_/buckets/" + name,
		"bindings":   bindings,
		"etag":       fmt.Sprintf("CA%d", b.etag),
	}
}

func bucketJSON(name string) map[string]any {
	return map[string]any{
		"id": name, "name": name,
		"timeCreated": fakeGCPTime, "updated": fakeGCPTime,
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeGCPError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"error": map[string]any{"code": status, "message": msg}})
}
