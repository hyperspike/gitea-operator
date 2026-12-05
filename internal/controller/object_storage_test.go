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
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	hyperspikeiov1 "hyperspike.io/forge-operator/api/v1"
	hclient "hyperspike.io/forge-operator/internal/client"
)

// mockObjectClient is an hclient.ObjectClient that keeps buckets in memory,
// records every call and the options each client was built with, and fails
// a method when errs names it.
type mockObjectClient struct {
	mu       sync.Mutex
	provider string
	buckets  []string
	calls    []string
	opts     []hclient.ObjectOpts
	errs     map[string]error
	buildErr error
}

func newMockObjectClient(provider string) *mockObjectClient {
	return &mockObjectClient{provider: provider, errs: map[string]error{}}
}

// factory is a GiteaReconciler.NewObjectClient that returns the mock.
func (m *mockObjectClient) factory(_ context.Context, opts *hclient.ObjectOpts) (hclient.ObjectClient, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.opts = append(m.opts, *opts)
	if m.buildErr != nil {
		return nil, m.buildErr
	}
	return m, nil
}

func (m *mockObjectClient) record(call string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, call)
	method, _, _ := strings.Cut(call, " ")
	return m.errs[method]
}

func (m *mockObjectClient) Auth(*hclient.ObjectOpts) error { return m.record("Auth") }
func (m *mockObjectClient) Provider() string               { return m.provider }

func (m *mockObjectClient) ListBuckets() ([]string, error) {
	if err := m.record("ListBuckets"); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.buckets), nil
}

func (m *mockObjectClient) CreateBucket(name string) error {
	if err := m.record("CreateBucket " + name); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.buckets = append(m.buckets, name)
	return nil
}

func (m *mockObjectClient) DeleteBucket(name string) error {
	if err := m.record("DeleteBucket " + name); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.buckets = slices.DeleteFunc(m.buckets, func(b string) bool { return b == name })
	return nil
}

func (m *mockObjectClient) Credentials(user, bucket string) (string, string, error) {
	if err := m.record("Credentials " + user + " " + bucket); err != nil {
		return "", "", err
	}
	return "AKIA-" + user, "secret-" + user, nil
}

func (m *mockObjectClient) DeleteUser(user string) error { return m.record("DeleteUser " + user) }

func (m *mockObjectClient) NewKey(user, _ string) (string, string, error) {
	if err := m.record("NewKey " + user); err != nil {
		return "", "", err
	}
	return "AKIA2-" + user, "secret2-" + user, nil
}

func (m *mockObjectClient) DeleteKey(user, access string) error {
	return m.record("DeleteKey " + user + " " + access)
}

// upsertKeys runs upsertObject and returns the access key it gave Gitea.
func upsertKeys(ctx context.Context, r *ForgeReconciler, g *hyperspikeiov1.Forge) (string, string, error) {
	access, err := r.upsertObject(ctx, g)
	return access.access, access.secret, err
}

func (m *mockObjectClient) recorded() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.calls)
}

func (m *mockObjectClient) builtWith() []hclient.ObjectOpts {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.opts)
}

// objectGiteaSeq names each spec's Gitea uniquely.
var objectGiteaSeq atomic.Int32

