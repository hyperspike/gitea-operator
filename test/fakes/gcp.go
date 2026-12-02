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

package fakes

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/onsi/ginkgo/v2"
)

// GCP is an in-memory stand-in for the parts of Google Cloud the GCS
// object client uses: the GCE metadata server (project ID and number), the
// Cloud Storage JSON API (buckets, bucket IAM policies, HMAC keys) and the IAM
// API (service accounts). No emulator covers bucket IAM, HMAC keys or service
// accounts, so this is a fake rather than a container.
//
// Like GCP, it pages service account listings, 20 a page by default, and
// object listings, 1000 a page, won't delete a bucket that holds any object
// generation, allows ten HMAC keys a service account, and deletes only
// inactive HMAC keys. It holds names to GCP's rules: service account IDs of 6
// to 30 characters, and bucket names of at most 63 characters without dots,
// since a name with dots needs a domain the project has verified.
//
// Like GCP, it accepts a project by either its ID or its number. Requests it
// doesn't implement get a 501 and are recorded in unhandled, so a client
// change that needs a new endpoint fails clearly.
type GCP struct {
	*httptest.Server
	projectID  string
	projectNum string

	mu              sync.Mutex
	buckets         map[string]*fakeBucket
	serviceAccounts map[string]map[string]any // by email
	hmacKeys        map[string]*fakeHMACKey   // by access ID
	hmacSeq         int
	unhandled       []string
}

const (
	gcpServiceAccountPageSize = 20
	gcsObjectPageSize         = 1000
	gcsMaxHMACKeys            = 10
	hmacActive                = "ACTIVE"
	hmacInactive              = "INACTIVE"
)

