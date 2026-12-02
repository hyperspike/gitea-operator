package cloudscan

import (
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"

	giam "google.golang.org/api/iam/v1"
)

// gcsBucket is the subset of the Cloud Storage bucket resource the plan
// carries.
type gcsBucket struct {
	Name             string            `json:"name"`
	Location         string            `json:"location"`
	StorageClass     string            `json:"storageClass"`
	Labels           map[string]string `json:"labels"`
	IAMConfiguration *struct {
		UniformBucketLevelAccess *struct {
			Enabled bool `json:"enabled"`
		} `json:"uniformBucketLevelAccess"`
		PublicAccessPrevention string `json:"publicAccessPrevention"`
	} `json:"iamConfiguration"`
	Versioning *struct {
		Enabled bool `json:"enabled"`
	} `json:"versioning"`
	Encryption *struct {
		DefaultKmsKeyName string `json:"defaultKmsKeyName"`
	} `json:"encryption"`
	Logging *struct {
		LogBucket       string `json:"logBucket"`
		LogObjectPrefix string `json:"logObjectPrefix"`
	} `json:"logging"`
	RetentionPolicy *struct {
		RetentionPeriod string `json:"retentionPeriod"`
	} `json:"retentionPolicy"`
	Lifecycle *struct {
		Rule []struct {
			Action struct {
				Type         string `json:"type"`
				StorageClass string `json:"storageClass"`
			} `json:"action"`
			Condition struct {
				Age                     *int     `json:"age"`
				IsLive                  *bool    `json:"isLive"`
				DaysSinceNoncurrentTime *int     `json:"daysSinceNoncurrentTime"`
				NumNewerVersions        *int     `json:"numNewerVersions"`
				MatchesPrefix           []string `json:"matchesPrefix"`
			} `json:"condition"`
		} `json:"rule"`
	} `json:"lifecycle"`
}

// iamPolicy is the IAM policy Cloud Storage and Cloud KMS resources carry.
type iamPolicy struct {
	Bindings []struct {
		Role    string   `json:"role"`
		Members []string `json:"members"`
	} `json:"bindings"`
}

// serveGCS answers the Cloud Storage JSON API.
func (r *Recorder) serveGCS(w http.ResponseWriter, req *http.Request, body []byte) error {
	path := strings.TrimPrefix(req.URL.Path, "/storage/v1")
	parts := strings.Split(strings.Trim(path, "/"), "/")
	var err error
	switch {
	case path == "/b":
		err = r.serveGCSBuckets(w, req, body)
	case parts[0] == "b" && len(parts) == 2 && req.Method == http.MethodDelete:
		r.deleted = append(r.deleted, "gcs-bucket "+parts[1])
		w.WriteHeader(http.StatusNoContent)
	case parts[0] == "b" && len(parts) == 3:
		err = r.serveGCSBucket(w, req, body, parts[1], parts[2])
	case parts[0] == "projects" && len(parts) == 3:
		err = r.serveGCSProject(w, req, parts[1], parts[2])
	case parts[0] == "projects" && len(parts) == 4 && parts[2] == "hmacKeys":
		err = r.serveHMACKey(w, req, body, parts[1], parts[3])
	default:
		err = errUnmapped{}
	}
	var unmapped errUnmapped
	if errors.As(err, &unmapped) {
		return errUnmapped{"Cloud Storage " + req.Method + " " + req.URL.RequestURI()}
	}
	return err
}

func (r *Recorder) serveGCSBuckets(w http.ResponseWriter, req *http.Request, body []byte) error {
	switch req.Method {
	case http.MethodGet:
		return writeJSON(w, map[string]any{attrKind: "storage#buckets"})
	case http.MethodPost:
		var b gcsBucket
		if err := json.Unmarshal(body, &b); err != nil {
			return err
		}
		r.recordBucket(b, req.URL.Query().Get("project"))
		var echo map[string]any
		_ = json.Unmarshal(body, &echo)
		echo[attrKind] = "storage#bucket"
		echo["id"] = b.Name
		return writeJSON(w, echo)
	}
	return errUnmapped{}
}

func (r *Recorder) serveGCSBucket(w http.ResponseWriter, req *http.Request, body []byte, bucket, sub string) error {
	switch req.Method + " " + sub {
	case "GET iam":
		return writeJSON(w, map[string]any{
			attrKind: "storage#policy", "resourceId": "projects/_/buckets/" + bucket, "etag": "CAE=",
		})
	case "PUT iam":
		var policy iamPolicy
		if err := json.Unmarshal(body, &policy); err != nil {
			return err
		}
		if r.bucketIAM[bucket] == nil {
			r.bucketIAM[bucket] = map[string]bool{}
		}
		for _, b := range policy.Bindings {
			for _, m := range b.Members {
				key := b.Role + " " + m
				if r.bucketIAM[bucket][key] {
					continue
				}
				r.bucketIAM[bucket][key] = true
				r.plan.add("google_storage_bucket_iam_member", googleProvider, bucket+"_"+m, map[string]any{
					attrBucket: r.link(r.buckets, bucket, bucket, attrName),
					"role":     b.Role,
					"member":   r.memberRef(m),
				})
			}
		}
		_, err := w.Write(body)
		return err
	case "GET o":
		return writeJSON(w, map[string]any{attrKind: "storage#objects"})
	}
	return errUnmapped{}
}

