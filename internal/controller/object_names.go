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
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strings"

	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	hyperv1 "hyperspike.io/forge-operator/api/v1"
	hclient "hyperspike.io/forge-operator/internal/client"
)

// objectPrefixAnnotation records on a Gitea the name prefix of its cloud
// resources: hclient.NamePrefix, or hclient.LegacyNamePrefix for a Gitea
// whose bucket was created before the rename to forge-operator. The bucket,
// user, role, KMS key and backup bucket of one Gitea all share it, and keep
// it for the Gitea's life.
const objectPrefixAnnotation = "hyperspike.io/object-name-prefix"

// objectPrefix returns the name prefix of the Gitea's cloud resources. A
// Gitea without the annotation that already holds the object finalizer had
// its resources created by a release from before the rename, which neither
// recorded a prefix nor used any but the legacy one.
func objectPrefix(gitea *hyperv1.Gitea) string {
	switch p := gitea.Annotations[objectPrefixAnnotation]; p {
	case hclient.NamePrefix, hclient.LegacyNamePrefix:
		return p
	}
	if controllerutil.ContainsFinalizer(gitea, objectFinalizer) {
		return hclient.LegacyNamePrefix
	}
	return hclient.NamePrefix
}

// setObjectPrefix records prefix on the Gitea, in memory; upsertObject
// stores it with the finalizer.
func setObjectPrefix(gitea *hyperv1.Gitea, prefix string) {
	if gitea.Annotations == nil {
		gitea.Annotations = map[string]string{}
	}
	gitea.Annotations[objectPrefixAnnotation] = prefix
}

var (
	// S3 bucket names: 3 to 63 lowercase letters, digits, dots and hyphens,
	// starting and ending with a letter or digit, without adjacent dots.
	// GCS takes the same for names without dots, and only allows dots in
	// names of domains the project has verified.
	bucketNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)
	// GCP service account IDs: 6 to 30 lowercase letters, digits and
	// hyphens, starting with a letter and ending with a letter or digit.
	gcpAccountIDRE = regexp.MustCompile(`^[a-z][a-z0-9-]{4,28}[a-z0-9]$`)
	// IAM user names: up to 64 letters, digits and +=,.@_-.
	iamUserNameRE = regexp.MustCompile(`^[\w+=,.@-]{1,64}$`)
)

// objectBucketName returns the name of the Gitea's bucket,
// <prefix>-<name>-<namespace>-<ingress host> (see objectPrefix). Earlier
// releases always used that name, so it is kept whenever the provider
// accepts it and existing buckets are still found. Otherwise (too long, no ingress host, or dots on GCS) the name is
// shortened, with a hash of the full name to keep it unique.
func objectBucketName(gitea *hyperv1.Gitea) string {
	full := objectPrefix(gitea) + "-" + gitea.Name + "-" + gitea.Namespace + "-" + gitea.Spec.Ingress.Host
	gcs := objectStorageType(gitea) == GCS
	if bucketNameRE.MatchString(full) && !strings.Contains(full, "..") && (!gcs || !strings.Contains(full, ".")) {
		return full
	}
	return hashedName(full, 63)
}

// objectUserName returns the name of the cloud user (an IAM user, or a GCP
// service account) that the Gitea accesses its bucket as. As with the
// bucket, the earlier name <prefix>-<name>-<namespace> is kept when the
// provider accepts it; GCP service account IDs are limited to 30 characters.
func objectUserName(gitea *hyperv1.Gitea) string {
	full := objectPrefix(gitea) + "-" + gitea.Name + "-" + gitea.Namespace
	switch objectStorageType(gitea) {
	case GCS:
		if gcpAccountIDRE.MatchString(full) {
			return full
		}
		return hashedName(full, 30)
	default:
		if iamUserNameRE.MatchString(full) {
			return full
		}
		return hashedName(full, 64)
	}
}

func objectStorageType(gitea *hyperv1.Gitea) string {
	if gitea.Spec.ObjectStorage == nil {
		return ""
	}
	return gitea.Spec.ObjectStorage.Type
}

// hashedName shortens full to at most max characters valid in every
// provider's names: lowercase letters, digits and hyphens, starting with a
// letter. It keeps as much of full as fits, then a hyphen and 8 hex digits of
// full's SHA-256, so different full names stay distinct.
func hashedName(full string, max int) string {
	sum := sha256.Sum256([]byte(full))
	hash := hex.EncodeToString(sum[:])[:8]
	var b strings.Builder
	for _, r := range strings.ToLower(full) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	head := b.String()
	if len(head) > max-len(hash)-1 {
		head = head[:max-len(hash)-1]
	}
	head = strings.TrimRight(head, "-")
	return head + "-" + hash
}
