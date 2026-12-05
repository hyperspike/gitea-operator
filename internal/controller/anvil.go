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
	"regexp"
	"strings"

	hyperv1 "hyperspike.io/forge-operator/api/v1"
)

// Version is the operator release this binary was built from, set with
//
//	-ldflags "-X hyperspike.io/forge-operator/internal/controller.Version=v0.0.19"
//
// anvil is released with the operator, so the sidecar image uses the same tag.
var Version = ""

const (
	anvilRepository = "ghcr.io/hyperspike/anvil"
	anvilContainer  = "anvil"
)

// releaseTag matches tags anvil images are published for: v1.2.3 and
// pre-releases such as v1.2.3-rc.1, but not git describe output for an
// untagged commit (v1.2.3-4-gabc1234), which has no image.
var releaseTag = regexp.MustCompile(`^v\d+\.\d+\.\d+(-(alpha|beta|rc)(\.?\d+)*)?$`)

// ReleaseVersion returns Version when it is a release tag, and "" for a
// development or untagged build.
func ReleaseVersion() string {
	if releaseTag.MatchString(Version) {
		return Version
	}
	return ""
}

// anvilImage returns the anvil sidecar image for a Gitea instance: the build
// matching the operator's release, in its Forgejo variant when spec.image is
// a Forgejo image (Forgejo's database has diverged from Gitea's). Builds
// without a release version (local and CI builds) use latest.
func anvilImage(gitea *hyperv1.Forge) string {
	tag := "latest"
	if releaseTag.MatchString(Version) {
		tag = Version
	}
	if isForgejo(forgeImage(gitea)) {
		tag += "-forgejo"
	}
	return defaultImage(anvilRepository + ":" + tag)
}

// isForgejo reports whether an image reference names a Forgejo image, e.g.
// codeberg.org/forgejo/forgejo:17.0.2. Only the repository is matched, so a
// tag or digest can't trigger it. GiteaSpec's CEL rule against Forgejo on
// azure storage matches the same way; change both together. The
// --image-registry prefix is ignored, since it names the mirror rather than
// the forge: a default Gitea pulled from forgejo-mirror.corp is still Gitea.
func isForgejo(img string) bool {
	repo := img
	if ImageRegistry != "" {
		repo = strings.TrimPrefix(repo, ImageRegistry+"/")
	}
	if i := strings.Index(repo, "@"); i >= 0 {
		repo = repo[:i]
	}
	if i := strings.LastIndex(repo, ":"); i > strings.LastIndex(repo, "/") {
		repo = repo[:i]
	}
	return strings.Contains(strings.ToLower(repo), "forgejo")
}
