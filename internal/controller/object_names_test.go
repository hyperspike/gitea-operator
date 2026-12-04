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
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	hyperspikeiov1 "hyperspike.io/forge-operator/api/v1"
)

var _ = Describe("Object storage names", func() {
	gitea := func(name, namespace, host, storageType string) *hyperspikeiov1.Gitea {
		return &hyperspikeiov1.Gitea{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
			Spec: hyperspikeiov1.GiteaSpec{
				Ingress:       hyperspikeiov1.IngressSpec{Host: host},
				ObjectStorage: &hyperspikeiov1.ObjectSpec{Type: storageType},
			},
		}
	}
	long := strings.Repeat("a", 60)

	DescribeTable("buckets",
		func(g *hyperspikeiov1.Gitea, want string) {
			got := objectBucketName(g)
			if want != "" {
				Expect(got).To(Equal(want))
			}
			Expect(len(got)).To(BeNumerically("<=", 63))
			Expect(got).To(MatchRegexp(`^[a-z0-9][a-z0-9.-]*[a-z0-9]$`))
		},
		Entry("keeps the earlier name on S3", gitea("git", "default", "git.example.com", S3),
			"forge-operator-git-default-git.example.com"),
		Entry("keeps the earlier name on MinIO", gitea("git", "default", "git.example.com", "minio"),
			"forge-operator-git-default-git.example.com"),
		Entry("keeps a GCS name without dots", gitea("git", "default", "localhost", GCS),
			"forge-operator-git-default-localhost"),
		Entry("drops the dots GCS refuses", gitea("git", "default", "git.example.com", GCS), ""),
		Entry("shortens a long name", gitea(long, "default", "git.example.com", S3), ""),
		Entry("doesn't end in a hyphen without an ingress host", gitea("git", "default", "", S3), ""),
	)

	It("has no dots on GCS", func() {
		Expect(objectBucketName(gitea("git", "default", "git.example.com", GCS))).NotTo(ContainSubstring("."))
	})

	It("keeps shortened names distinct", func() {
		a := objectBucketName(gitea(long+"-one", "default", "git.example.com", S3))
		b := objectBucketName(gitea(long+"-two", "default", "git.example.com", S3))
		Expect(a).NotTo(Equal(b))
	})

	DescribeTable("users",
		func(g *hyperspikeiov1.Gitea, want string, max int) {
			got := objectUserName(g)
			if want != "" {
				Expect(got).To(Equal(want))
			}
			Expect(len(got)).To(BeNumerically("<=", max))
		},
		Entry("keeps the earlier name on S3", gitea("forge", "gitea-system", "", S3),
			"forge-operator-forge-gitea-system", 64),
		Entry("keeps a GCP account ID that fits", gitea("git", "default", "", GCS),
			"forge-operator-git-default", 30),
		Entry("shortens a GCP account ID past 30 characters", gitea("forge", "gitea-system", "", GCS), "", 30),
		Entry("shortens an IAM user name past 64 characters", gitea(long, "default", "", S3), "", 64),
	)

	It("gives GCP an account ID it accepts", func() {
		Expect(objectUserName(gitea("Forge", "gitea-system", "", GCS))).To(MatchRegexp(`^[a-z][a-z0-9-]{4,28}[a-z0-9]$`))
	})
})
