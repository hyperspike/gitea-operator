/*
Copyright 2026 Dan Molik.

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
	"fmt"
	"regexp"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	hyperv1 "hyperspike.io/forge-operator/api/v1"
)

// The oldest forge releases the operator supports. anvil reads and writes
// the forge's database with the models of the release it was built
// against, and older schemas lack columns those models use: creating the
// admin fails on Forgejo 10 and earlier. anvil's make
// test-integration-minimum runs the backends against these releases in CI;
// keep its images in step with these.
var (
	minGiteaVersion   = forgeVersion{1, 20, 0}
	minForgejoVersion = forgeVersion{11, 0, 0}
)

// conditionForgeVersionSupported reports whether spec.image is a release
// the operator supports. It doesn't stop the reconcile.
const conditionForgeVersionSupported = "ForgeVersionSupported"

const reasonUnsupportedVersion = "UnsupportedVersion"

// forgeVersion is a forge release's major, minor and patch version.
type forgeVersion struct{ major, minor, patch int }

func (v forgeVersion) less(o forgeVersion) bool {
	if v.major != o.major {
		return v.major < o.major
	}
	if v.minor != o.minor {
		return v.minor < o.minor
	}
	return v.patch < o.patch
}

// String returns major.minor, adding .patch when it isn't zero.
func (v forgeVersion) String() string {
	if v.patch != 0 {
		return fmt.Sprintf("%d.%d.%d", v.major, v.minor, v.patch)
	}
	return fmt.Sprintf("%d.%d", v.major, v.minor)
}

// versionTag matches release tags: 1.27.3, 1.27, 17, v1.27.3, and those
// with a suffix such as -rootless. It matches the versions the forges' APIs
// report too: 1.27.3+dev-12-gabc, and Forgejo's 11.0.1+gitea-1.22.0.
var versionTag = regexp.MustCompile(`^v?(\d+)(?:\.(\d+))?(?:\.(\d+))?(?:[-+].*)?$`)

// parseVersion parses a release version, as an image tag or a forge's API
// gives it.
func parseVersion(s string) (v forgeVersion, ok bool) {
	m := versionTag.FindStringSubmatch(s)
	if m == nil {
		return v, false
	}
	v.major, _ = strconv.Atoi(m[1])
	if m[2] != "" {
		v.minor, _ = strconv.Atoi(m[2])
	}
	if m[3] != "" {
		v.patch, _ = strconv.Atoi(m[3])
	}
	return v, true
}

// imageVersion returns the release an image's tag names. ok is false for an
// image with no tag, or a tag that isn't a version (latest, nightly).
func imageVersion(img string) (v forgeVersion, ok bool) {
	if i := strings.Index(img, "@"); i >= 0 {
		img = img[:i]
	}
	i := strings.LastIndex(img, ":")
	if i <= strings.LastIndex(img, "/") {
		return v, false
	}
	return parseVersion(img[i+1:])
}

// markForgeVersion records whether spec.image is a supported release, and
// warns once when it becomes one that isn't.
func (r *ForgeReconciler) markForgeVersion(gitea *hyperv1.Forge) {
	forge, minimum := "Gitea", minGiteaVersion
	if isForgejo(gitea.Spec.Image) {
		forge, minimum = "Forgejo", minForgejoVersion
	}
	v, ok := imageVersion(gitea.Spec.Image)
	switch {
	case !ok:
		markGitea(gitea, conditionForgeVersionSupported, metav1.ConditionUnknown, "UnknownVersion",
			fmt.Sprintf("can't tell the %s release from %s; the operator supports %s %s and later",
				forge, gitea.Spec.Image, forge, minimum))
	case v.less(minimum):
		msg := fmt.Sprintf("%s %s is older than %s, the oldest release the operator supports; creating the admin may fail",
			forge, v, minimum)
		if !meta.IsStatusConditionFalse(gitea.Status.Conditions, conditionForgeVersionSupported) {
			r.Recorder.Eventf(gitea, nil, corev1.EventTypeWarning, reasonUnsupportedVersion, "CheckVersion", "%s", msg)
		}
		markGitea(gitea, conditionForgeVersionSupported, metav1.ConditionFalse, reasonUnsupportedVersion, msg)
	default:
		markGitea(gitea, conditionForgeVersionSupported, metav1.ConditionTrue, "Supported",
			fmt.Sprintf("%s %s is supported", forge, v))
	}
}
