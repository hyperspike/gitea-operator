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
	"context"
	"fmt"
	"os"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	hyperspikeiov1 "hyperspike.io/gitea-operator/api/v1"
	"hyperspike.io/gitea-operator/test/fakes"
)

// unsetEnv unsets key for the current spec, as in a pod without it, and
// restores it afterwards.
func unsetEnv(key string) {
	GinkgoHelper()
	if value, ok := os.LookupEnv(key); ok {
		DeferCleanup(os.Setenv, key, value)
	}
	Expect(os.Unsetenv(key)).To(Succeed())
}

// fakeCloud is what the lifecycle specs need from a fake provider.
type fakeCloud struct {
	buckets   func() []string
	userKeys  func(user string) (keys int, exists bool)
	addObjs   func(bucket string, n int)
	unhandled func() []string
}

func startFakeAWS() fakeCloud {
	fake := fakes.NewAWS()
	DeferCleanup(fake.Close)
	fake.Use()
	return fakeCloud{
		buckets: fake.BucketNames,
		userKeys: func(user string) (int, bool) {
			keys, _, exists := fake.UserState(user)
			return keys, exists
		},
		addObjs:   fake.AddObjects,
		unhandled: fake.UnhandledRequests,
	}
}

func startFakeGCP() fakeCloud {
	const project = "gitea-ut"
	fake := fakes.NewGCP(project, "123456789012")
	DeferCleanup(fake.Close)
	fake.Use()
	email := func(user string) string { return user + "@" + project + ".iam.gserviceaccount.com" }
	return fakeCloud{
		buckets: fake.BucketNames,
		userKeys: func(user string) (int, bool) {
			for _, e := range fake.ServiceAccountEmails() {
				if e == email(user) {
					return fake.HmacKeyCount(e), true
				}
			}
			return 0, false
		},
		addObjs:   fake.AddObjects,
		unhandled: fake.UnhandledRequests,
	}
}

