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

// Package integration runs the operator's controllers and clients against
// real services started with testcontainers-go: Gitea and Forgejo for the
// User, Org and Repo reconcilers, and MinIO and Moto for the object storage
// clients. The Kubernetes API is envtest's, so no cluster is needed,
// only a Docker-compatible container runtime.
//
// The tests are behind the integration build tag; run them with
// `make test-integration`.
package integration

import (
	"os"
	"path/filepath"
	"sync"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"

	hyperv1 "hyperspike.io/forge-operator/api/v1"
	hclient "hyperspike.io/forge-operator/internal/client"
)

var (
	cfg       *rest.Config
	k8sClient client.Client
	testEnv   *envtest.Environment
)

// forgeURLs maps "namespace/name" of a Gitea resource to the URL of the forge
// container standing in for it, so hclient.Build reaches the container
// instead of an in-cluster Service.
var (
	forgeURLsMu sync.RWMutex
	forgeURLs   = map[string]string{}
)

func registerForgeURL(git *hyperv1.Gitea, url string) {
	forgeURLsMu.Lock()
	defer forgeURLsMu.Unlock()
	forgeURLs[git.Namespace+"/"+git.Name] = url
}

func TestIntegration(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Integration Suite")
}

var _ = BeforeSuite(func() {
	logf.SetLogger(zap.New(zap.WriteTo(GinkgoWriter), zap.UseDevMode(true)))

	By("bootstrapping the envtest API server")
	testEnv = &envtest.Environment{
		CRDDirectoryPaths:     []string{filepath.Join("..", "..", "config", "crd", "bases")},
		ErrorIfCRDPathMissing: true,
	}
	if dir := latestEnvTestBinaryDir(); dir != "" && os.Getenv("KUBEBUILDER_ASSETS") == "" {
		testEnv.BinaryAssetsDirectory = dir
	}
	var err error
	cfg, err = testEnv.Start()
	Expect(err).NotTo(HaveOccurred())

	Expect(hyperv1.AddToScheme(scheme.Scheme)).To(Succeed())
	k8sClient, err = client.New(cfg, client.Options{Scheme: scheme.Scheme})
	Expect(err).NotTo(HaveOccurred())

	original := hclient.ServiceURL
	hclient.ServiceURL = func(git *hyperv1.Gitea) string {
		forgeURLsMu.RLock()
		defer forgeURLsMu.RUnlock()
		if url, ok := forgeURLs[git.Namespace+"/"+git.Name]; ok {
			return url
		}
		return original(git)
	}
	DeferCleanup(func() { hclient.ServiceURL = original })
})

var _ = AfterSuite(func() {
	if testEnv != nil {
		Expect(testEnv.Stop()).To(Succeed())
	}
})

// latestEnvTestBinaryDir finds envtest binaries downloaded by `make envtest`,
// so the suite also runs without KUBEBUILDER_ASSETS, e.g. from an IDE.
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

// envOr returns the environment variable key, or def when it is unset.
func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
