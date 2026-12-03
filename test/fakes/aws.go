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
	"bytes"
	"cmp"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/onsi/ginkgo/v2"
)

const (
	fakeAWSAccount = "123456789012"
	fakeAWSTime    = "2026-01-01T00:00:00Z"
	iamXMLNS       = "https://iam.amazonaws.com/doc/2010-05-08/"
	s3XMLNS        = "http://s3.amazonaws.com/doc/2006-03-01/"

	// Page sizes and limits of the real services.
	iamDefaultMaxItems     = 100
	s3MaxKeys              = 1000
	iamMaxAccessKeys       = 2
	iamMaxPolicyVersions   = 5
	s3UnversionedVersionID = "null"

	s3MalformedXML      = "MalformedXML"
	s3VersioningEnabled = "Enabled"
	kmsEnabled          = "Enabled"
	kmsErrorType        = "__type"
	kmsErrorMessage     = "message"
)

// AWS is an in-memory S3 and IAM, reached through AWS_ENDPOINT_URL like
// any S3-compatible endpoint. It models the behaviour of the real services
// that the AWS object client has to cope with and an emulator doesn't make
// easy to reach:
//
//   - IAM lists return at most 100 items a page by default, and S3 object
//     version listings 1000, with a marker for the rest.
//
//   - ListPolicies without a scope lists AWS managed policies as well as the
//     account's own; the fake holds 150 of them.
//
//   - A user can hold at most two access keys, and a policy five versions.
//
//   - A user with keys or attached policies, an attached policy, a policy
//     with non-default versions, or a bucket holding any object version or
//     delete marker can't be deleted.
//
//   - Bucket names are 3 to 63 lowercase letters, digits, dots and hyphens,
//     and IAM user names at most 64 characters.
//
//   - In a versioned bucket, deleting an object without a version ID adds a
//     delete marker and keeps the object's versions.
//
//   - us-east-1 is not a valid CreateBucket LocationConstraint; buckets there
//     are created without one. Elsewhere, the constraint must match the
//     region the request is signed for.
//
//   - KMS keys are found by ID, ARN or alias, and S3 refuses default
//     encryption with a key that doesn't exist or isn't enabled.
//
//   - A bucket's settings (public access block, versioning, encryption,
//     policy, lifecycle and tags) are kept as the XML or JSON sent, and
//     enabling versioning makes deletes leave delete markers.
//
// FailNext makes the next call of an action fail with a given error, for
// testing how the client handles it. Requests it doesn't implement get a 501
// and are recorded, so a client change that needs a new call fails clearly.
type AWS struct {
	*httptest.Server

	mu        sync.Mutex
	buckets   map[string]*fakeS3Bucket
	users     []*fakeIAMUser
	policies  []*fakeIAMPolicy
	keyCount  int
	failures  map[string]fakeAWSError
	unhandled []string
	kmsKeys   map[string]*fakeKMSKey // by key ID
	aliases   map[string]string      // alias name to key ID
}

type fakeKMSKey struct {
	id, arn, state string
	rotation       bool
}

type fakeIAMUser struct {
	name     string
	keys     []string
	attached []string // policy ARNs
}

type fakeIAMPolicy struct {
	name, arn      string
	awsManaged     bool
	attachments    int
	versions       []fakePolicyVersion
	defaultVersion string
	versionSeq     int
}

type fakePolicyVersion struct{ id, document string }

// addVersion adds a policy version, the default if it is the first or
// setDefault is true.
func (p *fakeIAMPolicy) addVersion(document string, setDefault bool) fakePolicyVersion {
	p.versionSeq++
	v := fakePolicyVersion{fmt.Sprintf("v%d", p.versionSeq), document}
	p.versions = append(p.versions, v)
	if setDefault || len(p.versions) == 1 {
		p.defaultVersion = v.id
	}
	return v
}

func (p *fakeIAMPolicy) version(id string) (fakePolicyVersion, bool) {
	for _, v := range p.versions {
		if v.id == id {
			return v, true
		}
	}
	return fakePolicyVersion{}, false
}

// fakeS3Bucket holds every object version and delete marker in a bucket,
// sorted by key and version ID, the order ListObjectVersions pages through.
type fakeS3Bucket struct {
	versioned  bool
	entries    []fakeS3Entry
	versionSeq int
	failKeys   map[string]bool   // keys DeleteObjects reports as failed
	config     map[string]string // subresource ("versioning", ...) to the body set
}

type fakeS3Entry struct {
	key, versionID string
	deleteMarker   bool
}

type fakeAWSError struct {
	status  int
	code    string
	message string
}

func NewAWS() *AWS {
	f := &AWS{
		buckets: map[string]*fakeS3Bucket{}, failures: map[string]fakeAWSError{},
		kmsKeys: map[string]*fakeKMSKey{}, aliases: map[string]string{},
	}
	for i := range 150 {
		name := fmt.Sprintf("AWSManagedPolicy%03d", i)
		p := &fakeIAMPolicy{name: name, arn: "arn:aws:iam::aws:policy/" + name, awsManaged: true}
		p.addVersion("{}", true)
		f.policies = append(f.policies, p)
	}
	f.Server = httptest.NewServer(http.HandlerFunc(f.serve))
	return f
}