var _ = Describe("Gitea object storage", func() {
	ctx := context.Background()
	const host = "git.example.com"

	var (
		name   string
		mock   *mockObjectClient
		r      *ForgeReconciler
		bucket string
		user   string
	)

	newObjectGitea := func(spec hyperspikeiov1.ObjectSpec) *hyperspikeiov1.Forge {
		GinkgoHelper()
		g := &hyperspikeiov1.Forge{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: DEFAULT},
			Spec: hyperspikeiov1.ForgeSpec{
				Ingress:       hyperspikeiov1.IngressSpec{Host: host},
				ObjectStorage: &spec,
			},
		}
		Expect(k8sClient.Create(ctx, g)).To(Succeed())
		DeferCleanup(func() {
			fetched := &hyperspikeiov1.Forge{}
			if k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: DEFAULT}, fetched) == nil {
				controllerutil.RemoveFinalizer(fetched, objectFinalizer)
				_ = k8sClient.Update(ctx, fetched)
				_ = k8sClient.Delete(ctx, fetched)
			}
			_ = k8sClient.Delete(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name + "-object", Namespace: DEFAULT}})
		})
		return g
	}

	objectSecret := func() (*corev1.Secret, error) {
		s := &corev1.Secret{}
		err := k8sClient.Get(ctx, types.NamespacedName{Name: name + "-object", Namespace: DEFAULT}, s)
		return s, err
	}

	BeforeEach(func() {
		name = fmt.Sprintf("objstore-%d", objectGiteaSeq.Add(1))
		bucket = "forge-operator-" + name + "-" + DEFAULT + "-" + host
		user = "forge-operator-" + name + "-" + DEFAULT
		mock = newMockObjectClient("aws")
		r = &ForgeReconciler{
			Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: events.NewFakeRecorder(20),
			NewObjectClient: mock.factory,
		}
		unsetEnv("AWS_REGION")
	})

	Describe("name prefix", func() {
		stored := func() *hyperspikeiov1.Forge {
			GinkgoHelper()
			fetched := &hyperspikeiov1.Forge{}
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: DEFAULT}, fetched)).To(Succeed())
			return fetched
		}

		It("names a new Gitea's storage forge-operator-* and records the prefix", func() {
			g := newObjectGitea(hyperspikeiov1.ObjectSpec{Type: S3})

			_, _, err := upsertKeys(ctx, r, g)
			Expect(err).NotTo(HaveOccurred())
			Expect(mock.recorded()).To(ContainElement("CreateBucket " + bucket))
			Expect(stored().Annotations).To(HaveKeyWithValue(objectPrefixAnnotation, hclient.NamePrefix))
		})

		It("keeps the gitea-operator-* names of a Gitea provisioned before the rename", func() {
			g := newObjectGitea(hyperspikeiov1.ObjectSpec{Type: S3})
			controllerutil.AddFinalizer(g, objectFinalizer)
			Expect(k8sClient.Update(ctx, g)).To(Succeed())
			legacyBucket := "gitea-operator-" + name + "-" + DEFAULT + "-" + host
			mock.buckets = []string{legacyBucket}

			_, _, err := upsertKeys(ctx, r, g)
			Expect(err).NotTo(HaveOccurred())
			Expect(mock.recorded()).To(Equal([]string{
				"ListBuckets",
				"Credentials gitea-operator-" + name + "-" + DEFAULT + " " + legacyBucket,
			}))
			Expect(mock.builtWith()).To(ConsistOf(HaveField("NamePrefix", hclient.LegacyNamePrefix)))
			Expect(stored().Annotations).To(HaveKeyWithValue(objectPrefixAnnotation, hclient.LegacyNamePrefix))
		})

		It("finds a gitea-operator-* bucket created before the finalizer was added", func() {
			g := newObjectGitea(hyperspikeiov1.ObjectSpec{Type: S3})
			legacyBucket := "gitea-operator-" + name + "-" + DEFAULT + "-" + host
			mock.buckets = []string{legacyBucket}

			_, _, err := upsertKeys(ctx, r, g)
			Expect(err).NotTo(HaveOccurred())
			Expect(mock.recorded()).NotTo(ContainElement(HavePrefix("CreateBucket")))
			Expect(mock.builtWith()).To(HaveExactElements(
				HaveField("NamePrefix", hclient.NamePrefix),
				HaveField("NamePrefix", hclient.LegacyNamePrefix),
			), "the client is rebuilt for the legacy prefix")
			Expect(stored().Annotations).To(HaveKeyWithValue(objectPrefixAnnotation, hclient.LegacyNamePrefix))
			Expect(objectBucketName(g)).To(Equal(legacyBucket))
			Expect(backupBucketName(g)).To(HavePrefix("gitea-operator-backup-"))
		})

		It("stores the finalizer and prefix without the image an upgrade is held on", func() {
			g := newObjectGitea(hyperspikeiov1.ObjectSpec{Type: S3})
			want := g.Spec.Image
			g.Spec.Image = "gitea/gitea:1.20.0" // guardImage's hold, in memory
			g.Status.Image = "gitea/gitea:1.20.0"

			_, _, err := upsertKeys(ctx, r, g)
			Expect(err).NotTo(HaveOccurred())
			Expect(stored().Spec.Image).To(Equal(want))
			Expect(stored().Finalizers).To(ContainElement(objectFinalizer))
			Expect(stored().Annotations).To(HaveKeyWithValue(objectPrefixAnnotation, hclient.NamePrefix))
			Expect(g.Spec.Image).To(Equal("gitea/gitea:1.20.0"), "the hold lasts the reconcile")
			Expect(g.Status.Image).To(Equal("gitea/gitea:1.20.0"))
		})

		It("keeps a recorded prefix over the finalizer", func() {
			g := newObjectGitea(hyperspikeiov1.ObjectSpec{Type: S3})
			controllerutil.AddFinalizer(g, objectFinalizer)
			setObjectPrefix(g, hclient.NamePrefix)
			Expect(objectPrefix(g)).To(Equal(hclient.NamePrefix))
			Expect(objectBucketName(g)).To(Equal(bucket))
			Expect(objectUserName(g)).To(Equal(user))
		})
	})

	It("creates the bucket, issues credentials and stores them in <name>-object", func() {
		g := newObjectGitea(hyperspikeiov1.ObjectSpec{Type: S3})

		access, secret, err := upsertKeys(ctx, r, g)
		Expect(err).NotTo(HaveOccurred())
		Expect(access).To(Equal("AKIA-" + user))
		Expect(secret).To(Equal("secret-" + user))

		Expect(mock.recorded()).To(Equal([]string{
			"ListBuckets",
			"CreateBucket " + bucket,
			"Credentials " + user + " " + bucket,
		}))
		s, err := objectSecret()
		Expect(err).NotTo(HaveOccurred())
		Expect(s.Data).To(HaveKeyWithValue("access", []byte(access)))
		Expect(s.Data).To(HaveKeyWithValue("secret", []byte(secret)))
		Expect(g.Finalizers).To(ContainElement(objectFinalizer))
	})

	It("leaves an existing bucket and stored credentials alone", func() {
		mock.buckets = []string{bucket}
		g := newObjectGitea(hyperspikeiov1.ObjectSpec{Type: S3})
		Expect(k8sClient.Create(ctx, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: name + "-object", Namespace: DEFAULT},
			Data:       map[string][]byte{"access": []byte("stored"), "secret": []byte("stored-secret")},
		})).To(Succeed())

		access, secret, err := upsertKeys(ctx, r, g)
		Expect(err).NotTo(HaveOccurred())
		Expect(access).To(Equal("stored"))
		Expect(secret).To(Equal("stored-secret"))
		Expect(mock.recorded()).To(Equal([]string{"ListBuckets"}))
	})

	It("stores nothing when the bucket can't be created", func() {
		mock.errs["CreateBucket"] = errors.New("access denied")
		g := newObjectGitea(hyperspikeiov1.ObjectSpec{Type: S3})

		_, _, err := upsertKeys(ctx, r, g)
		Expect(err).To(MatchError("access denied"))
		Expect(mock.recorded()).NotTo(ContainElement(HavePrefix("Credentials")))
		_, err = objectSecret()
		Expect(err).To(HaveOccurred())
		Expect(g.Finalizers).NotTo(ContainElement(objectFinalizer))
	})

	It("stores nothing when credentials can't be issued", func() {
		mock.errs["Credentials"] = errors.New("quota exceeded")
		g := newObjectGitea(hyperspikeiov1.ObjectSpec{Type: S3})

		_, _, err := upsertKeys(ctx, r, g)
		Expect(err).To(MatchError("quota exceeded"))
		_, err = objectSecret()
		Expect(err).To(HaveOccurred())
	})

	It("returns the error when the client can't be built", func() {
		mock.buildErr = errors.New("no credentials")
		g := newObjectGitea(hyperspikeiov1.ObjectSpec{Type: S3})

		_, _, err := upsertKeys(ctx, r, g)
		Expect(err).To(MatchError("no credentials"))
		Expect(r.deleteObject(ctx, g)).To(MatchError("no credentials"))
	})

	DescribeTable("builds the client with the provider's default region and endpoint",
		func(spec hyperspikeiov1.ObjectSpec, awsRegion string, want hclient.ObjectOpts) {
			if awsRegion != "" {
				GinkgoT().Setenv("AWS_REGION", awsRegion)
			}
			g := newObjectGitea(spec)
			_, _, err := upsertKeys(ctx, r, g)
			Expect(err).NotTo(HaveOccurred())
			want.Bucket = objectBucketName(g)
			want.NamePrefix = hclient.NamePrefix
			Expect(mock.builtWith()).To(Equal([]hclient.ObjectOpts{want}))
		},
		Entry("s3 defaults to us-east-1", hyperspikeiov1.ObjectSpec{Type: S3}, "",
			hclient.ObjectOpts{CloudProvider: S3, Region: "us-east-1"}),
		Entry("s3 uses AWS_REGION", hyperspikeiov1.ObjectSpec{Type: S3}, "eu-west-1",
			hclient.ObjectOpts{CloudProvider: S3, Region: "eu-west-1"}),
		Entry("s3 uses the spec's region over AWS_REGION", hyperspikeiov1.ObjectSpec{Type: S3, Region: "ap-south-1"}, "eu-west-1",
			hclient.ObjectOpts{CloudProvider: S3, Region: "ap-south-1"}),
		Entry("gcs defaults to auto at storage.googleapis.com", hyperspikeiov1.ObjectSpec{Type: GCS}, "",
			hclient.ObjectOpts{CloudProvider: GCS, Region: "auto", Endpoint: "storage.googleapis.com"}),
		Entry("minio passes the endpoint through", hyperspikeiov1.ObjectSpec{Type: "minio", Endpoint: "minio.example.com:9000"}, "",
			hclient.ObjectOpts{CloudProvider: "minio", Endpoint: "minio.example.com:9000"}),
	)

	It("deletes the user and bucket with the same settings it provisioned them with", func() {
		g := newObjectGitea(hyperspikeiov1.ObjectSpec{Type: S3})
		_, _, err := upsertKeys(ctx, r, g)
		Expect(err).NotTo(HaveOccurred())

		Expect(r.deleteObject(ctx, g)).To(Succeed())
		Expect(mock.recorded()).To(HaveExactElements(
			"ListBuckets", "CreateBucket "+bucket, "Credentials "+user+" "+bucket,
			"DeleteUser "+user, "DeleteBucket "+bucket,
		))
		built := mock.builtWith()
		Expect(built).To(HaveLen(2))
		Expect(built[1]).To(Equal(built[0]), "deleteObject should reach the same region and endpoint as upsertObject")
	})

	It("keeps the bucket when its user can't be deleted", func() {
		mock.errs["DeleteUser"] = errors.New("access denied")
		g := newObjectGitea(hyperspikeiov1.ObjectSpec{Type: S3})

		Expect(r.deleteObject(ctx, g)).To(MatchError("access denied"))
		Expect(mock.recorded()).NotTo(ContainElement(HavePrefix("DeleteBucket")))
	})
})

func (m *mockObjectClient) GrantBackup(who hclient.Principal, bucket string) error {
	return m.record("GrantBackup " + who.User + who.Role + " " + bucket)
}

func (m *mockObjectClient) RevokeBackup(who hclient.Principal, bucket string) error {
	return m.record("RevokeBackup " + who.User + who.Role + " " + bucket)
}

func (m *mockObjectClient) DeletePrefix(bucket, prefix string) error {
	return m.record("DeletePrefix " + bucket + " " + prefix)
}

func (m *mockObjectClient) GrantRestore(who hclient.Principal, bucket string) error {
	return m.record("GrantRestore " + who.User + who.Role + " " + bucket)
}

func (m *mockObjectClient) RevokeRestore(who hclient.Principal, bucket string) error {
	return m.record("RevokeRestore " + who.User + who.Role + " " + bucket)
}
