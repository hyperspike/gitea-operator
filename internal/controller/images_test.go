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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	hyperv1 "hyperspike.io/forge-operator/api/v1"
)

var _ = Describe("image registry override", func() {
	setRegistry := func(r string) {
		old := ImageRegistry
		Expect(SetImageRegistry(r)).To(Succeed())
		DeferCleanup(func() { ImageRegistry = old })
	}

	It("leaves default images alone when no registry is set", func() {
		setRegistry("")
		Expect(defaultImage(runnerImage)).To(Equal(runnerImage))
		Expect(defaultImage(cnpgImage)).To(Equal(cnpgImage))
	})

	DescribeTable("moves a default image onto the registry, keeping its path and tag",
		func(ref, want string) {
			setRegistry("registry.internal/mirror/")
			Expect(defaultImage(ref)).To(Equal(want))
		},
		Entry("ghcr.io", "ghcr.io/hyperspike/anvil:v0.6.0", "registry.internal/mirror/hyperspike/anvil:v0.6.0"),
		Entry("nested path", "data.forgejo.org/forgejo/runner:13.3.0", "registry.internal/mirror/forgejo/runner:13.3.0"),
		Entry("Docker Hub, no registry", "gitea/runner:6.1.0", "registry.internal/mirror/gitea/runner:6.1.0"),
		Entry("Docker Hub official image", "docker:29.10.1-dind", "registry.internal/mirror/library/docker:29.10.1-dind"),
		Entry("explicit docker.io official image", "docker.io/postgres:17", "registry.internal/mirror/library/postgres:17"),
		Entry("explicit docker.io", "docker.io/gitea/gitea:1.27.3", "registry.internal/mirror/gitea/gitea:1.27.3"),
		Entry("registry with a port", "localhost:5000/anvil:latest", "registry.internal/mirror/anvil:latest"),
		Entry("localhost", "localhost/anvil:latest", "registry.internal/mirror/anvil:latest"),
		Entry("digest", "quay.io/prometheuscommunity/postgres-exporter@sha256:0123abcd",
			"registry.internal/mirror/prometheuscommunity/postgres-exporter@sha256:0123abcd"),
	)

	DescribeTable("rejects a registry that isn't a host and path",
		func(r string) {
			old := ImageRegistry
			Expect(SetImageRegistry(r)).NotTo(Succeed())
			Expect(ImageRegistry).To(Equal(old))
		},
		Entry("scheme", "https://registry.internal"),
		Entry("digest", "registry.internal/anvil@sha256:0123"),
		Entry("space", "registry internal"),
		Entry("tag", "registry.internal/mirror:v1"),
		Entry("uppercase path", "registry.internal/Mirror"),
		Entry("leading slash", "/registry.internal"),
		Entry("empty path component", "registry.internal//mirror"),
	)

	DescribeTable("accepts a registry host, port and path",
		func(r, want string) {
			setRegistry(r)
			Expect(ImageRegistry).To(Equal(want))
		},
		Entry("host", "registry.internal", "registry.internal"),
		Entry("port and path", "registry.internal:5000/team/mirror", "registry.internal:5000/team/mirror"),
		Entry("trailing slashes", "registry.internal/mirror//", "registry.internal/mirror"),
		Entry("separators", "Registry.internal/a_b/c-d/e.f", "Registry.internal/a_b/c-d/e.f"),
	)

	Context("forge image", func() {
		forge := func(image string) *hyperv1.Forge {
			return &hyperv1.Forge{
				ObjectMeta: metav1.ObjectMeta{Name: "mirrored", Namespace: "default"},
				Spec:       hyperv1.ForgeSpec{Image: image},
			}
		}

		It("runs the default Gitea when spec.image is unset", func() {
			setRegistry("")
			Expect(forgeImage(forge(""))).To(Equal(defaultForgeImage))
		})

		It("pulls the default forge and anvil from the registry", func() {
			setRegistry("registry.internal/mirror")
			g := forge("")
			Expect(forgeImage(g)).To(Equal("registry.internal/mirror/gitea/gitea:1.27.3"))
			Expect(anvilImage(g)).To(HavePrefix("registry.internal/mirror/hyperspike/anvil:"))
			for _, c := range initContainers(g) {
				Expect(c.Image).To(HavePrefix("registry.internal/mirror/"), c.Name)
			}
		})

		It("pulls the rootless variant of the default forge from the registry", func() {
			setRegistry("registry.internal/mirror")
			g := forge("")
			g.Spec.Rootless = true
			Expect(image(g)).To(Equal("registry.internal/mirror/gitea/gitea:1.27.3-rootless"))
		})

		It("runs Gitea when the mirror's name says forgejo", func() {
			setRegistry("forgejo-mirror.corp/hub")
			g := forge("")
			Expect(isForgejo(forgeImage(g))).To(BeFalse())
			Expect(anvilImage(g)).NotTo(HaveSuffix("-forgejo"))
			Expect(isForgejo(forge("forgejo-mirror.corp/hub/forgejo/forgejo:17.0.2").Spec.Image)).To(BeTrue())
		})

		It("uses spec.image as given", func() {
			setRegistry("registry.internal/mirror")
			Expect(forgeImage(forge("codeberg.org/forgejo/forgejo:17.0.2"))).
				To(Equal("codeberg.org/forgejo/forgejo:17.0.2"))
		})
	})
})