// FailNext makes the next call of action ("CreateAccessKey", "DeleteBucket",
// ...) fail with code and HTTP status.
func (f *AWS) FailNext(action string, status int, code string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failures[action] = fakeAWSError{status, code, "injected by the test"}
}

// AddUsers adds IAM users the operator didn't create, as in a shared account.
func (f *AWS) AddUsers(n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range n {
		f.users = append(f.users, &fakeIAMUser{name: fmt.Sprintf("other-user-%03d", i)})
	}
}

// AddObjects puts n objects in bucket. In a versioned bucket, adding objects
// that exist adds a new version of each.
func (f *AWS) AddObjects(bucket string, n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	b := f.buckets[bucket]
	for i := range n {
		b.put(fmt.Sprintf("obj/%05d", i), false)
	}
	b.sort()
}

// DeleteObject deletes key from bucket as a DeleteObject without a version ID
// would: a versioned bucket gets a delete marker.
func (f *AWS) DeleteObject(bucket, key string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.buckets[bucket].deleteLatest(key)
}

// EnableVersioning turns on versioning for bucket.
func (f *AWS) EnableVersioning(bucket string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.buckets[bucket].versioned = true
}

// FailDeleteKey sets whether DeleteObjects reports key in bucket as failed.
func (f *AWS) FailDeleteKey(bucket, key string, fail bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.buckets[bucket].failKeys[key] = fail
}

// ObjectEntries returns how many object versions and delete markers bucket
// holds.
func (f *AWS) ObjectEntries(bucket string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	if b, ok := f.buckets[bucket]; ok {
		return len(b.entries)
	}
	return 0
}

func (f *AWS) BucketNames() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	names := make([]string, 0, len(f.buckets))
	for n := range f.buckets {
		names = append(names, n)
	}
	slices.Sort(names)
	return names
}

func (f *AWS) user(name string) *fakeIAMUser {
	for _, u := range f.users {
		if u.name == name {
			return u
		}
	}
	return nil
}

// UserState returns how many access keys and attached policies a user has,
// and whether it exists.
func (f *AWS) UserState(name string) (keys, attached int, exists bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	u := f.user(name)
	if u == nil {
		return 0, 0, false
	}
	return len(u.keys), len(u.attached), true
}

// LocalPolicies returns the names of the account's own policies.
func (f *AWS) LocalPolicies() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, p := range f.policies {
		if !p.awsManaged {
			out = append(out, p.name)
		}
	}
	return out
}

// PolicyDocument returns the default version's document of the account's
// policy named name, and how many versions the policy has.
func (f *AWS) PolicyDocument(name string) (string, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, p := range f.policies {
		if !p.awsManaged && p.name == name {
			v, _ := p.version(p.defaultVersion)
			return v.document, len(p.versions)
		}
	}
	return "", 0
}

func (f *AWS) UnhandledRequests() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.unhandled...)
}

func (f *AWS) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	defer f.mu.Unlock()

	if target, ok := strings.CutPrefix(r.Header.Get("X-Amz-Target"), "TrentService."); ok {
		f.serveKMS(w, r, target, body)
		return
	}
	if r.Method == http.MethodPost && r.URL.Path == "/" {
		form, err := url.ParseQuery(string(body))
		if err == nil && form.Get("Action") != "" {
			f.serveIAM(w, form)
			return
		}
	}
	if !f.serveS3(w, r, body) {
		route := r.Method + " " + r.URL.RequestURI()
		f.unhandled = append(f.unhandled, route)
		ginkgo.GinkgoWriter.Printf("fake AWS: unhandled %s\n", route)
		writeS3Error(w, fakeAWSError{http.StatusNotImplemented, "NotImplemented", "fake AWS does not implement " + route})
	}
}

// takeFailure returns and clears an injected failure for action.
func (f *AWS) takeFailure(action string) (fakeAWSError, bool) {
	e, ok := f.failures[action]
	delete(f.failures, action)
	return e, ok
}

// --- S3 ---

// serveS3 handles path-style and virtual-hosted requests for ListBuckets,
// CreateBucket, DeleteBucket, ListObjectVersions and DeleteObjects.
func (f *AWS) serveS3(w http.ResponseWriter, r *http.Request, body []byte) bool {
	bucket, key := "", ""
	path := strings.TrimPrefix(r.URL.Path, "/")
	if host, _, _ := strings.Cut(r.Host, ":"); strings.Count(host, ".") > 0 && !isIPv4(host) {
		// Virtual-hosted style: <bucket>.<endpoint host>.
		bucket = strings.SplitN(host, ".", 2)[0]
		key = path
	} else if path != "" {
		parts := strings.SplitN(path, "/", 2)
		bucket = parts[0]
		if len(parts) == 2 {
			key = parts[1]
		}
	}

	query := r.URL.Query()
	sub := bucketSubresource(query)
	action := s3Action(r.Method, bucket, key, sub, query)
	if action == "" {
		return false
	}
	if e, ok := f.takeFailure(action); ok {
		writeS3Error(w, e)
		return true
	}

	b, exists := f.buckets[bucket]
	if !exists && action != "ListBuckets" && action != "CreateBucket" {
		writeS3Error(w, fakeAWSError{http.StatusNotFound, "NoSuchBucket", "no such bucket"})
		return true
	}
	switch action {
	case "ListBuckets":
		f.listBuckets(w)
	case "CreateBucket":
		f.createBucket(w, bucket, signingRegion(r), body)
	case "DeleteBucket":
		if len(b.entries) > 0 {
			writeS3Error(w, fakeAWSError{http.StatusConflict, "BucketNotEmpty", "the bucket is not empty"})
			return true
		}
		delete(f.buckets, bucket)
		w.WriteHeader(http.StatusNoContent)
	case "ListObjectVersions":
		b.listVersions(w, bucket, query)
	case "DeleteObjects":
		b.deleteObjects(w, body)
	default:
		if e, ok := f.putBucketConfig(b, sub, body); ok {
			writeS3Error(w, e)
			return true
		}
		w.WriteHeader(http.StatusOK)
	}
	return true
}