func (r *Recorder) serveGCSProject(w http.ResponseWriter, req *http.Request, project, sub string) error {
	switch req.Method + " " + sub {
	case "GET hmacKeys":
		// Credentials clears a service account's old keys first; there are
		// none on a fresh project.
		return writeJSON(w, map[string]any{attrKind: "storage#hmacKeysMetadata"})
	case "GET serviceAccount":
		return writeJSON(w, map[string]any{attrKind: "storage#serviceAccount", "email_address": storageAgent})
	case "POST hmacKeys":
		email := req.URL.Query().Get("serviceAccountEmail")
		r.plan.add("google_storage_hmac_key", googleProvider, email, map[string]any{
			"service_account_email": r.link(r.accounts, email, email, "email"),
			"project":               project,
			"state":                 "ACTIVE",
		})
		access := r.nextKey("GOOG")
		return writeJSON(w, map[string]any{
			attrKind: "storage#hmacKey",
			"secret": "cloudscan",
			"metadata": map[string]any{
				attrKind: "storage#hmacKeyMetadata", "id": project + "/" + access, "accessId": access,
				"projectId": project, "serviceAccountEmail": email, "state": "ACTIVE",
				"timeCreated": fakeTime, "updated": fakeTime, "etag": "CAE=",
			},
		})
	}
	return errUnmapped{}
}

// serveHMACKey answers deactivating and deleting an HMAC key, which is how a
// rotated key goes.
func (r *Recorder) serveHMACKey(w http.ResponseWriter, req *http.Request, body []byte, project, access string) error {
	switch req.Method {
	case http.MethodPut:
		var update map[string]any
		if err := json.Unmarshal(body, &update); err != nil {
			return err
		}
		update[attrKind] = "storage#hmacKeyMetadata"
		update["accessId"] = access
		update["projectId"] = project
		update["id"] = project + "/" + access
		update["timeCreated"] = fakeTime
		update["updated"] = fakeTime
		update["etag"] = "CAE="
		return writeJSON(w, update)
	case http.MethodDelete:
		r.deleted = append(r.deleted, "hmac-key "+access)
		w.WriteHeader(http.StatusNoContent)
		return nil
	}
	return errUnmapped{}
}

// storageAgent is the Cloud Storage service agent of the recorded project.
const storageAgent = "service-" + ProjectNumber + "@gs-project-accounts.iam.gserviceaccount.com"

func (r *Recorder) recordBucket(b gcsBucket, project string) {
	// Unset fields take the API's defaults, which are what a scanner should
	// judge.
	uniform, prevention := false, "inherited"
	if c := b.IAMConfiguration; c != nil {
		if c.UniformBucketLevelAccess != nil {
			uniform = c.UniformBucketLevelAccess.Enabled
		}
		if c.PublicAccessPrevention != "" {
			prevention = c.PublicAccessPrevention
		}
	}
	values := map[string]any{
		attrName:                      b.Name,
		"project":                     project,
		"location":                    orDefault(b.Location, "US"),
		"storage_class":               orDefault(b.StorageClass, "STANDARD"),
		"uniform_bucket_level_access": uniform,
		"public_access_prevention":    prevention,
		"force_destroy":               false,
	}
	if len(b.Labels) > 0 {
		values["labels"] = b.Labels
	}
	if b.Versioning != nil {
		values["versioning"] = []any{map[string]any{"enabled": b.Versioning.Enabled}}
	}
	if b.Encryption != nil {
		key := b.Encryption.DefaultKmsKeyName
		values["encryption"] = []any{map[string]any{"default_kms_key_name": r.link(r.keys, key, key, "id")}}
	}
	if b.Logging != nil {
		values["logging"] = []any{map[string]any{
			"log_bucket": b.Logging.LogBucket, "log_object_prefix": b.Logging.LogObjectPrefix,
		}}
	}
	if b.RetentionPolicy != nil {
		values["retention_policy"] = []any{map[string]any{"retention_period": b.RetentionPolicy.RetentionPeriod}}
	}
	if b.Lifecycle != nil {
		values["lifecycle_rule"] = lifecycleRules(b)
	}
	r.buckets[b.Name] = r.plan.add("google_storage_bucket", googleProvider, b.Name, values)
}

