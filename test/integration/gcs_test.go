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

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"google.golang.org/api/option"

	hclient "hyperspike.io/gitea-operator/internal/client"
)

// The gcs object client runs against fakeGCP. Cloud Storage and the metadata
// server are redirected with the same variables a user of an emulator would
// set; IAM, which has none, through hclient.GCPIAMOptions.
var _ = Describe("Object storage clients", func() {
	Context("gcs", Ordered, func() {
		const (
			projectID  = "gitea-it"
			projectNum = "123456789012"
			bucket     = "gitea-gcs"
			user       = "gitea-gcs"
			saEmail    = user + "@" + projectID + ".iam.gserviceaccount.com"
			objAdmin   = "roles/storage.objectAdmin"
		)
		var (
			fake *fakeGCP
			obj  hclient.ObjectClient
		)
		// A shared project: the operator's service account lands past the
		// first page of ServiceAccounts.List.
		const otherAccounts = 30

		BeforeAll(func() {
			fake = newFakeGCP(projectID, projectNum)
			DeferCleanup(fake.Close)
			fake.addServiceAccounts(otherAccounts)

			GinkgoT().Setenv("GCE_METADATA_HOST", fake.metadataHost())
			GinkgoT().Setenv("STORAGE_EMULATOR_HOST", fake.URL)
			original := hclient.GCPIAMOptions
			hclient.GCPIAMOptions = []option.ClientOption{
				option.WithEndpoint(fake.URL + "/"),
				option.WithoutAuthentication(),
			}
			DeferCleanup(func() { hclient.GCPIAMOptions = original })

			var err error
			obj, err = hclient.NewObjectClient(context.Background(), &hclient.ObjectOpts{CloudProvider: "gcs"})
			Expect(err).NotTo(HaveOccurred())
		})

		AfterAll(func() {
			Expect(fake.unhandledRequests()).To(BeEmpty(), "requests the fake doesn't implement")
		})

		It("creates and lists a bucket", func() {
			Expect(obj.Provider()).To(Equal("gcp"))
			Expect(obj.CreateBucket(bucket)).To(Succeed())
			Expect(obj.ListBuckets()).To(ContainElement(bucket))
		})

		It("creates a service account with object admin on the bucket, and an HMAC key for it", func() {
			id, secret, err := obj.Credentials(user, bucket)
			Expect(err).NotTo(HaveOccurred())
			Expect(id).NotTo(BeEmpty())
			Expect(secret).NotTo(BeEmpty())

			Expect(fake.serviceAccountEmails()).To(ContainElement(saEmail))
			Expect(fake.serviceAccountEmails()).To(HaveLen(otherAccounts + 1))
			Expect(fake.hmacKeyCount(saEmail)).To(Equal(1))
			Expect(fake.members(bucket, objAdmin)).To(ConsistOf("serviceAccount:" + saEmail))
		})

		It("reuses the service account on a later call, past the first page of results", func() {
			id, _, err := obj.Credentials(user, bucket)
			Expect(err).NotTo(HaveOccurred())
			Expect(id).NotTo(BeEmpty())
			Expect(fake.hmacKeyCount(saEmail)).To(Equal(1), "the old key is replaced")
			Expect(fake.serviceAccountEmails()).To(HaveLen(otherAccounts + 1))
			Expect(fake.members(bucket, objAdmin)).To(ConsistOf("serviceAccount:" + saEmail))
		})

		It("replaces the HMAC key on every call rather than exceeding the limit of ten", func() {
			for range 12 {
				_, _, err := obj.Credentials(user, bucket)
				Expect(err).NotTo(HaveOccurred())
			}
			Expect(fake.hmacKeyCount(saEmail)).To(Equal(1))
		})

		It("deletes the service account and its HMAC keys", func() {
			Expect(obj.DeleteUser(user)).To(Succeed())
			Expect(fake.serviceAccountEmails()).NotTo(ContainElement(saEmail))
			Expect(fake.serviceAccountEmails()).To(HaveLen(otherAccounts))
			Expect(fake.hmacKeyCount("")).To(Equal(0), "no HMAC key is left in the project")
			// Deleting a user that is already gone is not an error.
			Expect(obj.DeleteUser(user)).To(Succeed())
		})

		It("deletes a bucket holding more objects than one listing returns, with noncurrent generations", func() {
			fake.addObjects(bucket, 1200)
			fake.addObjects(bucket, 1200)
			Expect(obj.DeleteBucket(bucket)).To(Succeed())
			Expect(obj.ListBuckets()).NotTo(ContainElement(bucket))
		})

		It("treats a bucket that is already gone as deleted", func() {
			Expect(obj.DeleteBucket(bucket)).To(Succeed())
		})
	})
})