// s3Action names the S3 operation a request is, or "" for one the fake
// doesn't implement.
func s3Action(method, bucket, key, sub string, query url.Values) string {
	switch {
	case key == "" && method == http.MethodPut && sub != "":
		return "PutBucket:" + sub
	case bucket == "" && method == http.MethodGet:
		return "ListBuckets"
	case key == "" && method == http.MethodPut:
		return "CreateBucket"
	case key == "" && method == http.MethodDelete:
		return "DeleteBucket"
	case key == "" && method == http.MethodGet && query.Has("versions"):
		return "ListObjectVersions"
	case key == "" && method == http.MethodPost && query.Has("delete"):
		return "DeleteObjects"
	}
	return ""
}

// bucketSubresources are the bucket settings the fake keeps.
var bucketSubresources = []string{"publicAccessBlock", "versioning", "encryption", "policy", "lifecycle", "tagging"}

// bucketSubresource is the bucket setting a request addresses, if any.
func bucketSubresource(query url.Values) string {
	for _, sub := range bucketSubresources {
		if query.Has(sub) {
			return sub
		}
	}
	return ""
}

// putBucketConfig keeps a bucket setting, checking the ones whose effect the
// fake models.
func (f *AWS) putBucketConfig(b *fakeS3Bucket, sub string, body []byte) (fakeAWSError, bool) {
	switch sub {
	case "versioning":
		var v struct{ Status string }
		if err := xml.Unmarshal(body, &v); err != nil {
			return fakeAWSError{http.StatusBadRequest, s3MalformedXML, err.Error()}, true
		}
		b.versioned = v.Status == s3VersioningEnabled
	case "encryption":
		var c struct {
			Rule []struct {
				ApplyServerSideEncryptionByDefault struct{ SSEAlgorithm, KMSMasterKeyID string }
			}
		}
		if err := xml.Unmarshal(body, &c); err != nil {
			return fakeAWSError{http.StatusBadRequest, s3MalformedXML, err.Error()}, true
		}
		for _, rule := range c.Rule {
			if id := rule.ApplyServerSideEncryptionByDefault.KMSMasterKeyID; id != "" {
				if k := f.kmsKey(id); k == nil || k.state != kmsEnabled {
					return fakeAWSError{http.StatusBadRequest, "KMS.NotFoundException", "key " + id + " is not usable"}, true
				}
			}
		}
	}
	b.config[sub] = string(body)
	return fakeAWSError{}, false
}

// BucketConfig returns the body that last set a bucket's setting ("versioning",
// "encryption", ...), or "" when it was never set.
func (f *AWS) BucketConfig(bucket, sub string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if b, ok := f.buckets[bucket]; ok {
		return b.config[sub]
	}
	return ""
}

// --- KMS ---

// kmsKey finds a key by ID, ARN or alias.
func (f *AWS) kmsKey(id string) *fakeKMSKey {
	if k, ok := f.kmsKeys[id]; ok {
		return k
	}
	if target, ok := f.aliases[id]; ok {
		return f.kmsKeys[target]
	}
	for _, k := range f.kmsKeys {
		if k.arn == id {
			return k
		}
	}
	return nil
}

// KMSKeyState returns the state ("Enabled", "PendingDeletion") and rotation
// of the key an ID, ARN or alias names, or "" when there is none.
func (f *AWS) KMSKeyState(id string) (state string, rotation bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if k := f.kmsKey(id); k != nil {
		return k.state, k.rotation
	}
	return "", false
}

