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
	"net/http"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	hclient "hyperspike.io/gitea-operator/internal/client"
)

// The s3 object client runs against fakeAWS, which models S3 and IAM limits
// (paging, the access key quota, delete conflicts) and can inject errors.
var _ = Describe("Object storage clients", func() {
	Context("s3 (fake AWS)", Ordered, func() {
		const (
			bucket = "gitea-aws"
			user   = "gitea-aws"
		)
		var fake *fakeAWS

		client := func(region string) hclient.ObjectClient {
			GinkgoHelper()
			obj, err := hclient.NewObjectClient(context.Background(), &hclient.ObjectOpts{CloudProvider: "s3", Region: region})
			Expect(err).NotTo(HaveOccurred())
			return obj
		}

		BeforeAll(func() {
			fake = newFakeAWS()
			DeferCleanup(fake.Close)
			setAWSEnv(fake.URL)
			// A shared account: the operator's user lands past the first page
			// of ListUsers.
			fake.addUsers(150)
		})

		AfterAll(func() {
			Expect(fake.unhandledRequests()).To(BeEmpty(), "requests the fake doesn't implement")
		})

		It("creates a bucket in us-east-1, the operator's default region", func() {
			obj := client("us-east-1")
			Expect(obj.Provider()).To(Equal("aws"))
			Expect(obj.CreateBucket(bucket)).To(Succeed())
			Expect(obj.ListBuckets()).To(ContainElement(bucket))
		})

		It("creates a bucket in another region", func() {
			Expect(client("eu-west-1").CreateBucket("gitea-aws-eu")).To(Succeed())
			Expect(fake.bucketNames()).To(ContainElement("gitea-aws-eu"))
		})

		It("creates a user with a bucket policy and an access key", func() {
			id, secret, err := client("us-east-1").Credentials(user, bucket)
			Expect(err).NotTo(HaveOccurred())
			Expect(id).NotTo(BeEmpty())
			Expect(secret).NotTo(BeEmpty())

			keys, attached, exists := fake.userState(user)
			Expect(exists).To(BeTrue())
			Expect(keys).To(Equal(1))
			Expect(attached).To(Equal(1))
			Expect(fake.localPolicies()).To(ConsistOf(user))
		})

		It("reuses the user and policy when they are past the first page of results", func() {
			_, _, err := client("us-east-1").Credentials(user, bucket)
			Expect(err).NotTo(HaveOccurred())
			Expect(fake.localPolicies()).To(ConsistOf(user))
			keys, attached, _ := fake.userState(user)
			Expect(keys).To(Equal(2))
			Expect(attached).To(Equal(1))
		})

		It("returns the error when an access key can't be created", func() {
			fake.failNext("CreateAccessKey", http.StatusForbidden, "AccessDenied")
			_, _, err := client("us-east-1").Credentials(user, bucket)
			Expect(err).To(MatchError(ContainSubstring("AccessDenied")))
		})

		It("returns errors other than a missing entity from DeleteUser", func() {
			fake.failNext("DeleteUser", http.StatusForbidden, "AccessDenied")
			Expect(client("us-east-1").DeleteUser(user)).To(MatchError(ContainSubstring("AccessDenied")))
		})

		It("deletes the user's keys, policy and the user", func() {
			obj := client("us-east-1")
			Expect(obj.DeleteUser(user)).To(Succeed())
			_, _, exists := fake.userState(user)
			Expect(exists).To(BeFalse())
			Expect(fake.localPolicies()).To(BeEmpty())
			// Deleting a user that is already gone is not an error.
			Expect(obj.DeleteUser(user)).To(Succeed())
		})

		It("empties a bucket with more objects than one listing returns, then deletes it", func() {
			fake.addObjects(bucket, 2500)
			obj := client("us-east-1")
			Expect(obj.DeleteBucket(bucket)).To(Succeed())
			Expect(fake.bucketNames()).NotTo(ContainElement(bucket))
		})

		It("treats a bucket that is already gone as deleted", func() {
			Expect(client("us-east-1").DeleteBucket(bucket)).To(Succeed())
		})
	})
})