var (
	gcsBucketNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{1,61}[a-z0-9]$`)
	gcpAccountIDRE  = regexp.MustCompile(`^[a-z][a-z0-9-]{4,28}[a-z0-9]$`)
)

// fakeGCPTime is the creation and update time of everything the fake makes;
// the storage client parses these.
const fakeGCPTime = "2026-01-01T00:00:00Z"

type fakeHMACKey struct {
	email, state string
}

func (k *fakeHMACKey) metadata(projectID, accessID string) map[string]any {
	return map[string]any{
		"kind":                "storage#hmacKeyMetadata",
		"id":                  projectID + "/" + accessID,
		"accessId":            accessID,
		"projectId":           projectID,
		"serviceAccountEmail": k.email,
		"state":               k.state,
		"timeCreated":         fakeGCPTime,
		"updated":             fakeGCPTime,
		"etag":                "CAE=",
	}
}

type fakeBucket struct {
	bindings map[string][]string // role -> members
	etag     int
	objects  []fakeGCSObject // every generation, sorted by name then generation
	genSeq   int64
}

type fakeGCSObject struct {
	name       string
	generation int64
}

func NewGCP(projectID, projectNum string) *GCP {
	f := &GCP{
		projectID:       projectID,
		projectNum:      projectNum,
		buckets:         map[string]*fakeBucket{},
		serviceAccounts: map[string]map[string]any{},
		hmacKeys:        map[string]*fakeHMACKey{},
	}
	f.Server = httptest.NewServer(http.HandlerFunc(f.serve))
	return f
}

func (f *GCP) isProject(p string) bool { return p == f.projectID || p == f.projectNum }

func (f *GCP) serve(w http.ResponseWriter, r *http.Request) {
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
	ginkgo.GinkgoWriter.Printf("fake GCP: unhandled %s\n", route)
	writeGCPError(w, http.StatusNotImplemented, "fake GCP does not implement "+route)
}

func (f *GCP) serveMetadata(w http.ResponseWriter, r *http.Request, path string) {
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

// serveStorage handles b, b/{bucket}, b/{bucket}/iam, b/{bucket}/o,
// b/{bucket}/o/{object} and projects/{project}/hmacKeys.
func (f *GCP) serveStorage(w http.ResponseWriter, r *http.Request, parts []string) bool {
	switch {
	case len(parts) == 3 && parts[0] == "b" && parts[2] == "o" && r.Method == http.MethodGet:
		f.listObjects(w, r, parts[1])
		return true
	case len(parts) == 4 && parts[0] == "b" && parts[2] == "o" && r.Method == http.MethodDelete:
		f.serveDeleteObject(w, r, parts[1], parts[3])
		return true
	case len(parts) <= 2 && parts[0] == "b":
		return f.serveBuckets(w, r, parts[1:])
	case len(parts) == 3 && parts[0] == "b" && parts[2] == "iam":
		return f.serveBucketIAM(w, r, parts[1])
	case len(parts) == 3 && parts[0] == "projects" && parts[2] == "hmacKeys" && r.Method == http.MethodPost:
		f.createHMACKey(w, parts[1], r.URL.Query().Get("serviceAccountEmail"))
		return true
	case len(parts) == 3 && parts[0] == "projects" && parts[2] == "hmacKeys" && r.Method == http.MethodGet:
		f.listHMACKeys(w, parts[1], r.URL.Query().Get("serviceAccountEmail"))
		return true
	case len(parts) == 4 && parts[0] == "projects" && parts[2] == "hmacKeys" &&
		(r.Method == http.MethodPut || r.Method == http.MethodDelete):
		f.changeHMACKey(w, r, parts[1], parts[3])
		return true
	}
	return false
}

// serveBuckets lists and creates buckets, or with a name, deletes one.
func (f *GCP) serveBuckets(w http.ResponseWriter, r *http.Request, name []string) bool {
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
		if strings.Contains(body.Name, ".") {
			writeGCPError(w, http.StatusForbidden, "The bucket you tried to create requires domain ownership verification.")
			return true
		}
		if !gcsBucketNameRE.MatchString(body.Name) {
			writeGCPError(w, http.StatusBadRequest, "Invalid bucket name: '"+body.Name+"'")
			return true
		}
		if _, ok := f.buckets[body.Name]; ok {
			writeGCPError(w, http.StatusConflict, "bucket already exists")
			return true
		}
		f.buckets[body.Name] = &fakeBucket{bindings: map[string][]string{}, etag: 1}
		writeJSON(w, http.StatusOK, bucketJSON(body.Name))
	case len(name) == 1 && r.Method == http.MethodDelete:
		b, ok := f.buckets[name[0]]
		if !ok {
			writeGCPError(w, http.StatusNotFound, "no such bucket")
			return true
		}
		if len(b.objects) > 0 {
			writeGCPError(w, http.StatusConflict, "the bucket you tried to delete is not empty")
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
func (f *GCP) serveBucketIAM(w http.ResponseWriter, r *http.Request, name string) bool {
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

// listObjects lists a bucket's objects, every generation with versions=true
// or else the latest of each, a page at a time. As with GCS, the page token
// is a position (the last name and generation listed), not an offset, so a
// listing carries on correctly while the client deletes what it has seen.
func (f *GCP) listObjects(w http.ResponseWriter, r *http.Request, bucket string) {
	b, ok := f.buckets[bucket]
	if !ok {
		writeGCPError(w, http.StatusNotFound, "no such bucket")
		return
	}
	q := r.URL.Query()
	versions, _ := strconv.ParseBool(q.Get("versions"))
	var objs []fakeGCSObject
	for i, o := range b.objects {
		latest := i+1 == len(b.objects) || b.objects[i+1].name != o.name
		if latest || versions {
			objs = append(objs, o)
		}
	}
	start := 0
	if tok := q.Get("pageToken"); tok != "" {
		name, gen, _ := strings.Cut(tok, "\n")
		after := fakeGCSObject{name, 0}
		after.generation, _ = strconv.ParseInt(gen, 10, 64)
		start = sort.Search(len(objs), func(i int) bool { return after.less(objs[i]) })
	}
	size := gcsObjectPageSize
	if n, err := strconv.Atoi(q.Get("maxResults")); err == nil && n > 0 {
		size = n
	}
	end := min(start+size, len(objs))
	next := ""
	if end < len(objs) {
		last := objs[end-1]
		next = last.name + "\n" + strconv.FormatInt(last.generation, 10)
	}
	items := make([]map[string]any, 0, end-start)
	for _, o := range objs[start:end] {
		items = append(items, map[string]any{
			"kind": "storage#object", "bucket": bucket, "name": o.name,
			"generation": strconv.FormatInt(o.generation, 10), "size": "1",
			"timeCreated": fakeGCPTime, "updated": fakeGCPTime,
		})
	}
	resp := map[string]any{"kind": "storage#objects", "items": items}
	if next != "" {
		resp["nextPageToken"] = next
	}
	writeJSON(w, http.StatusOK, resp)
}

// serveDeleteObject deletes one generation of an object, or its latest without a
// generation.
func (f *GCP) serveDeleteObject(w http.ResponseWriter, r *http.Request, bucket, escapedName string) {
	b, ok := f.buckets[bucket]
	if !ok {
		writeGCPError(w, http.StatusNotFound, "no such bucket")
		return
	}
	name, _ := url.PathUnescape(escapedName)
	gen, _ := strconv.ParseInt(r.URL.Query().Get("generation"), 10, 64)
	idx := -1
	for i, o := range b.objects {
		if o.name == name && (gen == 0 || o.generation == gen) {
			idx = i
		}
	}
	if idx < 0 {
		writeGCPError(w, http.StatusNotFound, "no such object")
		return
	}
	b.objects = append(b.objects[:idx], b.objects[idx+1:]...)
	w.WriteHeader(http.StatusNoContent)
}

// AddObjects adds a generation of n objects to bucket; calling it again adds
// noncurrent generations, as in a bucket with object versioning.
func (f *GCP) AddObjects(bucket string, n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	b := f.buckets[bucket]
	for i := range n {
		b.genSeq++
		b.objects = append(b.objects, fakeGCSObject{fmt.Sprintf("obj/%05d", i), b.genSeq})
	}
	sort.Slice(b.objects, func(i, j int) bool { return b.objects[i].less(b.objects[j]) })
}

func (o fakeGCSObject) less(p fakeGCSObject) bool {
	return o.name < p.name || (o.name == p.name && o.generation < p.generation)
}

// AddServiceAccounts adds service accounts the operator didn't create, as in
// a shared project. Their emails start "ext-", so they list before the
// operator's "gitea-" accounts.
func (f *GCP) AddServiceAccounts(n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range n {
		email := fmt.Sprintf("ext-sa-%03d@%s.iam.gserviceaccount.com", i, f.projectID)
		f.serviceAccounts[email] = map[string]any{
			"name":        "projects/" + f.projectID + "/serviceAccounts/" + email,
			"projectId":   f.projectID,
			"email":       email,
			"displayName": fmt.Sprintf("ext-sa-%03d", i),
		}
	}
}

// pageWindow returns the [start, end) window of n items for a list call with
// pageToken and pageSize, and the token for the next page, or "" on the last.
// Tokens are offsets, which is enough for service accounts, as the client
// doesn't change them while it pages.
func pageWindow(n int, pageToken, pageSize string, defaultSize int) (start, end int, next string) {
	start, _ = strconv.Atoi(pageToken)
	size := defaultSize
	if s, err := strconv.Atoi(pageSize); err == nil && s > 0 {
		size = s
	}
	start = min(start, n)
	end = min(start+size, n)
	if end < n {
		next = strconv.Itoa(end)
	}
	return start, end, next
}

// createHMACKey issues an HMAC key for an existing service account.
func (f *GCP) createHMACKey(w http.ResponseWriter, project, email string) {
	if !f.isProject(project) {
		writeGCPError(w, http.StatusForbidden, "unknown project")
		return
	}
	if _, ok := f.serviceAccounts[email]; !ok {
		writeGCPError(w, http.StatusNotFound, "no such service account "+email)
		return
	}
	if len(f.hmacKeysOf(email)) >= gcsMaxHMACKeys {
		writeGCPError(w, http.StatusBadRequest, "the service account has reached its limit of HMAC keys")
		return
	}
	f.hmacSeq++
	accessID := fmt.Sprintf("GOOG1E%04d", f.hmacSeq)
	key := &fakeHMACKey{email: email, state: hmacActive}
	f.hmacKeys[accessID] = key
	writeJSON(w, http.StatusOK, map[string]any{
		"secret":   "secret-" + accessID,
		"metadata": key.metadata(f.projectID, accessID),
	})
}

// hmacKeysOf returns the access IDs of a service account's keys, sorted.
func (f *GCP) hmacKeysOf(email string) []string {
	var ids []string
	for id, k := range f.hmacKeys {
		if email == "" || k.email == email {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids
}

// listHMACKeys lists the project's HMAC keys, or a service account's.
func (f *GCP) listHMACKeys(w http.ResponseWriter, project, email string) {
	if !f.isProject(project) {
		writeGCPError(w, http.StatusForbidden, "unknown project")
		return
	}
	items := []map[string]any{}
	for _, id := range f.hmacKeysOf(email) {
		items = append(items, f.hmacKeys[id].metadata(f.projectID, id))
	}
	writeJSON(w, http.StatusOK, map[string]any{"kind": "storage#hmacKeysMetadata", "items": items})
}

// changeHMACKey updates a key's state, or deletes it. As in GCS, only an
// inactive key can be deleted.
func (f *GCP) changeHMACKey(w http.ResponseWriter, r *http.Request, project, accessID string) {
	key, ok := f.hmacKeys[accessID]
	if !f.isProject(project) || !ok {
		writeGCPError(w, http.StatusNotFound, "no such HMAC key")
		return
	}
	if r.Method == http.MethodDelete {
		if key.state != hmacInactive {
			writeGCPError(w, http.StatusBadRequest, "only an inactive HMAC key can be deleted")
			return
		}
		delete(f.hmacKeys, accessID)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	var body struct {
		State string `json:"state"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil ||
		(body.State != hmacActive && body.State != hmacInactive) {
		writeGCPError(w, http.StatusBadRequest, "state must be ACTIVE or INACTIVE")
		return
	}
	key.state = body.State
	writeJSON(w, http.StatusOK, key.metadata(f.projectID, accessID))
}