// serveKMS answers the JSON 1.1 KMS operations the object client uses.
func (f *AWS) serveKMS(w http.ResponseWriter, r *http.Request, op string, body []byte) {
	var in struct {
		KeyID       string `json:"KeyId"`
		TargetKeyID string `json:"TargetKeyId"`
		AliasName   string
	}
	_ = json.Unmarshal(body, &in)
	reply := func(status int, v any) {
		w.Header().Set("Content-Type", "application/x-amz-json-1.1")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	notFound := func(id string) {
		reply(http.StatusBadRequest, map[string]string{
			kmsErrorType: "NotFoundException", kmsErrorMessage: id + " is not found.",
		})
	}
	metadata := func(k *fakeKMSKey) map[string]any {
		return map[string]any{"KeyMetadata": map[string]any{
			"KeyId": k.id, "Arn": k.arn, "KeyState": k.state, "Enabled": k.state == kmsEnabled,
			"KeyManager": "CUSTOMER", "KeyUsage": "ENCRYPT_DECRYPT", "KeySpec": "SYMMETRIC_DEFAULT",
		}}
	}
	if e, ok := f.takeFailure(op); ok {
		reply(e.status, map[string]string{kmsErrorType: e.code, kmsErrorMessage: e.message})
		return
	}
	switch op {
	case "DescribeKey":
		k := f.kmsKey(in.KeyID)
		if k == nil {
			notFound(in.KeyID)
			return
		}
		reply(http.StatusOK, metadata(k))
	case "CreateKey":
		id := fmt.Sprintf("00000000-0000-0000-0000-%012d", len(f.kmsKeys)+1)
		arn := "arn:aws:kms:" + signingRegion(r) + ":" + fakeAWSAccount + ":key/" + id
		k := &fakeKMSKey{id: id, arn: arn, state: kmsEnabled}
		f.kmsKeys[id] = k
		reply(http.StatusOK, metadata(k))
	case "EnableKeyRotation":
		k := f.kmsKey(in.KeyID)
		if k == nil {
			notFound(in.KeyID)
			return
		}
		k.rotation = true
		reply(http.StatusOK, map[string]any{})
	case "CreateAlias":
		if _, taken := f.aliases[in.AliasName]; taken {
			reply(http.StatusBadRequest, map[string]string{
				kmsErrorType: "AlreadyExistsException", kmsErrorMessage: in.AliasName,
			})
			return
		}
		k := f.kmsKey(in.TargetKeyID)
		if k == nil {
			notFound(in.TargetKeyID)
			return
		}
		f.aliases[in.AliasName] = k.id
		reply(http.StatusOK, map[string]any{})
	case "ScheduleKeyDeletion":
		k := f.kmsKey(in.KeyID)
		if k == nil {
			notFound(in.KeyID)
			return
		}
		if k.state == "PendingDeletion" {
			reply(http.StatusBadRequest, map[string]string{
				kmsErrorType: "KMSInvalidStateException", kmsErrorMessage: "pending deletion",
			})
			return
		}
		k.state = "PendingDeletion"
		reply(http.StatusOK, map[string]any{"KeyId": k.id, "KeyState": k.state})
	case "DeleteAlias":
		if _, ok := f.aliases[in.AliasName]; !ok {
			notFound(in.AliasName)
			return
		}
		delete(f.aliases, in.AliasName)
		reply(http.StatusOK, map[string]any{})
	default:
		route := "KMS " + op
		f.unhandled = append(f.unhandled, route)
		ginkgo.GinkgoWriter.Printf("fake AWS: unhandled %s\n", route)
		reply(http.StatusBadRequest, map[string]string{
			kmsErrorType: "UnsupportedOperation", kmsErrorMessage: "fake AWS does not implement " + route,
		})
	}
}

func (f *AWS) listBuckets(w http.ResponseWriter) {
	type b struct {
		Name         string `xml:"Name"`
		CreationDate string `xml:"CreationDate"`
	}
	var out struct {
		XMLName xml.Name `xml:"ListAllMyBucketsResult"`
		XMLNS   string   `xml:"xmlns,attr"`
		Buckets []b      `xml:"Buckets>Bucket"`
	}
	out.XMLNS = s3XMLNS
	names := make([]string, 0, len(f.buckets))
	for n := range f.buckets {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range names {
		out.Buckets = append(out.Buckets, b{n, fakeAWSTime})
	}
	writeXML(w, http.StatusOK, out)
}

// createBucket creates bucket in region, the one the request was signed for.
// body is the optional CreateBucketConfiguration.
func (f *AWS) createBucket(w http.ResponseWriter, bucket, region string, body []byte) {
	var cfg struct {
		LocationConstraint string `xml:"LocationConstraint"`
	}
	if len(body) > 0 {
		if err := xml.Unmarshal(body, &cfg); err != nil {
			writeS3Error(w, fakeAWSError{http.StatusBadRequest, s3MalformedXML, err.Error()})
			return
		}
	}
	if cfg.LocationConstraint == "us-east-1" {
		writeS3Error(w, fakeAWSError{http.StatusBadRequest, "InvalidLocationConstraint",
			"The specified location-constraint is not valid"})
		return
	}
	if !s3BucketNameRE.MatchString(bucket) || strings.Contains(bucket, "..") {
		writeS3Error(w, fakeAWSError{http.StatusBadRequest, "InvalidBucketName", "The specified bucket is not valid."})
		return
	}
	if region != "us-east-1" && cfg.LocationConstraint != region {
		writeS3Error(w, fakeAWSError{http.StatusBadRequest, "IllegalLocationConstraintException",
			"The location constraint is incompatible for the region specific endpoint this request was sent to"})
		return
	}
	if _, ok := f.buckets[bucket]; ok {
		writeS3Error(w, fakeAWSError{http.StatusConflict, "BucketAlreadyOwnedByYou", "bucket exists"})
		return
	}
	f.buckets[bucket] = &fakeS3Bucket{failKeys: map[string]bool{}, config: map[string]string{}}
	w.Header().Set("Location", "/"+bucket)
	w.WriteHeader(http.StatusOK)
}

// put adds an object version, or a delete marker. An unversioned bucket
// holds one version of a key, with the ID "null", which a put replaces.
// Callers sort the bucket afterwards.
func (b *fakeS3Bucket) put(key string, deleteMarker bool) {
	id := s3UnversionedVersionID
	if b.versioned {
		b.versionSeq++
		id = fmt.Sprintf("v%08d", b.versionSeq)
	} else {
		b.entries = removeFunc(b.entries, func(e fakeS3Entry) bool { return e.key == key })
		if deleteMarker {
			return
		}
	}
	b.entries = append(b.entries, fakeS3Entry{key, id, deleteMarker})
}

// deleteLatest deletes key without a version ID.
func (b *fakeS3Bucket) deleteLatest(key string) {
	b.put(key, true)
	b.sort()
}

// deleteVersion permanently deletes one version or delete marker.
func (b *fakeS3Bucket) deleteVersion(key, id string) {
	b.entries = removeFunc(b.entries, func(e fakeS3Entry) bool { return e.key == key && e.versionID == id })
}

func (b *fakeS3Bucket) sort() {
	slices.SortFunc(b.entries, fakeS3Entry.compare)
}

func (e fakeS3Entry) compare(o fakeS3Entry) int {
	return cmp.Or(cmp.Compare(e.key, o.key), cmp.Compare(e.versionID, o.versionID))
}

// listVersions pages through the bucket's versions and delete markers. The
// key and version ID markers are compared, not looked up, so a listing
// carries on correctly while the client deletes what it has seen.
func (b *fakeS3Bucket) listVersions(w http.ResponseWriter, bucket string, query url.Values) {
	marker := fakeS3Entry{key: query.Get("key-marker"), versionID: query.Get("version-id-marker")}
	start := 0
	if marker.key != "" {
		if marker.versionID == "" {
			// After every version of the marker key.
			marker.versionID = "\xff"
		}
		var found bool
		if start, found = slices.BinarySearchFunc(b.entries, marker, fakeS3Entry.compare); found {
			start++
		}
	}
	end := min(start+s3MaxKeys, len(b.entries))

	type version struct {
		Key          string `xml:"Key"`
		VersionID    string `xml:"VersionId"`
		IsLatest     bool   `xml:"IsLatest"`
		LastModified string `xml:"LastModified"`
		Size         int    `xml:"Size,omitempty"`
	}
	var out struct {
		XMLName             xml.Name  `xml:"ListVersionsResult"`
		XMLNS               string    `xml:"xmlns,attr"`
		Name                string    `xml:"Name"`
		MaxKeys             int       `xml:"MaxKeys"`
		IsTruncated         bool      `xml:"IsTruncated"`
		NextKeyMarker       string    `xml:"NextKeyMarker,omitempty"`
		NextVersionIDMarker string    `xml:"NextVersionIdMarker,omitempty"`
		Versions            []version `xml:"Version"`
		DeleteMarkers       []version `xml:"DeleteMarker"`
	}
	out.XMLNS, out.Name, out.MaxKeys = s3XMLNS, bucket, s3MaxKeys
	for i, e := range b.entries[start:end] {
		latest := start+i+1 == len(b.entries) || b.entries[start+i+1].key != e.key
		v := version{Key: e.key, VersionID: e.versionID, IsLatest: latest, LastModified: fakeAWSTime}
		if e.deleteMarker {
			out.DeleteMarkers = append(out.DeleteMarkers, v)
		} else {
			v.Size = 1
			out.Versions = append(out.Versions, v)
		}
	}
	if end < len(b.entries) {
		last := b.entries[end-1]
		out.IsTruncated = true
		out.NextKeyMarker, out.NextVersionIDMarker = last.key, last.versionID
	}
	writeXML(w, http.StatusOK, out)
}

// deleteObjects handles a DeleteObjects request: up to 1000 keys, each with
// an optional version ID. Failures are reported per key in the response.
func (b *fakeS3Bucket) deleteObjects(w http.ResponseWriter, body []byte) {
	var req struct {
		Quiet   bool `xml:"Quiet"`
		Objects []struct {
			Key       string `xml:"Key"`
			VersionID string `xml:"VersionId"`
		} `xml:"Object"`
	}
	if err := xml.Unmarshal(body, &req); err != nil {
		writeS3Error(w, fakeAWSError{http.StatusBadRequest, s3MalformedXML, err.Error()})
		return
	}
	if len(req.Objects) > s3MaxKeys {
		writeS3Error(w, fakeAWSError{http.StatusBadRequest, s3MalformedXML, "more than 1000 keys"})
		return
	}
	type deleted struct {
		Key       string `xml:"Key"`
		VersionID string `xml:"VersionId,omitempty"`
	}
	type failed struct {
		Key     string `xml:"Key"`
		Code    string `xml:"Code"`
		Message string `xml:"Message"`
	}
	var out struct {
		XMLName xml.Name  `xml:"DeleteResult"`
		XMLNS   string    `xml:"xmlns,attr"`
		Deleted []deleted `xml:"Deleted"`
		Errors  []failed  `xml:"Error"`
	}
	out.XMLNS = s3XMLNS
	for _, o := range req.Objects {
		if b.failKeys[o.Key] {
			out.Errors = append(out.Errors, failed{o.Key, "AccessDenied", "injected by the test"})
			continue
		}
		if o.VersionID == "" {
			b.deleteLatest(o.Key)
		} else {
			b.deleteVersion(o.Key, o.VersionID)
		}
		if !req.Quiet {
			out.Deleted = append(out.Deleted, deleted{o.Key, o.VersionID})
		}
	}
	writeXML(w, http.StatusOK, out)
}

// --- IAM ---

type iamUserXML struct {
	UserName   string `xml:"UserName"`
	UserID     string `xml:"UserId"`
	Arn        string `xml:"Arn"`
	Path       string `xml:"Path"`
	CreateDate string `xml:"CreateDate"`
}

type iamPolicyXML struct {
	PolicyName       string `xml:"PolicyName"`
	PolicyID         string `xml:"PolicyId"`
	Arn              string `xml:"Arn"`
	Path             string `xml:"Path"`
	DefaultVersionID string `xml:"DefaultVersionId"`
	AttachmentCount  int    `xml:"AttachmentCount"`
	IsAttachable     bool   `xml:"IsAttachable"`
	CreateDate       string `xml:"CreateDate"`
	UpdateDate       string `xml:"UpdateDate"`
}

type iamPolicyVersionXML struct {
	Document         string `xml:"Document,omitempty"`
	VersionID        string `xml:"VersionId"`
	IsDefaultVersion bool   `xml:"IsDefaultVersion"`
	CreateDate       string `xml:"CreateDate"`
}

type iamKeyXML struct {
	UserName        string `xml:"UserName"`
	AccessKeyID     string `xml:"AccessKeyId"`
	Status          string `xml:"Status"`
	SecretAccessKey string `xml:"SecretAccessKey,omitempty"`
	CreateDate      string `xml:"CreateDate"`
}

func userXML(name string) iamUserXML {
	return iamUserXML{
		UserName: name, UserID: "AIDA" + strings.ToUpper(name),
		Arn: "arn:aws:iam::" + fakeAWSAccount + ":user/" + name, Path: "/", CreateDate: fakeAWSTime,
	}
}

func policyXML(p *fakeIAMPolicy) iamPolicyXML {
	return iamPolicyXML{
		PolicyName: p.name, PolicyID: "ANPA" + strings.ToUpper(p.name), Arn: p.arn, Path: "/",
		DefaultVersionID: p.defaultVersion, AttachmentCount: p.attachments, IsAttachable: true,
		CreateDate: fakeAWSTime, UpdateDate: fakeAWSTime,
	}
}

var (
	s3BucketNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)
	iamUserNameRE  = regexp.MustCompile(`^[\w+=,.@-]{1,64}$`)
)

var errNoSuchEntity = fakeAWSError{http.StatusNotFound, "NoSuchEntity", "the entity does not exist"}

//nolint:gocyclo
func (f *AWS) serveIAM(w http.ResponseWriter, form url.Values) {
	action := form.Get("Action")
	if e, ok := f.takeFailure(action); ok {
		writeIAMError(w, e)
		return
	}
	userName := form.Get("UserName")
	var result any
	switch action {
	case "ListUsers":
		page, marker := paginate(len(f.users), form)
		var users []iamUserXML
		for _, u := range f.users[page[0]:page[1]] {
			users = append(users, userXML(u.name))
		}
		result = struct {
			Users       []iamUserXML `xml:"Users>member"`
			IsTruncated bool         `xml:"IsTruncated"`
			Marker      string       `xml:"Marker,omitempty"`
		}{users, marker != "", marker}
	case "CreateUser":
		if !iamUserNameRE.MatchString(userName) {
			writeIAMError(w, fakeAWSError{http.StatusBadRequest, "ValidationError",
				"userName must satisfy the constraint: length 1 to 64, [\\w+=,.@-]+"})
			return
		}
		if f.user(userName) != nil {
			writeIAMError(w, fakeAWSError{http.StatusConflict, "EntityAlreadyExists", "user " + userName + " already exists"})
			return
		}
		f.users = append(f.users, &fakeIAMUser{name: userName})
		result = struct {
			User iamUserXML `xml:"User"`
		}{userXML(userName)}
	case "DeleteUser":
		u := f.user(userName)
		if u == nil {
			writeIAMError(w, errNoSuchEntity)
			return
		}
		if len(u.keys) > 0 || len(u.attached) > 0 {
			writeIAMError(w, fakeAWSError{http.StatusConflict, "DeleteConflict", "user has access keys or attached policies"})
			return
		}
		f.users = removeFunc(f.users, func(x *fakeIAMUser) bool { return x == u })
	case "ListPolicies":
		var scoped []*fakeIAMPolicy
		for _, p := range f.policies {
			switch form.Get("Scope") {
			case "Local":
				if p.awsManaged {
					continue
				}
			case "AWS":
				if !p.awsManaged {
					continue
				}
			}
			scoped = append(scoped, p)
		}
		page, marker := paginate(len(scoped), form)
		var policies []iamPolicyXML
		for _, p := range scoped[page[0]:page[1]] {
			policies = append(policies, policyXML(p))
		}
		result = struct {
			Policies    []iamPolicyXML `xml:"Policies>member"`
			IsTruncated bool           `xml:"IsTruncated"`
			Marker      string         `xml:"Marker,omitempty"`
		}{policies, marker != "", marker}
	case "CreatePolicy":
		name := form.Get("PolicyName")
		for _, p := range f.policies {
			if !p.awsManaged && p.name == name {
				writeIAMError(w, fakeAWSError{http.StatusConflict, "EntityAlreadyExists", "policy " + name + " already exists"})
				return
			}
		}
		p := &fakeIAMPolicy{name: name, arn: "arn:aws:iam::" + fakeAWSAccount + ":policy/" + name}
		p.addVersion(form.Get("PolicyDocument"), true)
		f.policies = append(f.policies, p)
		result = struct {
			Policy iamPolicyXML `xml:"Policy"`
		}{policyXML(p)}
	case "DeletePolicy":
		arn := form.Get("PolicyArn")
		p := f.policyByArn(arn)
		if p == nil {
			writeIAMError(w, errNoSuchEntity)
			return
		}
		if p.attachments > 0 || len(p.versions) > 1 {
			writeIAMError(w, fakeAWSError{http.StatusConflict, "DeleteConflict",
				"policy is attached or has non-default versions"})
			return
		}
		f.policies = removeFunc(f.policies, func(x *fakeIAMPolicy) bool { return x == p })
	case "GetPolicyVersion", "ListPolicyVersions", "CreatePolicyVersion", "DeletePolicyVersion":
		p := f.policyByArn(form.Get("PolicyArn"))
		if p == nil {
			writeIAMError(w, errNoSuchEntity)
			return
		}
		var e *fakeAWSError
		result, e = servePolicyVersion(p, action, form)
		if e != nil {
			writeIAMError(w, *e)
			return
		}
	case "AttachUserPolicy", "DetachUserPolicy":
		u, p := f.user(userName), f.policyByArn(form.Get("PolicyArn"))
		if u == nil || p == nil {
			writeIAMError(w, errNoSuchEntity)
			return
		}
		attached := false
		for _, a := range u.attached {
			attached = attached || a == p.arn
		}
		switch {
		case action == "AttachUserPolicy" && !attached:
			u.attached = append(u.attached, p.arn)
			p.attachments++
		case action == "DetachUserPolicy" && !attached:
			writeIAMError(w, errNoSuchEntity)
			return
		case action == "DetachUserPolicy":
			u.attached = removeFunc(u.attached, func(a string) bool { return a == p.arn })
			p.attachments--
		}
	case "CreateAccessKey":
		u := f.user(userName)
		if u == nil {
			writeIAMError(w, errNoSuchEntity)
			return
		}
		if len(u.keys) >= iamMaxAccessKeys {
			writeIAMError(w, fakeAWSError{http.StatusConflict, "LimitExceeded", "cannot exceed quota for AccessKeysPerUser: 2"})
			return
		}
		f.keyCount++
		id := fmt.Sprintf("AKIAFAKE%012d", f.keyCount)
		u.keys = append(u.keys, id)
		result = struct {
			AccessKey iamKeyXML `xml:"AccessKey"`
		}{iamKeyXML{userName, id, "Active", "secret-" + id, fakeAWSTime}}
	case "ListAccessKeys":
		u := f.user(userName)
		if u == nil {
			writeIAMError(w, errNoSuchEntity)
			return
		}
		var keys []iamKeyXML
		for _, k := range u.keys {
			keys = append(keys, iamKeyXML{UserName: userName, AccessKeyID: k, Status: "Active", CreateDate: fakeAWSTime})
		}
		result = struct {
			AccessKeyMetadata []iamKeyXML `xml:"AccessKeyMetadata>member"`
			IsTruncated       bool        `xml:"IsTruncated"`
		}{keys, false}
	case "DeleteAccessKey":
		u := f.user(userName)
		id := form.Get("AccessKeyId")
		if u == nil || !strings.Contains(strings.Join(u.keys, ","), id) {
			writeIAMError(w, errNoSuchEntity)
			return
		}
		u.keys = removeFunc(u.keys, func(k string) bool { return k == id })
	default:
		f.unhandled = append(f.unhandled, "IAM "+action)
		ginkgo.GinkgoWriter.Printf("fake AWS: unhandled IAM %s\n", action)
		writeIAMError(w, fakeAWSError{http.StatusNotImplemented, "NotImplemented", "fake IAM does not implement " + action})
		return
	}
	writeIAMResponse(w, action, result)
}

// servePolicyVersion handles the policy version actions on p. As IAM does,
// GetPolicyVersion returns the document URL-encoded.
func servePolicyVersion(p *fakeIAMPolicy, action string, form url.Values) (any, *fakeAWSError) {
	xmlVersion := func(v fakePolicyVersion, document bool) iamPolicyVersionXML {
		out := iamPolicyVersionXML{VersionID: v.id, IsDefaultVersion: v.id == p.defaultVersion, CreateDate: fakeAWSTime}
		if document {
			out.Document = strings.ReplaceAll(url.QueryEscape(v.document), "+", "%20")
		}
		return out
	}
	switch action {
	case "GetPolicyVersion":
		v, ok := p.version(form.Get("VersionId"))
		if !ok {
			return nil, &errNoSuchEntity
		}
		return struct {
			PolicyVersion iamPolicyVersionXML `xml:"PolicyVersion"`
		}{xmlVersion(v, true)}, nil
	case "ListPolicyVersions":
		var versions []iamPolicyVersionXML
		for _, v := range p.versions {
			versions = append(versions, xmlVersion(v, false))
		}
		return struct {
			Versions    []iamPolicyVersionXML `xml:"Versions>member"`
			IsTruncated bool                  `xml:"IsTruncated"`
		}{versions, false}, nil
	case "CreatePolicyVersion":
		if len(p.versions) >= iamMaxPolicyVersions {
			return nil, &fakeAWSError{http.StatusConflict, "LimitExceeded", "cannot exceed quota for PolicyVersionsPerPolicy: 5"}
		}
		setDefault, _ := strconv.ParseBool(form.Get("SetAsDefault"))
		v := p.addVersion(form.Get("PolicyDocument"), setDefault)
		return struct {
			PolicyVersion iamPolicyVersionXML `xml:"PolicyVersion"`
		}{xmlVersion(v, false)}, nil
	default: // DeletePolicyVersion
		id := form.Get("VersionId")
		if _, ok := p.version(id); !ok {
			return nil, &errNoSuchEntity
		}
		if id == p.defaultVersion {
			return nil, &fakeAWSError{http.StatusConflict, "DeleteConflict", "cannot delete the default version"}
		}
		p.versions = removeFunc(p.versions, func(v fakePolicyVersion) bool { return v.id == id })
		return nil, nil
	}
}

func (f *AWS) policyByArn(arn string) *fakeIAMPolicy {
	for _, p := range f.policies {
		if p.arn == arn {
			return p
		}
	}
	return nil
}

// paginate returns the [start, end) window of n items for an IAM list call,
// and the marker for the next page, or "" on the last one. Markers are
// offsets.
func paginate(n int, form url.Values) ([2]int, string) {
	start, _ := strconv.Atoi(form.Get("Marker"))
	limit := iamDefaultMaxItems
	if m, err := strconv.Atoi(form.Get("MaxItems")); err == nil && m > 0 {
		limit = min(m, 1000)
	}
	start = min(start, n)
	end := min(start+limit, n)
	if end < n {
		return [2]int{start, end}, strconv.Itoa(end)
	}
	return [2]int{start, end}, ""
}

func removeFunc[T any](s []T, drop func(T) bool) []T {
	out := s[:0]
	for _, v := range s {
		if !drop(v) {
			out = append(out, v)
		}
	}
	return out
}

// signingRegion returns the region in a SigV4 Authorization header's
// credential scope: Credential=<key>/<date>/<region>/<service>/aws4_request.
func signingRegion(r *http.Request) string {
	_, cred, ok := strings.Cut(r.Header.Get("Authorization"), "Credential=")
	if !ok {
		return ""
	}
	scope := strings.Split(strings.SplitN(cred, ",", 2)[0], "/")
	if len(scope) < 3 {
		return ""
	}
	return scope[2]
}

func isIPv4(host string) bool {
	return strings.Count(host, ".") == 3 && strings.Trim(host, "0123456789.") == ""
}

// writeIAMResponse wraps result in <ActionResponse><ActionResult>, as the
// IAM query protocol does.
func writeIAMResponse(w http.ResponseWriter, action string, result any) {
	var buf bytes.Buffer
	enc := xml.NewEncoder(&buf)
	resultElem := xml.StartElement{Name: xml.Name{Local: action + "Result"}}
	var err error
	if result != nil {
		err = enc.EncodeElement(result, resultElem)
	} else {
		err = enc.EncodeElement(struct{}{}, resultElem)
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/xml")
	w.WriteHeader(http.StatusOK)
	_, _ = fmt.Fprintf(w, `<%sResponse xmlns="%s">%s`+
		`<ResponseMetadata><RequestId>fake</RequestId></ResponseMetadata></%sResponse>`,
		action, iamXMLNS, buf.String(), action)
}

func writeIAMError(w http.ResponseWriter, e fakeAWSError) {
	w.Header().Set("Content-Type", "text/xml")
	w.WriteHeader(e.status)
	_, _ = fmt.Fprintf(w, `<ErrorResponse xmlns="%s"><Error><Type>Sender</Type><Code>%s</Code>`+
		`<Message>%s</Message></Error><RequestId>fake</RequestId></ErrorResponse>`, iamXMLNS, e.code, e.message)
}

func writeS3Error(w http.ResponseWriter, e fakeAWSError) {
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(e.status)
	_, _ = fmt.Fprintf(w, `<Error><Code>%s</Code><Message>%s</Message><RequestId>fake</RequestId></Error>`,
		e.code, e.message)
}

func writeXML(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, xml.Header)
	_ = xml.NewEncoder(w).Encode(v)
}