// memberRef links a "serviceAccount:<email>" IAM member to the recorded
// service account.
func (r *Recorder) memberRef(member string) any {
	email, ok := strings.CutPrefix(member, "serviceAccount:")
	if res, found := r.accounts[email]; ok && found {
		return ref{value: member, address: res.address(), attr: "member"}
	}
	return member
}

// serveGCPIAM answers the IAM v1 API.
func (r *Recorder) serveGCPIAM(w http.ResponseWriter, req *http.Request, body []byte) error {
	path := strings.TrimPrefix(req.URL.Path, "/v1/")
	parts := strings.Split(path, "/")
	if len(parts) == 4 && parts[0] == "projects" && parts[2] == "serviceAccounts" && req.Method == http.MethodDelete {
		r.deleted = append(r.deleted, "gcp-service-account "+parts[3])
		delete(r.accounts, parts[3])
		return writeJSON(w, map[string]any{})
	}
	if len(parts) != 3 || parts[0] != "projects" || parts[2] != "serviceAccounts" {
		return errUnmapped{"IAM " + req.Method + " " + req.URL.RequestURI()}
	}
	switch req.Method {
	case http.MethodGet:
		accounts := []any{}
		for email, res := range r.accounts {
			accounts = append(accounts, map[string]any{
				"email": email, "displayName": res.values["display_name"], "projectId": res.values["project"],
				attrName: "projects/" + parts[1] + "/serviceAccounts/" + email,
			})
		}
		return writeJSON(w, map[string]any{"accounts": accounts})
	case http.MethodPost:
		var create giam.CreateServiceAccountRequest
		if err := json.Unmarshal(body, &create); err != nil {
			return err
		}
		project := parts[1]
		email := create.AccountId + "@" + project + ".iam.gserviceaccount.com"
		values := map[string]any{"account_id": create.AccountId, "project": project, "disabled": false}
		sa := &giam.ServiceAccount{}
		if create.ServiceAccount != nil {
			sa = create.ServiceAccount
			values["display_name"] = sa.DisplayName
			values["description"] = sa.Description
		}
		r.accounts[email] = r.plan.add("google_service_account", googleProvider, create.AccountId, values)
		sa.Name = "projects/" + project + "/serviceAccounts/" + email
		sa.Email = email
		sa.ProjectId = project
		sa.UniqueId = "100000000000000000000"
		return writeJSON(w, sa)
	}
	return errUnmapped{"IAM " + req.Method + " " + req.URL.RequestURI()}
}

var (
	kmsLocation = regexp.MustCompile(`^projects/([^/]+)/locations/([^/]+)$`)
	kmsRing     = regexp.MustCompile(`^projects/[^/]+/locations/[^/]+/keyRings/[^/]+$`)
	kmsKey      = regexp.MustCompile(`^projects/[^/]+/locations/[^/]+/keyRings/[^/]+/cryptoKeys/[^/:]+`)
)

func googleError(w http.ResponseWriter, code int, status, message string) error {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	return json.NewEncoder(w).Encode(map[string]any{
		"error": map[string]any{"code": code, "status": status, "message": message},
	})
}

