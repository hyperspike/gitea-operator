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
	"context"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	hclient "hyperspike.io/gitea-operator/internal/client"
)

// The object storage clients provision the bucket and credentials Gitea's
// objectStorage uses. One Moto server stands in for AWS S3 and IAM, and for
// the S3-compatible store the minio provider talks to: MinIO no longer
// publishes container images, and that provider only uses the S3 bucket API.
// GCS needs the GCE metadata server and real IAM, which have no local
// emulator, so it isn't covered here.
var _ = Describe("Object storage clients", Ordered, func() {
	var endpoint string

	BeforeAll(func() {
		ctx := context.Background()
		ctr, err := testcontainers.Run(ctx, envOr("MOTO_IMAGE", "motoserver/moto:5.1.20"),
			testcontainers.WithExposedPorts("5000/tcp"),
			testcontainers.WithWaitStrategy(wait.ForHTTP("/moto-api/").WithPort("5000/tcp")),
		)
		DeferCleanup(func() {
			if ctr != nil {
				_ = ctr.Terminate(context.Background())
			}
		})
		Expect(err).NotTo(HaveOccurred())
		endpoint, err = ctr.PortEndpoint(ctx, "5000/tcp", "http")
		Expect(err).NotTo(HaveOccurred())
	})

	Context("minio", func() {
		It("creates, lists and deletes a bucket", func() {
			obj, err := hclient.NewObjectClient(context.Background(), &hclient.ObjectOpts{
				CloudProvider: "minio",
				Endpoint:      strings.TrimPrefix(endpoint, "http://"),
				AccessKey:     "test",
				SecretKey:     "test",
			})
			Expect(err).NotTo(HaveOccurred())

			Expect(obj.Provider()).To(Equal("minio"))
			Expect(obj.CreateBucket("gitea-minio")).To(Succeed())
			Expect(obj.ListBuckets()).To(ContainElement("gitea-minio"))
			Expect(obj.DeleteBucket("gitea-minio")).To(Succeed())
			Expect(obj.ListBuckets()).NotTo(ContainElement("gitea-minio"))
		})
	})

	Context("s3", Ordered, func() {
		const region = "eu-west-1"
		var obj hclient.ObjectClient

		BeforeAll(func() {
			// The AWS client loads the SDK's default config, so point it at
			// Moto the way a user would point it at another endpoint.
			GinkgoT().Setenv("AWS_ENDPOINT_URL", endpoint)
			GinkgoT().Setenv("AWS_ACCESS_KEY_ID", "test")
			GinkgoT().Setenv("AWS_SECRET_ACCESS_KEY", "test")
			GinkgoT().Setenv("AWS_CONFIG_FILE", "/dev/null")
			GinkgoT().Setenv("AWS_SHARED_CREDENTIALS_FILE", "/dev/null")

			var err error
			obj, err = hclient.NewObjectClient(context.Background(), &hclient.ObjectOpts{CloudProvider: "s3", Region: region})
			Expect(err).NotTo(HaveOccurred())
		})

		It("creates and lists a bucket", func() {
			Expect(obj.Provider()).To(Equal("aws"))
			Expect(obj.CreateBucket("gitea-it")).To(Succeed())
			Expect(obj.ListBuckets()).To(ContainElement("gitea-it"))
		})

		It("issues credentials for a bucket user, and reuses the user", func() {
			id, secret, err := obj.Credentials("gitea-it", "gitea-it")
			Expect(err).NotTo(HaveOccurred())
			Expect(id).NotTo(BeEmpty())
			Expect(secret).NotTo(BeEmpty())

			// A second call, as on a later reconcile, finds the user and
			// policy instead of failing to create them again.
			id2, _, err := obj.Credentials("gitea-it", "gitea-it")
			Expect(err).NotTo(HaveOccurred())
			Expect(id2).NotTo(BeEmpty())
		})

		It("deletes the user and the bucket", func() {
			Expect(obj.DeleteUser("gitea-it")).To(Succeed())
			// Deleting a user that is already gone is not an error.
			Expect(obj.DeleteUser("gitea-it")).To(Succeed())
			Expect(obj.DeleteBucket("gitea-it")).To(Succeed())
			Expect(obj.ListBuckets()).NotTo(ContainElement("gitea-it"))
		})
	})
})
