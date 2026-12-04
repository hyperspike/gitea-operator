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

	hclient "hyperspike.io/forge-operator/internal/client"
	"hyperspike.io/forge-operator/test/fakes"
)

// The s3 object client runs against fakes.AWS, which models S3 and IAM limits
// (paging, the access key quota, delete conflicts) and can inject errors.
var _ = Describe("Object storage clients", func() {
	Context("s3 (fake AWS)", Ordered, func() {
		const (
			bucket = "gitea-aws"
			user   = "gitea-aws"
		)
		var fake *fakes.AWS

		client := func(region string) hclient.ObjectClient {
			GinkgoHelper()
			obj, err := hclient.NewObjectClient(context.Background(), &hclient.ObjectOpts{CloudProvider: "s3", Region: region})
			Expect(err).NotTo(HaveOccurred())
			return obj
		}

		BeforeAll(func() {
			fake = fakes.NewAWS()
			DeferCleanup(fake.Close)
			fake.Use()
			// A shared account: the operator's user lands past the first page
			// of ListUsers.
			fake.AddUsers(150)
		})

		AfterAll(func() {
			Expect(fake.UnhandledRequests()).To(BeEmpty(), "requests the fake doesn't implement")
		})

		It("creates a bucket in us-east-1, the operator's default region", func() {
			obj := client("us-east-1")
			Expect(obj.Provider()).To(Equal("aws"))
			Expect(obj.CreateBucket(bucket)).To(Succeed())
			Expect(obj.ListBuckets()).To(ContainElement(bucket))
		})

		It("creates a bucket in another region", func() {
			Expect(client("eu-west-1").CreateBucket("gitea-aws-eu")).To(Succeed())
			Expect(fake.BucketNames()).To(ContainElement("gitea-aws-eu"))
		})

		It("creates a user with a bucket policy and an access key", func() {
			id, secret, err := client("us-east-1").Credentials(user, bucket)
			Expect(err).NotTo(HaveOccurred())
			Expect(id).NotTo(BeEmpty())
			Expect(secret).NotTo(BeEmpty())

			keys, attached, exists := fake.UserState(user)
			Expect(exists).To(BeTrue())
			Expect(keys).To(Equal(1))
			Expect(attached).To(Equal(1))
			Expect(fake.LocalPolicies()).To(ConsistOf(user))
		})

		It("creates a bucket in the region from AWS_REGION when none is given", func() {
			GinkgoT().Setenv("AWS_REGION", "eu-central-1")
			Expect(client("").CreateBucket("gitea-aws-env")).To(Succeed())
			Expect(fake.BucketNames()).To(ContainElement("gitea-aws-env"))
		})

		It("reuses the user and policy past the first page of results, replacing the old key", func() {
			// More calls than IAM's two keys a user: each replaces the last.
			for range 3 {
				_, _, err := client("us-east-1").Credentials(user, bucket)
				Expect(err).NotTo(HaveOccurred())
			}
			Expect(fake.LocalPolicies()).To(ConsistOf(user))
			keys, attached, _ := fake.UserState(user)
			Expect(keys).To(Equal(1))
			Expect(attached).To(Equal(1))
			_, versions := fake.PolicyDocument(user)
			Expect(versions).To(Equal(1), "an unchanged policy gets no new version")
		})

		It("updates the policy when the bucket changes, keeping its versions under IAM's limit", func() {
			for _, b := range []string{"gitea-aws-eu", "gitea-aws-env", "gitea-aws-eu", bucket} {
				_, _, err := client("us-east-1").Credentials(user, b)
				Expect(err).NotTo(HaveOccurred())
				doc, versions := fake.PolicyDocument(user)
				Expect(doc).To(ContainSubstring("arn:aws:s3:::" + b + "/*"))
				Expect(versions).To(BeNumerically("<=", 2))
			}
		})

		It("returns the error when an access key can't be created", func() {
			fake.FailNext("CreateAccessKey", http.StatusForbidden, "AccessDenied")
			_, _, err := client("us-east-1").Credentials(user, bucket)
			Expect(err).To(MatchError(ContainSubstring("AccessDenied")))
		})

		It("reattaches a policy that an interrupted DeleteUser left detached", func() {
			fake.FailNext("DeletePolicy", http.StatusForbidden, "AccessDenied")
			Expect(client("us-east-1").DeleteUser(user)).To(MatchError(ContainSubstring("AccessDenied")))
			_, attached, _ := fake.UserState(user)
			Expect(attached).To(Equal(0))
			Expect(fake.LocalPolicies()).To(ConsistOf(user))

			_, _, err := client("us-east-1").Credentials(user, bucket)
			Expect(err).NotTo(HaveOccurred())
			keys, attached, _ := fake.UserState(user)
			Expect(attached).To(Equal(1))
			Expect(keys).To(Equal(1))
		})

		It("returns errors other than a missing entity from DeleteUser", func() {
			fake.FailNext("DeleteUser", http.StatusForbidden, "AccessDenied")
			Expect(client("us-east-1").DeleteUser(user)).To(MatchError(ContainSubstring("AccessDenied")))
		})

		It("deletes the user's keys, policy and the user", func() {
			obj := client("us-east-1")
			Expect(obj.DeleteUser(user)).To(Succeed())
			_, _, exists := fake.UserState(user)
			Expect(exists).To(BeFalse())
			Expect(fake.LocalPolicies()).To(BeEmpty())
			_, _, others := fake.UserState("other-user-000")
			Expect(others).To(BeTrue(), "only the operator's user is deleted")
			// Deleting a user that is already gone is not an error.
			Expect(obj.DeleteUser(user)).To(Succeed())
		})

		It("empties a bucket with more objects than one listing returns, then deletes it", func() {
			fake.AddObjects(bucket, 2500)
			obj := client("us-east-1")
			Expect(obj.DeleteBucket(bucket)).To(Succeed())
			Expect(fake.BucketNames()).NotTo(ContainElement(bucket))
		})

		It("treats a bucket that is already gone as deleted", func() {
			Expect(client("us-east-1").DeleteBucket(bucket)).To(Succeed())
		})

		It("empties a versioned bucket of every version and delete marker", func() {
			const versioned = "gitea-aws-versioned"
			obj := client("us-east-1")
			Expect(obj.CreateBucket(versioned)).To(Succeed())
			fake.EnableVersioning(versioned)
			fake.AddObjects(versioned, 1500)
			fake.AddObjects(versioned, 1500)
			fake.DeleteObject(versioned, "obj/00042")
			Expect(fake.ObjectEntries(versioned)).To(Equal(3001))

			Expect(obj.DeleteBucket(versioned)).To(Succeed())
			Expect(fake.BucketNames()).NotTo(ContainElement(versioned))
		})

		It("returns the keys DeleteObjects couldn't delete, and keeps the bucket", func() {
			const stuck = "gitea-aws-stuck"
			obj := client("us-east-1")
			Expect(obj.CreateBucket(stuck)).To(Succeed())
			fake.AddObjects(stuck, 10)
			fake.FailDeleteKey(stuck, "obj/00003", true)

			Expect(obj.DeleteBucket(stuck)).To(MatchError(And(
				ContainSubstring("obj/00003"), ContainSubstring("AccessDenied"))))
			Expect(fake.BucketNames()).To(ContainElement(stuck))
			Expect(fake.ObjectEntries(stuck)).To(Equal(1))

			fake.FailDeleteKey(stuck, "obj/00003", false)
			Expect(obj.DeleteBucket(stuck)).To(Succeed())
		})
	})
})
