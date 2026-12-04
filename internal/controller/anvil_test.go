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
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	hyperspikeiov1 "hyperspike.io/forge-operator/api/v1"
)

var _ = Describe("anvil sidecar image", func() {
	withImage := func(img string) *hyperspikeiov1.Gitea {
		return &hyperspikeiov1.Gitea{Spec: hyperspikeiov1.GiteaSpec{Image: img}}
	}
	setVersion := func(v string) {
		old := Version
		Version = v
		DeferCleanup(func() { Version = old })
	}

	DescribeTable("picks the forge variant from spec.image",
		func(img, want string) {
			setVersion("v0.0.19")
			Expect(anvilImage(withImage(img))).To(Equal(want))
		},
		Entry("Gitea", "gitea/gitea:1.27.3", "ghcr.io/hyperspike/anvil:v0.0.19"),
		Entry("Gitea rootless", "gitea/gitea:1.27.3-rootless", "ghcr.io/hyperspike/anvil:v0.0.19"),
		Entry("Forgejo", "codeberg.org/forgejo/forgejo:17.0.2", "ghcr.io/hyperspike/anvil:v0.0.19-forgejo"),
		Entry("Forgejo mirror on a registry with a port", "registry.local:5000/forgejo:17.0.2",
			"ghcr.io/hyperspike/anvil:v0.0.19-forgejo"),
		Entry("Forgejo by digest", "codeberg.org/forgejo/forgejo@sha256:0123abcd",
			"ghcr.io/hyperspike/anvil:v0.0.19-forgejo"),
		Entry("a tag mentioning forgejo isn't Forgejo", "gitea/gitea:forgejo-compat", "ghcr.io/hyperspike/anvil:v0.0.19"),
	)

	DescribeTable("uses the operator's release tag, or latest for development builds",
		func(version, want string) {
			setVersion(version)
			Expect(anvilImage(withImage("gitea/gitea:1.27.3"))).To(Equal(want))
		},
		Entry("release", "v0.0.19", "ghcr.io/hyperspike/anvil:v0.0.19"),
		Entry("pre-release", "v0.1.0-rc.1", "ghcr.io/hyperspike/anvil:v0.1.0-rc.1"),
		Entry("unset", "", "ghcr.io/hyperspike/anvil:latest"),
		Entry("git describe of an untagged commit", "v0.0.18-3-gabc1234-dirty", "ghcr.io/hyperspike/anvil:latest"),
	)
})
