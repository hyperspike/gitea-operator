/*
Copyright 2024.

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
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	hyperspikeiov1 "hyperspike.io/forge-operator/api/v1"

	certv1 "github.com/cert-manager/cert-manager/pkg/apis/certmanager/v1"
	cnpgv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	monitoringv1 "github.com/prometheus-operator/prometheus-operator/pkg/apis/monitoring/v1"
	zalandov1 "github.com/zalando/postgres-operator/pkg/apis/acid.zalan.do/v1"
	valkeyv1 "hyperspike.io/valkey-operator/api/v1"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"
	gwv1a2 "sigs.k8s.io/gateway-api/apis/v1alpha2"
	gwv1b1 "sigs.k8s.io/gateway-api/apis/v1beta1"
	// +kubebuilder:scaffold:imports
)

// These tests use Ginkgo (BDD-style Go testing framework). Refer to
// http://onsi.github.io/ginkgo/ to learn more about Ginkgo.

var cfg *rest.Config
var k8sClient client.Client
var testEnv *envtest.Environment

func TestControllers(t *testing.T) {
	RegisterFailHandler(Fail)

	RunSpecs(t, "Controller Suite")
}

var _ = BeforeSuite(func() {
	logf.SetLogger(zap.New(zap.WriteTo(GinkgoWriter), zap.UseDevMode(true)))

	By("bootstrapping test environment")
	testEnv = &envtest.Environment{
		CRDDirectoryPaths: []string{
			filepath.Join("..", "..", "config", "crd", "bases"),
			// The Gitea controller provisions a zalando Postgresql by default.
			filepath.Join(moduleDir("github.com/zalando/postgres-operator"), "manifests", "postgresql.crd.yaml"),
			// Routes, BackendTLSPolicy and ReferenceGrant for spec.gateway.
			filepath.Join(moduleDir("sigs.k8s.io/gateway-api"), "config", "crd", "standard"),
			// Certificates for spec.tls and spec.gateway.certificate.
			filepath.Join(moduleDir("github.com/cert-manager/cert-manager"), "deploy", "crds", "cert-manager.io_certificates.yaml"),
			// The databases and roles a Woodpecker keeps on a Gitea's cluster.
			filepath.Join(moduleDir("github.com/cloudnative-pg/cloudnative-pg"), "config", "crd", "bases", "postgresql.cnpg.io_databases.yaml"),
			filepath.Join(moduleDir("github.com/cloudnative-pg/cloudnative-pg"), "config", "crd", "bases", "postgresql.cnpg.io_databaseroles.yaml"),
		},
		ErrorIfCRDPathMissing: true,
	}
	// KUBEBUILDER_ASSETS (set by `make test`) takes precedence; this fallback
	// lets the suite run directly, e.g. from an IDE, once `make envtest` has
	// downloaded binaries into bin/k8s.
	if dir := latestEnvTestBinaryDir(); dir != "" {
		testEnv.BinaryAssetsDirectory = dir
	}

	var err error
	// cfg is defined in this file globally.
	cfg, err = testEnv.Start()
	Expect(err).NotTo(HaveOccurred())
	Expect(cfg).NotTo(BeNil())

	err = hyperspikeiov1.AddToScheme(scheme.Scheme)
	Expect(err).NotTo(HaveOccurred())

	err = zalandov1.AddToScheme(scheme.Scheme)
	Expect(err).NotTo(HaveOccurred())

	err = cnpgv1.AddToScheme(scheme.Scheme)
	Expect(err).NotTo(HaveOccurred())

	err = certv1.AddToScheme(scheme.Scheme)
	Expect(err).NotTo(HaveOccurred())

	err = monitoringv1.AddToScheme(scheme.Scheme)
	Expect(err).NotTo(HaveOccurred())

	err = valkeyv1.AddToScheme(scheme.Scheme)
	Expect(err).NotTo(HaveOccurred())

	Expect(gwv1.Install(scheme.Scheme)).To(Succeed())
	Expect(gwv1a2.Install(scheme.Scheme)).To(Succeed())
	Expect(gwv1b1.Install(scheme.Scheme)).To(Succeed())

	// +kubebuilder:scaffold:scheme

	k8sClient, err = client.New(cfg, client.Options{Scheme: scheme.Scheme})
	Expect(err).NotTo(HaveOccurred())
	Expect(k8sClient).NotTo(BeNil())

})

var _ = AfterSuite(func() {
	By("tearing down the test environment")
	err := testEnv.Stop()
	Expect(err).NotTo(HaveOccurred())
})

// moduleDir returns the on-disk location of a dependency in the module cache.
func moduleDir(module string) string {
	out, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", module).Output()
	Expect(err).NotTo(HaveOccurred(), "locating module %s", module)
	return strings.TrimSpace(string(out))
}

func latestEnvTestBinaryDir() string {
	base := filepath.Join("..", "..", "bin", "k8s")
	entries, err := os.ReadDir(base)
	if err != nil {
		return ""
	}
	dir := ""
	for _, e := range entries {
		if e.IsDir() {
			dir = filepath.Join(base, e.Name())
		}
	}
	return dir
}

// newGitea creates a Gitea instance. Its Status.Ready stays false, which is
// what dependent resources see while Gitea is still provisioning.
func newGitea(ctx context.Context, name string) {
	g := &hyperspikeiov1.Forge{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: DEFAULT}}
	Expect(k8sClient.Create(ctx, g)).To(Succeed())
}

// newOrg creates an Org that points at the named Gitea instance.
func newOrg(ctx context.Context, name, gitea string) {
	o := &hyperspikeiov1.Org{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: DEFAULT},
		Spec:       hyperspikeiov1.OrgSpec{Instance: hyperspikeiov1.InstanceType{Name: gitea}},
	}
	Expect(k8sClient.Create(ctx, o)).To(Succeed())
}

// newUser creates a User that points at the named Gitea instance.
func newUser(ctx context.Context, name, gitea string) {
	u := &hyperspikeiov1.User{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: DEFAULT},
		Spec: hyperspikeiov1.UserSpec{
			Email:    name + "@example.com",
			Instance: hyperspikeiov1.InstanceType{Name: gitea},
		},
	}
	Expect(k8sClient.Create(ctx, u)).To(Succeed())
}

// provisionable is a User or Org, whose status records that its Gitea
// account exists.
type provisionable interface {
	client.Object
	*hyperspikeiov1.User | *hyperspikeiov1.Org
}

// markProvisioned sets Status.Provisioned, as the User or Org controller
// does once the account exists in Gitea.
func markProvisioned[T provisionable](ctx context.Context, obj T) {
	Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(obj), obj)).To(Succeed())
	switch o := any(obj).(type) {
	case *hyperspikeiov1.User:
		o.Status.Provisioned = true
	case *hyperspikeiov1.Org:
		o.Status.Provisioned = true
	}
	Expect(k8sClient.Status().Update(ctx, obj)).To(Succeed())
}

// cleanup strips finalizers and deletes obj. No controllers run in envtest to
// clear finalizers, so a plain Delete would leave objects behind.
func cleanup(ctx context.Context, obj client.Object) {
	if err := k8sClient.Get(ctx, client.ObjectKeyFromObject(obj), obj); err != nil {
		Expect(apierrors.IsNotFound(err)).To(BeTrue())
		return
	}
	if len(obj.GetFinalizers()) > 0 {
		obj.SetFinalizers(nil)
		Expect(k8sClient.Update(ctx, obj)).To(Succeed())
	}
	Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, obj))).To(Succeed())
}

// expectWaiting checks a reconcile that waits on a watched dependency: it
// neither fails nor polls, and the object's Ready condition is False with
// reason.
func expectWaiting(res reconcile.Result, err error, conditions []metav1.Condition, reason string) {
	GinkgoHelper()
	Expect(err).NotTo(HaveOccurred())
	Expect(res.RequeueAfter).To(BeZero(), "a watched dependency requeues the object, so it doesn't poll")
	cond := meta.FindStatusCondition(conditions, conditionReady)
	Expect(cond).NotTo(BeNil())
	Expect(cond.Status).To(Equal(metav1.ConditionFalse))
	Expect(cond.Reason).To(Equal(reason))
}
