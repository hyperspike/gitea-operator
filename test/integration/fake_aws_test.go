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
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"

	. "github.com/onsi/ginkgo/v2"
)

const (
	fakeAWSAccount = "123456789012"
	fakeAWSTime    = "2026-01-01T00:00:00Z"
	iamXMLNS       = "https://iam.amazonaws.com/doc/2010-05-08/"
	s3XMLNS        = "http://s3.amazonaws.com/doc/2006-03-01/"

	// Page sizes and limits of the real services.
	iamDefaultMaxItems = 100
	s3MaxKeys          = 1000
	iamMaxAccessKeys   = 2
)

// fakeAWS is an in-memory S3 and IAM, reached through AWS_ENDPOINT_URL like
// any S3-compatible endpoint. It models the behaviour of the real services
// that the AWS object client has to cope with and an emulator doesn't make
// easy to reach:
//
//   - IAM lists return at most 100 items a page by default, and S3 object
//     listings 1000, with a marker or continuation token for the rest.
//   - ListPolicies without a scope lists AWS managed policies as well as the
//     account's own; the fake holds 150 of them.
//   - A user can hold at most two access keys.
//   - A user with keys or attached policies, an attached policy, or a
//     non-empty bucket can't be deleted.
//   - us-east-1 is not a valid CreateBucket LocationConstraint; buckets there
//     are created without one.
//
// failNext makes the next call of an action fail with a given error, for
// testing how the client handles it. Requests it doesn't implement get a 501
// and are recorded, so a client change that needs a new call fails clearly.
type fakeAWS struct {
	*httptest.Server

	mu        sync.Mutex
	buckets   map[string]map[string]bool // bucket -> object keys
	users     []*fakeIAMUser
	policies  []*fakeIAMPolicy
	keyCount  int
	failures  map[string]fakeAWSError
	unhandled []string
}

type fakeIAMUser struct {
	name     string
	keys     []string
	attached []string // policy ARNs
}

type fakeIAMPolicy struct {
	name, arn, document string
	awsManaged          bool
	attachments         int
}

type fakeAWSError struct {
	status  int
	code    string
	message string
}

func newFakeAWS() *fakeAWS {
	f := &fakeAWS{buckets: map[string]map[string]bool{}, failures: map[string]fakeAWSError{}}
	for i := range 150 {
		name := fmt.Sprintf("AWSManagedPolicy%03d", i)
		f.policies = append(f.policies, &fakeIAMPolicy{
			name: name, arn: "arn:aws:iam::aws:policy/" + name, awsManaged: true,
		})
	}
	f.Server = httptest.NewServer(http.HandlerFunc(f.serve))
	return f
}

// failNext makes the next call of action ("CreateAccessKey", "DeleteBucket",
// ...) fail with code and HTTP status.
func (f *fakeAWS) failNext(action string, status int, code string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failures[action] = fakeAWSError{status, code, "injected by the test"}
}

// addUsers adds IAM users the operator didn't create, as in a shared account.
func (f *fakeAWS) addUsers(n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range n {
		f.users = append(f.users, &fakeIAMUser{name: fmt.Sprintf("other-user-%03d", i)})
	}
}

// addObjects puts n objects in bucket.
func (f *fakeAWS) addObjects(bucket string, n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range n {
		f.buckets[bucket][fmt.Sprintf("obj/%05d", i)] = true
	}
}

func (f *fakeAWS) bucketNames() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	names := make([]string, 0, len(f.buckets))
	for n := range f.buckets {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

func (f *fakeAWS) user(name string) *fakeIAMUser {
	for _, u := range f.users {
		if u.name == name {
			return u
		}
	}
	return nil
}

// userState returns how many access keys and attached policies a user has,
// and whether it exists.
func (f *fakeAWS) userState(name string) (keys, attached int, exists bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	u := f.user(name)
	if u == nil {
		return 0, 0, false
	}
	return len(u.keys), len(u.attached), true
}

// localPolicies returns the names of the account's own policies.
func (f *fakeAWS) localPolicies() []string {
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

func (f *fakeAWS) unhandledRequests() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.unhandled...)
}

func (f *fakeAWS) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	defer f.mu.Unlock()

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
		GinkgoWriter.Printf("fake AWS: unhandled %s\n", route)
		writeS3Error(w, fakeAWSError{http.StatusNotImplemented, "NotImplemented", "fake AWS does not implement " + route})
	}
}

// takeFailure returns and clears an injected failure for action.
func (f *fakeAWS) takeFailure(action string) (fakeAWSError, bool) {
	e, ok := f.failures[action]
	delete(f.failures, action)
	return e, ok
}

// --- S3 ---