// serveGCPKMS answers the Cloud KMS v1 API.
func (r *Recorder) serveGCPKMS(w http.ResponseWriter, req *http.Request, body []byte) error {
	path := strings.TrimPrefix(req.URL.Path, "/v1/")
	resource, verb, _ := strings.Cut(path, ":")
	q := req.URL.Query()
	switch {
	case req.Method == http.MethodPost && strings.HasSuffix(resource, "/keyRings") && kmsLocation.MatchString(strings.TrimSuffix(resource, "/keyRings")):
		m := kmsLocation.FindStringSubmatch(strings.TrimSuffix(resource, "/keyRings"))
		name := resource + "/" + q.Get("keyRingId")
		if r.keyRings[name] != nil {
			return googleError(w, http.StatusConflict, "ALREADY_EXISTS", "KeyRing "+name+" already exists.")
		}
		r.keyRings[name] = r.plan.add("google_kms_key_ring", googleProvider, q.Get("keyRingId"), map[string]any{
			attrName: q.Get("keyRingId"), "project": m[1], "location": m[2],
		})
		return writeJSON(w, map[string]any{"name": name, "createTime": fakeTime})
	case req.Method == http.MethodPost && strings.HasSuffix(resource, "/cryptoKeys") && kmsRing.MatchString(strings.TrimSuffix(resource, "/cryptoKeys")):
		ring := strings.TrimSuffix(resource, "/cryptoKeys")
		name := resource + "/" + q.Get("cryptoKeyId")
		if r.keys[name] != nil {
			return googleError(w, http.StatusConflict, "ALREADY_EXISTS", "CryptoKey "+name+" already exists.")
		}
		var key struct {
			Purpose                  string            `json:"purpose"`
			RotationPeriod           string            `json:"rotationPeriod"`
			DestroyScheduledDuration string            `json:"destroyScheduledDuration"`
			Labels                   map[string]string `json:"labels"`
			VersionTemplate          *struct {
				Algorithm       string `json:"algorithm"`
				ProtectionLevel string `json:"protectionLevel"`
			} `json:"versionTemplate"`
		}
		if err := json.Unmarshal(body, &key); err != nil {
			return err
		}
		values := map[string]any{
			attrName:   q.Get("cryptoKeyId"),
			"key_ring": r.link(r.keyRings, ring, ring, "id"),
			"purpose":  orDefault(key.Purpose, "ENCRYPT_DECRYPT"),
			"id":       name,
		}
		if key.RotationPeriod != "" {
			values["rotation_period"] = key.RotationPeriod
		}
		if key.DestroyScheduledDuration != "" {
			values["destroy_scheduled_duration"] = key.DestroyScheduledDuration
		}
		if len(key.Labels) > 0 {
			values["labels"] = key.Labels
		}
		if t := key.VersionTemplate; t != nil {
			values["version_template"] = []any{map[string]any{
				"algorithm": t.Algorithm, "protection_level": orDefault(t.ProtectionLevel, "SOFTWARE"),
			}}
		}
		r.keys[name] = r.plan.add("google_kms_crypto_key", googleProvider, q.Get("cryptoKeyId"), values)
		var echo map[string]any
		_ = json.Unmarshal(body, &echo)
		echo["name"] = name
		return writeJSON(w, echo)
	case verb == "getIamPolicy" && kmsKey.MatchString(resource):
		return writeJSON(w, map[string]any{"version": 1, "etag": "BwE="})
	case verb == "setIamPolicy" && kmsKey.MatchString(resource):
		var set struct {
			Policy iamPolicy `json:"policy"`
		}
		if err := json.Unmarshal(body, &set); err != nil {
			return err
		}
		for _, b := range set.Policy.Bindings {
			for _, m := range b.Members {
				r.plan.add("google_kms_crypto_key_iam_member", googleProvider, resource[strings.LastIndex(resource, "/")+1:]+"_"+m,
					map[string]any{
						"crypto_key_id": r.link(r.keys, resource, resource, "id"),
						"role":          b.Role,
						"member":        r.memberRef(m),
					})
			}
		}
		return writeJSON(w, set.Policy)
	case req.Method == http.MethodGet && verb == "" && strings.HasSuffix(resource, "/cryptoKeyVersions"):
		key := strings.TrimSuffix(resource, "/cryptoKeyVersions")
		if r.keys[key] == nil {
			return googleError(w, http.StatusNotFound, "NOT_FOUND", "CryptoKey "+key+" not found.")
		}
		return writeJSON(w, map[string]any{"cryptoKeyVersions": []any{
			map[string]any{"name": key + "/cryptoKeyVersions/1", "state": "ENABLED"},
		}, "totalSize": 1})
	case verb == "destroy" && strings.Contains(resource, "/cryptoKeyVersions/"):
		r.deleted = append(r.deleted, "kms-key-version "+resource)
		return writeJSON(w, map[string]any{"name": resource, "state": "DESTROY_SCHEDULED"})
	}
	return errUnmapped{"Cloud KMS " + req.Method + " " + req.URL.RequestURI()}
}

// lifecycleRules renders a bucket's lifecycle as google_storage_bucket's
// lifecycle_rule blocks.
func lifecycleRules(b gcsBucket) []any {
	rules := make([]any, 0, len(b.Lifecycle.Rule))
	for _, rule := range b.Lifecycle.Rule {
		action := map[string]any{"type": rule.Action.Type}
		if rule.Action.StorageClass != "" {
			action["storage_class"] = rule.Action.StorageClass
		}
		cond := map[string]any{}
		c := rule.Condition
		if c.Age != nil {
			cond["age"] = *c.Age
		}
		if c.IsLive != nil {
			cond["with_state"] = map[bool]string{true: "LIVE", false: "ARCHIVED"}[*c.IsLive]
		}
		if c.DaysSinceNoncurrentTime != nil {
			cond["days_since_noncurrent_time"] = *c.DaysSinceNoncurrentTime
		}
		if c.NumNewerVersions != nil {
			cond["num_newer_versions"] = *c.NumNewerVersions
		}
		if len(c.MatchesPrefix) > 0 {
			cond["matches_prefix"] = c.MatchesPrefix
		}
		rules = append(rules, map[string]any{"action": []any{action}, "condition": []any{cond}})
	}
	return rules
}