// HmacKeyCount returns how many HMAC keys a service account has, or with ""
// the whole project.
func (f *GCP) HmacKeyCount(email string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.hmacKeysOf(email))
}

// serveIAM handles projects/{project}/serviceAccounts and
// projects/{project}/serviceAccounts/{email}.
func (f *GCP) serveIAM(w http.ResponseWriter, r *http.Request, parts []string) bool {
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
		q := r.URL.Query()
		start, end, next := pageWindow(len(emails), q.Get("pageToken"), q.Get("pageSize"), gcpServiceAccountPageSize)
		accounts := make([]map[string]any, 0, end-start)
		for _, e := range emails[start:end] {
			accounts = append(accounts, f.serviceAccounts[e])
		}
		resp := map[string]any{"accounts": accounts}
		if next != "" {
			resp["nextPageToken"] = next
		}
		writeJSON(w, http.StatusOK, resp)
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
		if !gcpAccountIDRE.MatchString(body.AccountID) {
			writeGCPError(w, http.StatusBadRequest,
				"accountId must be 6 to 30 characters matching ^[a-z](?:[-a-z0-9]{4,28}[a-z0-9])$")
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

// Members returns the members bound to role on bucket.
func (f *GCP) Members(bucket, role string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if b, ok := f.buckets[bucket]; ok {
		return append([]string(nil), b.bindings[role]...)
	}
	return nil
}

// BucketNames returns the names of the buckets, sorted.
func (f *GCP) BucketNames() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	names := make([]string, 0, len(f.buckets))
	for n := range f.buckets {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

func (f *GCP) ServiceAccountEmails() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, 0, len(f.serviceAccounts))
	for e := range f.serviceAccounts {
		out = append(out, e)
	}
	return out
}

func (f *GCP) UnhandledRequests() []string {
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