// serveS3 handles path-style and virtual-hosted requests for ListBuckets,
// CreateBucket, DeleteBucket, ListObjectsV2 and DeleteObject.
func (f *fakeAWS) serveS3(w http.ResponseWriter, r *http.Request, body []byte) bool {
	bucket, key := "", ""
	path := strings.TrimPrefix(r.URL.Path, "/")
	if host := strings.Split(r.Host, ":")[0]; strings.Count(host, ".") > 0 && !isIPv4(host) {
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

	var action string
	switch {
	case bucket == "" && r.Method == http.MethodGet:
		action = "ListBuckets"
	case key == "" && r.Method == http.MethodPut:
		action = "CreateBucket"
	case key == "" && r.Method == http.MethodDelete:
		action = "DeleteBucket"
	case key == "" && r.Method == http.MethodGet && r.URL.Query().Get("list-type") == "2":
		action = "ListObjectsV2"
	case key != "" && r.Method == http.MethodDelete:
		action = "DeleteObject"
	default:
		return false
	}
	if e, ok := f.takeFailure(action); ok {
		writeS3Error(w, e)
		return true
	}

	switch action {
	case "ListBuckets":
		f.listBuckets(w)
	case "CreateBucket":
		f.createBucket(w, bucket, body)
	case "DeleteBucket":
		objs, ok := f.buckets[bucket]
		switch {
		case !ok:
			writeS3Error(w, fakeAWSError{http.StatusNotFound, "NoSuchBucket", "no such bucket"})
		case len(objs) > 0:
			writeS3Error(w, fakeAWSError{http.StatusConflict, "BucketNotEmpty", "the bucket is not empty"})
		default:
			delete(f.buckets, bucket)
			w.WriteHeader(http.StatusNoContent)
		}
	case "ListObjectsV2":
		f.listObjects(w, r, bucket)
	case "DeleteObject":
		if objs, ok := f.buckets[bucket]; ok {
			delete(objs, key)
		}
		w.WriteHeader(http.StatusNoContent)
	}
	return true
}

func (f *fakeAWS) listBuckets(w http.ResponseWriter) {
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
	sort.Strings(names)
	for _, n := range names {
		out.Buckets = append(out.Buckets, b{n, fakeAWSTime})
	}
	writeXML(w, http.StatusOK, out)
}

// createBucket creates bucket. body is the optional CreateBucketConfiguration.
func (f *fakeAWS) createBucket(w http.ResponseWriter, bucket string, body []byte) {
	var cfg struct {
		LocationConstraint string `xml:"LocationConstraint"`
	}
	if len(body) > 0 {
		if err := xml.Unmarshal(body, &cfg); err != nil {
			writeS3Error(w, fakeAWSError{http.StatusBadRequest, "MalformedXML", err.Error()})
			return
		}
	}
	if cfg.LocationConstraint == "us-east-1" {
		writeS3Error(w, fakeAWSError{http.StatusBadRequest, "InvalidLocationConstraint",
			"The specified location-constraint is not valid"})
		return
	}
	if _, ok := f.buckets[bucket]; ok {
		writeS3Error(w, fakeAWSError{http.StatusConflict, "BucketAlreadyOwnedByYou", "bucket exists"})
		return
	}
	f.buckets[bucket] = map[string]bool{}
	w.Header().Set("Location", "/"+bucket)
	w.WriteHeader(http.StatusOK)
}

func (f *fakeAWS) listObjects(w http.ResponseWriter, r *http.Request, bucket string) {
	objs, ok := f.buckets[bucket]
	if !ok {
		writeS3Error(w, fakeAWSError{http.StatusNotFound, "NoSuchBucket", "no such bucket"})
		return
	}
	keys := make([]string, 0, len(objs))
	for k := range objs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	start := 0
	if tok := r.URL.Query().Get("continuation-token"); tok != "" {
		start = sort.SearchStrings(keys, tok)
	}
	end := min(start+s3MaxKeys, len(keys))

	type obj struct {
		Key          string `xml:"Key"`
		LastModified string `xml:"LastModified"`
		Size         int    `xml:"Size"`
	}
	var out struct {
		XMLName               xml.Name `xml:"ListBucketResult"`
		XMLNS                 string   `xml:"xmlns,attr"`
		Name                  string   `xml:"Name"`
		KeyCount              int      `xml:"KeyCount"`
		MaxKeys               int      `xml:"MaxKeys"`
		IsTruncated           bool     `xml:"IsTruncated"`
		NextContinuationToken string   `xml:"NextContinuationToken,omitempty"`
		Contents              []obj    `xml:"Contents"`
	}
	out.XMLNS, out.Name, out.MaxKeys = s3XMLNS, bucket, s3MaxKeys
	for _, k := range keys[start:end] {
		out.Contents = append(out.Contents, obj{k, fakeAWSTime, 1})
	}
	out.KeyCount = len(out.Contents)
	if end < len(keys) {
		out.IsTruncated = true
		out.NextContinuationToken = keys[end]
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
		DefaultVersionID: "v1", AttachmentCount: p.attachments, IsAttachable: true,
		CreateDate: fakeAWSTime, UpdateDate: fakeAWSTime,
	}
}

var errNoSuchEntity = fakeAWSError{http.StatusNotFound, "NoSuchEntity", "the entity does not exist"}

//nolint:gocyclo
func (f *fakeAWS) serveIAM(w http.ResponseWriter, form url.Values) {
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
		p := &fakeIAMPolicy{
			name: name, arn: "arn:aws:iam::" + fakeAWSAccount + ":policy/" + name,
			document: form.Get("PolicyDocument"),
		}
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
		if p.attachments > 0 {
			writeIAMError(w, fakeAWSError{http.StatusConflict, "DeleteConflict", "policy is attached"})
			return
		}
		f.policies = removeFunc(f.policies, func(x *fakeIAMPolicy) bool { return x == p })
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
		GinkgoWriter.Printf("fake AWS: unhandled IAM %s\n", action)
		writeIAMError(w, fakeAWSError{http.StatusNotImplemented, "NotImplemented", "fake IAM does not implement " + action})
		return
	}
	writeIAMResponse(w, action, result)
}

func (f *fakeAWS) policyByArn(arn string) *fakeIAMPolicy {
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
