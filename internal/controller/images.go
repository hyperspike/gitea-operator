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
	"fmt"
	"regexp"
	"strings"

	hyperv1 "hyperspike.io/forge-operator/api/v1"
)

// defaultForgeImage is the forge a Forge runs when spec.image is unset: the
// Gitea release this operator version is tested with.
const defaultForgeImage = "gitea/gitea:1.27.3"

// The database images a Forge's Postgres provider runs: cnpgImage for
// CloudNativePG clusters, and postgresExporterImage as the Zalando cluster's
// metrics sidecar when spec.prometheus is set.
const (
	cnpgImage             = "ghcr.io/cloudnative-pg/postgresql:17"
	postgresExporterImage = "quay.io/prometheuscommunity/postgres-exporter:v0.15.0"
)

// ImageRegistry, set by --image-registry, is the registry (and optional path
// prefix) every image the operator defaults is pulled from instead of its
// upstream registry, for clusters that can only reach a mirror. Images set
// in a spec are used as given. Empty keeps the upstream registries.
var ImageRegistry = ""

// imageRegistryPattern is a registry host with an optional port, then
// optional repository path components, as an image reference spells them:
// the path is lowercase, and a tag, digest or empty component would make
// every image built on it invalid.
var imageRegistryPattern = regexp.MustCompile(
	`^[a-zA-Z0-9]([a-zA-Z0-9-]*[a-zA-Z0-9])?(\.[a-zA-Z0-9]([a-zA-Z0-9-]*[a-zA-Z0-9])?)*(:[0-9]+)?` +
		`(/[a-z0-9]+((\.|_|__|-+)[a-z0-9]+)*)*$`)

// SetImageRegistry validates and sets ImageRegistry. It takes a registry
// host with an optional port and path, such as registry.internal/mirror,
// without a scheme, tag or digest. Trailing slashes are dropped.
func SetImageRegistry(registry string) error {
	registry = strings.TrimRight(registry, "/")
	if strings.Contains(registry, "://") {
		return fmt.Errorf("image registry %q must not have a scheme", registry)
	}
	if registry != "" && !imageRegistryPattern.MatchString(registry) {
		return fmt.Errorf("image registry %q must be a registry host with an optional port and a lowercase path, without a tag or digest", registry)
	}
	ImageRegistry = registry
	return nil
}

// defaultImage returns a default image reference, moved onto ImageRegistry
// when it is set. The repository path, tag and digest are kept:
// ghcr.io/hyperspike/anvil:v0.6.0 becomes
// registry.internal/mirror/hyperspike/anvil:v0.6.0.
func defaultImage(ref string) string {
	if ImageRegistry == "" {
		return ref
	}
	return ImageRegistry + "/" + imagePath(ref)
}

// imagePath returns an image reference without its registry. A reference
// without one is on Docker Hub, whose official images (docker:29-dind) live
// under library/, so they keep that prefix on the mirror.
func imagePath(ref string) string {
	host, rest, ok := strings.Cut(ref, "/")
	if !ok {
		return "library/" + ref
	}
	if !strings.ContainsAny(host, ".:") && host != "localhost" {
		return ref
	}
	if (host == "docker.io" || host == "index.docker.io") && !strings.Contains(rest, "/") {
		return "library/" + rest
	}
	return rest
}

// forgeImage returns the forge image a Forge runs: spec.image, or the
// operator's default on ImageRegistry when it is unset.
func forgeImage(gitea *hyperv1.Forge) string {
	if gitea.Spec.Image != "" {
		return gitea.Spec.Image
	}
	return defaultImage(defaultForgeImage)
}
