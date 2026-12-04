package cloudscan

import (
	"encoding/json"
	"encoding/xml"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

const iamUser = "user"

// serveAWSIAM answers the AWS Query protocol IAM speaks.
func (r *Recorder) serveAWSIAM(w http.ResponseWriter, req *http.Request, body []byte) error {
	form, err := url.ParseQuery(string(body))
	if err != nil {
		return err
	}
	action := form.Get("Action")
	r.awsActions["iam:"+action] = true
	result := ""
	switch action {
	case "ListUsers", "ListPolicies", "ListAccessKeys", "ListAttachedUserPolicies":
		// Report nothing so the operator creates everything it would on a
		// fresh account.
		list := map[string]string{
			"ListUsers": "Users", "ListPolicies": "Policies",
			"ListAccessKeys": "AccessKeyMetadata", "ListAttachedUserPolicies": "AttachedPolicies",
		}[action]
		result = "<" + list + "/><IsTruncated>false</IsTruncated>"
	case "CreateUser":
		name := form.Get("UserName")
		path := form.Get("Path")
		if path == "" {
			path = "/"
		}
		values := map[string]any{attrName: name, "path": path, "force_destroy": false}
		if pb := form.Get("PermissionsBoundary"); pb != "" {
			values["permissions_boundary"] = pb
		}
		r.users[name] = r.plan.add("aws_iam_user", awsProvider, name, values)
		arn := "arn:aws:iam::" + AccountID + ":user" + path + name
		result = "<User><Path>" + xmlEscape(path) + "</Path><UserName>" + xmlEscape(name) +
			"</UserName><UserId>AIDACLOUDSCAN</UserId><Arn>" + xmlEscape(arn) +
			"</Arn><CreateDate>2026-01-01T00:00:00Z</CreateDate></User>"
	case "CreatePolicy":
		name := form.Get("PolicyName")
		path := form.Get("Path")
		if path == "" {
			path = "/"
		}
		arn := "arn:aws:iam::" + AccountID + ":policy" + path + name
		r.policies[arn] = r.plan.add("aws_iam_policy", awsProvider, name, map[string]any{
			attrName:      name,
			"path":        path,
			"description": form.Get("Description"),
			"policy":      normalisePolicy(form.Get("PolicyDocument")),
		})
		result = "<Policy><PolicyName>" + xmlEscape(name) + "</PolicyName><PolicyId>ANPACLOUDSCAN</PolicyId><Arn>" +
			xmlEscape(arn) + "</Arn><Path>" + xmlEscape(path) + "</Path><DefaultVersionId>v1</DefaultVersionId>" +
			"<AttachmentCount>0</AttachmentCount><IsAttachable>true</IsAttachable>" +
			"<CreateDate>2026-01-01T00:00:00Z</CreateDate></Policy>"
	case "AttachUserPolicy":
		user, arn := form.Get("UserName"), form.Get("PolicyArn")
		r.plan.add("aws_iam_user_policy_attachment", awsProvider, user, map[string]any{
			iamUser:      r.link(r.users, user, user, attrName),
			"policy_arn": r.link(r.policies, arn, arn, "arn"),
		})
	case "PutUserPolicy":
		user, name := form.Get("UserName"), form.Get("PolicyName")
		r.plan.add("aws_iam_user_policy", awsProvider, user+"_"+name, map[string]any{
			attrName: name,
			iamUser:  r.link(r.users, user, user, attrName),
			"policy": normalisePolicy(form.Get("PolicyDocument")),
		})
	case "CreateAccessKey":
		user := form.Get("UserName")
		r.plan.add("aws_iam_access_key", awsProvider, user, map[string]any{
			iamUser:  r.link(r.users, user, user, attrName),
			"status": "Active",
		})
		result = "<AccessKey><UserName>" + xmlEscape(user) + "</UserName><AccessKeyId>" + r.nextKey("AKIA") + "</AccessKeyId>" +
			"<Status>Active</Status><SecretAccessKey>cloudscan</SecretAccessKey>" +
			"<CreateDate>2026-01-01T00:00:00Z</CreateDate></AccessKey>"
	case "GetRole":
		role := r.roles[form.Get("RoleName")]
		if role == nil {
			return iamError(w, "NoSuchEntity", "The role with name "+form.Get("RoleName")+" cannot be found.")
		}
		result = r.roleXML(role)
	case "CreateRole":
		name := form.Get("RoleName")
		values := map[string]any{
			attrName:                name,
			"path":                  orDefault(form.Get("Path"), "/"),
			"assume_role_policy":    normalisePolicy(form.Get("AssumeRolePolicyDocument")),
			"description":           form.Get("Description"),
			"max_session_duration":  3600,
			"force_detach_policies": false,
			"arn":                   "arn:aws:iam::" + AccountID + ":role/" + name,
		}
		if tags := queryTags(form); len(tags) > 0 {
			values["tags"] = tags
		}
		if pb := form.Get("PermissionsBoundary"); pb != "" {
			values["permissions_boundary"] = pb
		}
		r.roles[name] = r.plan.add("aws_iam_role", awsProvider, name, values)
		result = r.roleXML(r.roles[name])
	case "PutUserPermissionsBoundary", "PutRolePermissionsBoundary":
		entities, name := r.users, form.Get("UserName")
		if action == "PutRolePermissionsBoundary" {
			entities, name = r.roles, form.Get("RoleName")
		}
		entity := entities[name]
		if entity == nil {
			return iamError(w, "NoSuchEntity", "The entity with name "+name+" cannot be found.")
		}
		entity.values["permissions_boundary"] = form.Get("PermissionsBoundary")
	case "UpdateAssumeRolePolicy":
		role := r.roles[form.Get("RoleName")]
		if role == nil {
			return iamError(w, "NoSuchEntity", "The role with name "+form.Get("RoleName")+" cannot be found.")
		}
		role.values["assume_role_policy"] = normalisePolicy(form.Get("PolicyDocument"))
	case "PutRolePolicy":
		role, name := form.Get("RoleName"), form.Get("PolicyName")
		r.plan.add("aws_iam_role_policy", awsProvider, role+"_"+name, map[string]any{
			attrName: name,
			"role":   r.link(r.roles, role, role, attrName),
			"policy": normalisePolicy(form.Get("PolicyDocument")),
		})
	case "GetOpenIDConnectProvider":
		// The cluster's OIDC provider is registered, as IRSA requires.
		result = "<Url>" + xmlEscape(strings.TrimPrefix(form.Get("OpenIDConnectProviderArn"),
			"arn:aws:iam::"+AccountID+":oidc-provider/")) + "</Url><ClientIDList><member>sts.amazonaws.com</member></ClientIDList>"
	case "DetachUserPolicy", "DeletePolicy", "DeleteAccessKey", "DeleteUser", "DeleteRolePolicy", "DeleteRole":
		r.deleted = append(r.deleted, "iam "+action+" "+form.Get("UserName")+form.Get("RoleName")+form.Get("PolicyArn")+
			form.Get("AccessKeyId"))
	default:
		return errUnmapped{"IAM " + action}
	}
	return writeXML(w, "<"+action+"Response xmlns=\"https://iam.amazonaws.com/doc/2010-05-08/\"><"+action+"Result>"+
		result+"</"+action+"Result><ResponseMetadata><RequestId>cloudscan</RequestId></ResponseMetadata></"+
		action+"Response>")
}

func iamError(w http.ResponseWriter, code, message string) error {
	w.Header().Set("Content-Type", "text/xml")
	w.WriteHeader(http.StatusNotFound)
	_, err := fmt.Fprintf(w, `%s<ErrorResponse xmlns="https://iam.amazonaws.com/doc/2010-05-08/"><Error><Type>Sender</Type>`+
		`<Code>%s</Code><Message>%s</Message></Error><RequestId>cloudscan</RequestId></ErrorResponse>`,
		xml.Header, code, xmlEscape(message))
	return err
}

func (r *Recorder) roleXML(role *resource) string {
	v := role.values
	boundary := ""
	if pb, _ := v["permissions_boundary"].(string); pb != "" {
		boundary = "<PermissionsBoundary><PermissionsBoundaryType>Policy</PermissionsBoundaryType>" +
			"<PermissionsBoundaryArn>" + xmlEscape(pb) + "</PermissionsBoundaryArn></PermissionsBoundary>"
	}
	return "<Role><Path>/</Path><RoleName>" + xmlEscape(v[attrName].(string)) + "</RoleName><RoleId>AROACLOUDSCAN</RoleId><Arn>" +
		xmlEscape(v["arn"].(string)) + "</Arn><CreateDate>2026-01-01T00:00:00Z</CreateDate>" + boundary + "</Role>"
}

// queryTags reads Tags.member.N.Key/Value from an AWS Query request.
func queryTags(form url.Values) map[string]any {
	tags := map[string]any{}
	for i := 1; form.Has(fmt.Sprintf("Tags.member.%d.Key", i)); i++ {
		tags[form.Get(fmt.Sprintf("Tags.member.%d.Key", i))] = form.Get(fmt.Sprintf("Tags.member.%d.Value", i))
	}
	return tags
}

// serveAWSSTS answers GetCallerIdentity.
func (r *Recorder) serveAWSSTS(w http.ResponseWriter, req *http.Request, body []byte) error {
	form, err := url.ParseQuery(string(body))
	if err != nil {
		return err
	}
	if form.Get("Action") != "GetCallerIdentity" {
		return errUnmapped{"STS " + form.Get("Action")}
	}
	return writeXML(w, `<GetCallerIdentityResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/"><GetCallerIdentityResult>`+
		`<Arn>arn:aws:iam::`+AccountID+`:user/cloudscan</Arn><UserId>AIDACLOUDSCAN</UserId><Account>`+AccountID+
		`</Account></GetCallerIdentityResult><ResponseMetadata><RequestId>cloudscan</RequestId></ResponseMetadata></GetCallerIdentityResponse>`)
}

var podIdentityPath = regexp.MustCompile(`^/clusters/([^/]+)/pod-identity-associations(?:/([^/]+))?$`)

// serveEKS answers the EKS Pod Identity association API.
func (r *Recorder) serveEKS(w http.ResponseWriter, req *http.Request, body []byte) error {
	m := podIdentityPath.FindStringSubmatch(req.URL.Path)
	if m == nil {
		return errUnmapped{"EKS " + req.Method + " " + req.URL.RequestURI()}
	}
	cluster, id := m[1], m[2]
	switch {
	case req.Method == http.MethodGet && id == "":
		r.awsActions["eks:ListPodIdentityAssociations"] = true
	case req.Method == http.MethodPost && id == "":
		// Associating a role passes it to EKS.
		r.awsActions["eks:CreatePodIdentityAssociation"] = true
		r.awsActions["iam:PassRole"] = true
	case req.Method == http.MethodPost:
		r.awsActions["eks:UpdatePodIdentityAssociation"] = true
		r.awsActions["iam:PassRole"] = true
	case req.Method == http.MethodDelete:
		r.awsActions["eks:DeletePodIdentityAssociation"] = true
	}
	var in struct {
		Namespace, ServiceAccount, RoleArn string
		Tags                               map[string]string
	}
	if len(body) > 0 {
		if err := json.Unmarshal(body, &in); err != nil {
			return err
		}
	}
	association := func(id string) map[string]any {
		v := r.podIDs[id].values
		return map[string]any{
			"associationId": id, "clusterName": v["cluster_name"], "namespace": v["namespace"],
			"serviceAccount": v["service_account"], "roleArn": literal(v["role_arn"]),
		}
	}
	switch {
	case req.Method == http.MethodGet && id == "":
		q := req.URL.Query()
		list := []any{}
		for id, res := range r.podIDs {
			if res.values["cluster_name"] == cluster && res.values["namespace"] == q.Get("namespace") &&
				res.values["service_account"] == q.Get("serviceAccount") {
				list = append(list, association(id))
			}
		}
		return writeJSON(w, map[string]any{"associations": list})
	case req.Method == http.MethodPost && id == "":
		id = fmt.Sprintf("a-cloudscan%d", len(r.podIDs)+1)
		values := map[string]any{
			"cluster_name":    cluster,
			"namespace":       in.Namespace,
			"service_account": in.ServiceAccount,
			"role_arn":        r.roleARNRef(in.RoleArn),
		}
		if len(in.Tags) > 0 {
			values["tags"] = in.Tags
		}
		r.podIDs[id] = r.plan.add("aws_eks_pod_identity_association", awsProvider, in.Namespace+"_"+in.ServiceAccount, values)
		return writeJSON(w, map[string]any{"association": association(id)})
	case req.Method == http.MethodPost && r.podIDs[id] != nil:
		r.podIDs[id].values["role_arn"] = r.roleARNRef(in.RoleArn)
		return writeJSON(w, map[string]any{"association": association(id)})
	case req.Method == http.MethodDelete && r.podIDs[id] != nil:
		r.deleted = append(r.deleted, "pod-identity-association "+id)
		out := association(id)
		delete(r.podIDs, id)
		return writeJSON(w, map[string]any{"association": out})
	}
	return errUnmapped{"EKS " + req.Method + " " + req.URL.RequestURI()}
}

func (r *Recorder) roleARNRef(arn string) any {
	name := arn[strings.LastIndex(arn, "/")+1:]
	if role := r.roles[name]; role != nil && role.values["arn"] == arn {
		return ref{value: arn, address: role.address(), attr: "arn"}
	}
	return arn
}

// signedRegion is the region a SigV4 request was signed for.
var signedRegion = regexp.MustCompile(`Credential=[^/]+/[^/]+/([^/]+)/`)

// serveAWSKMS answers the JSON 1.1 protocol KMS speaks.
func (r *Recorder) serveAWSKMS(w http.ResponseWriter, req *http.Request, body []byte) error {
	op := strings.TrimPrefix(req.Header.Get("X-Amz-Target"), "TrentService.")
	r.awsActions["kms:"+op] = true
	var in struct {
		KeyID                string `json:"KeyId"`
		TargetKeyID          string `json:"TargetKeyId"`
		AliasName            string
		Description          string
		KeyUsage             string
		KeySpec              string
		MultiRegion          bool
		RotationPeriodInDays int
		Tags                 []struct{ TagKey, TagValue string }
	}
	if len(body) > 0 {
		if err := json.Unmarshal(body, &in); err != nil {
			return err
		}
	}
	region := "us-east-1"
	if m := signedRegion.FindStringSubmatch(req.Header.Get("Authorization")); m != nil {
		region = m[1]
	}
	switch op {
	case "DescribeKey":
		id := r.kmsKeyID(in.KeyID)
		if id == "" {
			w.Header().Set("Content-Type", "application/x-amz-json-1.1")
			w.WriteHeader(http.StatusBadRequest)
			return json.NewEncoder(w).Encode(map[string]string{
				"__type": "NotFoundException", "message": "Alias or key " + in.KeyID + " is not found.",
			})
		}
		return writeKMS(w, map[string]any{"KeyMetadata": r.kmsKeyMetadata(id)})
	case "CreateKey":
		id := fmt.Sprintf("00000000-0000-0000-0000-%012d", len(r.kmsKeys)+1)
		values := map[string]any{
			"description":              in.Description,
			"key_usage":                orDefault(in.KeyUsage, "ENCRYPT_DECRYPT"),
			"customer_master_key_spec": orDefault(in.KeySpec, "SYMMETRIC_DEFAULT"),
			"is_enabled":               true,
			"enable_key_rotation":      false,
			"multi_region":             in.MultiRegion,
			"arn":                      "arn:aws:kms:" + region + ":" + AccountID + ":key/" + id,
			"key_id":                   id,
		}
		if len(in.Tags) > 0 {
			tags := map[string]any{}
			for _, t := range in.Tags {
				tags[t.TagKey] = t.TagValue
			}
			values["tags"] = tags
		}
		r.kmsKeys[id] = r.plan.add("aws_kms_key", awsProvider, orDefault(in.Description, id), values)
		return writeKMS(w, map[string]any{"KeyMetadata": r.kmsKeyMetadata(id)})
	case "EnableKeyRotation":
		key := r.kmsKeys[r.kmsKeyID(in.KeyID)]
		if key == nil {
			return errUnmapped{"KMS EnableKeyRotation on unknown key " + in.KeyID}
		}
		key.values["enable_key_rotation"] = true
		if in.RotationPeriodInDays > 0 {
			key.values["rotation_period_in_days"] = in.RotationPeriodInDays
		}
		return writeKMS(w, map[string]any{})
	case "CreateAlias":
		id := r.kmsKeyID(in.TargetKeyID)
		r.aliases[in.AliasName] = id
		r.plan.add("aws_kms_alias", awsProvider, in.AliasName, map[string]any{
			attrName:        in.AliasName,
			"target_key_id": r.link(r.kmsKeys, id, id, "key_id"),
		})
		return writeKMS(w, map[string]any{})
	case "ScheduleKeyDeletion":
		r.deleted = append(r.deleted, "kms-key "+r.kmsKeyID(in.KeyID))
		return writeKMS(w, map[string]any{"KeyId": in.KeyID, "KeyState": "PendingDeletion", "PendingWindowInDays": 30})
	case "DeleteAlias":
		r.deleted = append(r.deleted, "kms-alias "+in.AliasName)
		delete(r.aliases, in.AliasName)
		return writeKMS(w, map[string]any{})
	}
	return errUnmapped{"KMS " + op}
}

func orDefault(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

func writeKMS(w http.ResponseWriter, v any) error {
	w.Header().Set("Content-Type", "application/x-amz-json-1.1")
	return json.NewEncoder(w).Encode(v)
}

// kmsKeyID resolves a key ID, key ARN or alias to a recorded key's ID.
func (r *Recorder) kmsKeyID(id string) string {
	if _, ok := r.kmsKeys[id]; ok {
		return id
	}
	if key, ok := r.aliases[id]; ok {
		return key
	}
	for k, res := range r.kmsKeys {
		if res.values["arn"] == id {
			return k
		}
	}
	return ""
}

func (r *Recorder) kmsKeyMetadata(id string) map[string]any {
	v := r.kmsKeys[id].values
	return map[string]any{
		"KeyId": id, "Arn": v["arn"], "AWSAccountId": AccountID, "Enabled": true, "KeyState": "Enabled",
		"KeyUsage": v["key_usage"], "KeySpec": v["customer_master_key_spec"], "KeyManager": "CUSTOMER",
		"Description": v["description"], "CreationDate": 1767225600,
	}
}

// s3Actions are the IAM actions each S3 request serveS3 answers needs, by
// method and subresource. Deleting a batch of objects deletes versions too.
var s3Actions = map[string][]string{
	"GET ":                  {"s3:ListAllMyBuckets"},
	"PUT ":                  {"s3:CreateBucket"},
	"PUT publicAccessBlock": {"s3:PutBucketPublicAccessBlock"},
	"PUT versioning":        {"s3:PutBucketVersioning"},
	"PUT encryption":        {"s3:PutEncryptionConfiguration"},
	"PUT policy":            {"s3:PutBucketPolicy"},
	"PUT lifecycle":         {"s3:PutLifecycleConfiguration"},
	"PUT tagging":           {"s3:PutBucketTagging"},
	"GET versions":          {"s3:ListBucketVersions"},
	"POST delete":           {"s3:DeleteObject", "s3:DeleteObjectVersion"},
	"DELETE ":               {"s3:DeleteBucket"},
}

// serveS3 answers the path-style S3 REST API.
func (r *Recorder) serveS3(w http.ResponseWriter, req *http.Request, body []byte) error {
	bucket := strings.Trim(req.URL.Path, "/")
	sub := ""
	for k := range req.URL.Query() {
		if k != "x-id" {
			sub = k
		}
	}
	bucketRef := r.link(r.buckets, bucket, bucket, "id")
	for _, action := range s3Actions[req.Method+" "+sub] {
		r.awsActions[action] = true
	}
	switch req.Method + " " + sub {
	case "GET ":
		if bucket != "" {
			break
		}
		return writeXML(w, `<ListAllMyBucketsResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/">`+
			`<Owner><ID>cloudscan</ID></Owner><Buckets/></ListAllMyBucketsResult>`)
	case "PUT ":
		if strings.Contains(bucket, "/") {
			break
		}
		var conf struct{ LocationConstraint string }
		if len(body) > 0 {
			if err := xml.Unmarshal(body, &conf); err != nil {
				return err
			}
		}
		values := map[string]any{
			attrBucket:            bucket,
			"region":              orDefault(conf.LocationConstraint, "us-east-1"),
			"force_destroy":       false,
			"object_lock_enabled": req.Header.Get("X-Amz-Bucket-Object-Lock-Enabled") == "true",
		}
		if acl := req.Header.Get("X-Amz-Acl"); acl != "" {
			values["acl"] = acl
		}
		r.buckets[bucket] = r.plan.add("aws_s3_bucket", awsProvider, bucket, values)
		w.Header().Set("Location", "/"+bucket)
		return nil
	case "PUT publicAccessBlock":
		var c struct{ BlockPublicAcls, IgnorePublicAcls, BlockPublicPolicy, RestrictPublicBuckets bool }
		if err := xml.Unmarshal(body, &c); err != nil {
			return err
		}
		r.plan.add("aws_s3_bucket_public_access_block", awsProvider, bucket, map[string]any{
			attrBucket:                bucketRef,
			"block_public_acls":       c.BlockPublicAcls,
			"ignore_public_acls":      c.IgnorePublicAcls,
			"block_public_policy":     c.BlockPublicPolicy,
			"restrict_public_buckets": c.RestrictPublicBuckets,
		})
		return nil
	case "PUT versioning":
		var c struct{ Status, MfaDelete string }
		if err := xml.Unmarshal(body, &c); err != nil {
			return err
		}
		conf := map[string]any{"status": c.Status}
		if c.MfaDelete != "" {
			conf["mfa_delete"] = c.MfaDelete
		}
		r.plan.add("aws_s3_bucket_versioning", awsProvider, bucket, map[string]any{
			attrBucket:                 bucketRef,
			"versioning_configuration": []any{conf},
		})
		return nil
	case "PUT encryption":
		var c struct {
			Rule []struct {
				ApplyServerSideEncryptionByDefault struct {
					SSEAlgorithm   string
					KMSMasterKeyID string
				}
				BucketKeyEnabled bool
			}
		}
		if err := xml.Unmarshal(body, &c); err != nil {
			return err
		}
		rules := make([]any, 0, len(c.Rule))
		for _, rule := range c.Rule {
			def := map[string]any{"sse_algorithm": rule.ApplyServerSideEncryptionByDefault.SSEAlgorithm}
			if key := rule.ApplyServerSideEncryptionByDefault.KMSMasterKeyID; key != "" {
				def["kms_master_key_id"] = r.link(r.kmsKeys, r.kmsKeyID(key), key, "arn")
			}
			rules = append(rules, map[string]any{
				"bucket_key_enabled":                      rule.BucketKeyEnabled,
				"apply_server_side_encryption_by_default": []any{def},
			})
		}
		r.plan.add("aws_s3_bucket_server_side_encryption_configuration", awsProvider, bucket, map[string]any{
			attrBucket: bucketRef,
			"rule":     rules,
		})
		return nil
	case "PUT policy":
		r.plan.add("aws_s3_bucket_policy", awsProvider, bucket, map[string]any{
			attrBucket: bucketRef,
			"policy":   normalisePolicy(string(body)),
		})
		return nil
	case "PUT lifecycle":
		return r.recordLifecycle(bucket, bucketRef, body)
	case "PUT tagging":
		var t struct {
			TagSet struct {
				Tag []struct{ Key, Value string }
			}
		}
		if err := xml.Unmarshal(body, &t); err != nil {
			return err
		}
		res := r.buckets[bucket]
		if res == nil {
			return errUnmapped{"S3 tagging of unrecorded bucket " + bucket}
		}
		tags := map[string]any{}
		for _, tag := range t.TagSet.Tag {
			tags[tag.Key] = tag.Value
		}
		res.values["tags"] = tags
		return nil
	case "GET versions":
		return writeXML(w, `<ListVersionsResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><Name>`+
			xmlEscape(bucket)+`</Name><IsTruncated>false</IsTruncated></ListVersionsResult>`)
	case "POST delete":
		return writeXML(w, `<DeleteResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/"/>`)
	case "DELETE ":
		r.deleted = append(r.deleted, "s3-bucket "+bucket)
		w.WriteHeader(http.StatusNoContent)
		return nil
	}
	return errUnmapped{"S3 " + req.Method + " " + req.URL.RequestURI()}
}

// recordLifecycle maps PutBucketLifecycleConfiguration.
func (r *Recorder) recordLifecycle(bucket string, bucketRef any, body []byte) error {
	var c struct {
		Rule []struct {
			ID     string
			Status string
			Filter *struct {
				Prefix *string
			}
			Expiration *struct {
				Days                      int
				ExpiredObjectDeleteMarker *bool
			}
			NoncurrentVersionExpiration *struct {
				NoncurrentDays int
			}
			AbortIncompleteMultipartUpload *struct {
				DaysAfterInitiation int
			}
		}
	}
	if err := xml.Unmarshal(body, &c); err != nil {
		return err
	}
	rules := make([]any, 0, len(c.Rule))
	for _, rule := range c.Rule {
		values := map[string]any{"id": rule.ID, "status": rule.Status}
		if rule.Filter != nil && rule.Filter.Prefix != nil {
			values["filter"] = []any{map[string]any{"prefix": *rule.Filter.Prefix}}
		}
		if e := rule.Expiration; e != nil {
			exp := map[string]any{}
			if e.Days > 0 {
				exp["days"] = e.Days
			}
			if e.ExpiredObjectDeleteMarker != nil {
				exp["expired_object_delete_marker"] = *e.ExpiredObjectDeleteMarker
			}
			values["expiration"] = []any{exp}
		}
		if n := rule.NoncurrentVersionExpiration; n != nil {
			values["noncurrent_version_expiration"] = []any{map[string]any{"noncurrent_days": n.NoncurrentDays}}
		}
		if a := rule.AbortIncompleteMultipartUpload; a != nil {
			values["abort_incomplete_multipart_upload"] = []any{map[string]any{"days_after_initiation": a.DaysAfterInitiation}}
		}
		rules = append(rules, values)
	}
	r.plan.add("aws_s3_bucket_lifecycle_configuration", awsProvider, bucket, map[string]any{
		attrBucket: bucketRef,
		"rule":     rules,
	})
	return nil
}
