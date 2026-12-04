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

	hclient "hyperspike.io/forge-operator/internal/client"
	"hyperspike.io/forge-operator/test/fakes"
)

// The object storage clients provision the bucket and credentials Gitea's
// objectStorage uses. A Moto server stands in for the S3-compatible store the
// minio provider talks to (MinIO no longer publishes container images, and
// that provider only uses the S3 bucket API), and checks the s3 provider
// end to end. The s3 and gcs providers are tested in detail against
// in-process fakes; see aws_test.go and gcs_test.go.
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

	// The detailed S3 and IAM specs run against fakes.AWS (aws_test.go). This
	// one runs the client's whole lifecycle against Moto, in the operator's
	// default region, to check the fake's model against an emulator.
	Context("s3", func() {
		It("provisions and removes a bucket and its user in us-east-1", func() {
			fakes.SetAWSEnv(endpoint)
			obj, err := hclient.NewObjectClient(context.Background(),
				&hclient.ObjectOpts{CloudProvider: "s3", Region: "us-east-1"})
			Expect(err).NotTo(HaveOccurred())

			Expect(obj.CreateBucket("gitea-moto")).To(Succeed())
			Expect(obj.ListBuckets()).To(ContainElement("gitea-moto"))
			id, secret, err := obj.Credentials("gitea-moto", "gitea-moto")
			Expect(err).NotTo(HaveOccurred())
			Expect(id).NotTo(BeEmpty())
			Expect(secret).NotTo(BeEmpty())
			_, _, err = obj.Credentials("gitea-moto", "gitea-moto")
			Expect(err).NotTo(HaveOccurred())
			Expect(obj.DeleteUser("gitea-moto")).To(Succeed())
			Expect(obj.DeleteBucket("gitea-moto")).To(Succeed())
			Expect(obj.ListBuckets()).NotTo(ContainElement("gitea-moto"))
		})
	})
})