// The Gitea reconciler's object storage, with the real s3 and gcs clients
// against the in-memory fakes in test/fakes.
var _ = Describe("Gitea object storage against fake clouds", func() {
	ctx := context.Background()
	var r *GiteaReconciler

	BeforeEach(func() {
		r = &GiteaReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: events.NewFakeRecorder(20)}
		unsetEnv("AWS_REGION")
	})

	newGitea := func(name, host string, spec hyperspikeiov1.ObjectSpec) *hyperspikeiov1.Gitea {
		GinkgoHelper()
		g := &hyperspikeiov1.Gitea{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: DEFAULT},
			Spec: hyperspikeiov1.GiteaSpec{
				Ingress:       hyperspikeiov1.IngressSpec{Host: host},
				ObjectStorage: &spec,
			},
		}
		Expect(k8sClient.Create(ctx, g)).To(Succeed())
		DeferCleanup(func() {
			fetched := &hyperspikeiov1.Gitea{}
			if k8sClient.Get(ctx, client.ObjectKeyFromObject(g), fetched) == nil {
				controllerutil.RemoveFinalizer(fetched, objectFinalizer)
				_ = k8sClient.Update(ctx, fetched)
				_ = k8sClient.Delete(ctx, fetched)
			}
			_ = k8sClient.Delete(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name + "-object", Namespace: DEFAULT}})
		})
		return g
	}

	stored := func(g *hyperspikeiov1.Gitea) string {
		GinkgoHelper()
		s := &corev1.Secret{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: g.Name + "-object", Namespace: g.Namespace}, s)).To(Succeed())
		return string(s.Data["access"])
	}

	DescribeTable("provisions, reuses, replaces and removes a Gitea's bucket and credentials",
		func(start func() fakeCloud, storageType, name string) {
			cloud := start()
			g := newGitea(name, "git.example.com", hyperspikeiov1.ObjectSpec{Type: storageType})
			bucket, user := objectBucketName(g), objectUserName(g)

			access, secret, err := r.upsertObject(ctx, g)
			Expect(err).NotTo(HaveOccurred())
			Expect(access).NotTo(BeEmpty())
			Expect(secret).NotTo(BeEmpty())
			Expect(cloud.buckets()).To(ContainElement(bucket))
			keys, exists := cloud.userKeys(user)
			Expect(exists).To(BeTrue())
			Expect(keys).To(Equal(1))
			Expect(stored(g)).To(Equal(access))
			Expect(controllerutil.ContainsFinalizer(g, objectFinalizer)).To(BeTrue())

			By("reusing the stored credentials on a later reconcile")
			again, _, err := r.upsertObject(ctx, g)
			Expect(err).NotTo(HaveOccurred())
			Expect(again).To(Equal(access))
			keys, _ = cloud.userKeys(user)
			Expect(keys).To(Equal(1))

			By("replacing the key when the stored credentials are lost")
			Expect(k8sClient.Delete(ctx, &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Name: g.Name + "-object", Namespace: g.Namespace},
			})).To(Succeed())
			replaced, _, err := r.upsertObject(ctx, g)
			Expect(err).NotTo(HaveOccurred())
			Expect(replaced).NotTo(Equal(access))
			Expect(stored(g)).To(Equal(replaced))
			keys, _ = cloud.userKeys(user)
			Expect(keys).To(Equal(1), "the old key is deleted, not left to pile up")

			By("deleting the user and the bucket with what Gitea stored in it")
			cloud.addObjs(bucket, 1500)
			Expect(r.deleteObject(ctx, g)).To(Succeed())
			Expect(cloud.buckets()).NotTo(ContainElement(bucket))
			_, exists = cloud.userKeys(user)
			Expect(exists).To(BeFalse())
			Expect(r.deleteObject(ctx, g)).To(Succeed(), "a second delete finds nothing left to do")

			Expect(cloud.unhandled()).To(BeEmpty())
		},
		Entry("s3", startFakeAWS, S3, "objcloud-s3"),
		// git.example.com puts dots in the bucket name, which GCS refuses
		// without domain verification, and the long name takes the service
		// account ID past GCP's 30 characters.
		Entry("gcs, with names GCP would refuse as they were", startFakeGCP, GCS, "objcloud-gcs-with-a-long-name"),
		Entry("s3, with names too long for S3 and IAM as they were", startFakeAWS, S3,
			"objcloud-s3-"+strings.Repeat("x", 50)),
	)

	It("creates an S3 bucket in the spec's region", func() {
		cloud := startFakeAWS()
		g := newGitea("objcloud-region", "git.example.com", hyperspikeiov1.ObjectSpec{Type: S3, Region: "eu-west-1"})
		_, _, err := r.upsertObject(ctx, g)
		Expect(err).NotTo(HaveOccurred())
		Expect(cloud.buckets()).To(ContainElement(objectBucketName(g)))
	})

	It("renders the bucket it provisioned into Gitea's storage config", func() {
		startFakeGCP()
		g := newGitea("objcloud-config", "git.example.com", hyperspikeiov1.ObjectSpec{Type: GCS})
		access, secret, err := r.upsertObject(ctx, g)
		Expect(err).NotTo(HaveOccurred())
		Expect(strings.Split(storageSvc(g, access, secret), "\n")).To(ContainElement("MINIO_BUCKET=" + objectBucketName(g)))
	})

	It("fails, and stores nothing, when the bucket can't be created", func() {
		fake := fakes.NewAWS()
		DeferCleanup(fake.Close)
		fake.Use()
		fake.FailNext("CreateBucket", 403, "AccessDenied")
		g := newGitea("objcloud-denied", "git.example.com", hyperspikeiov1.ObjectSpec{Type: S3})
		_, _, err := r.upsertObject(ctx, g)
		Expect(err).To(MatchError(ContainSubstring("AccessDenied")))
		err = k8sClient.Get(ctx, types.NamespacedName{Name: g.Name + "-object", Namespace: DEFAULT}, &corev1.Secret{})
		Expect(apierrors.IsNotFound(err)).To(BeTrue(), fmt.Sprint(err))
	})
})
