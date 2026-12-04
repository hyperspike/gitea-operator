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
	"errors"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	hyperspikeiov1 "hyperspike.io/forge-operator/api/v1"
)

var _ = Describe("cluster domain", func() {
	DescribeTable("domainFromPTR",
		func(name, want string, ok bool) {
			got, gotOK := domainFromPTR(name)
			Expect(gotOK).To(Equal(ok))
			if ok {
				Expect(got).To(Equal(want))
			}
		},
		Entry("default domain", "10-0-0-1.cert-manager.cert-manager.svc.cluster.local.", "cluster.local", true),
		Entry("custom domain", "10-0-0-1.cert-manager.cert-manager.svc.k8s.example.com", "k8s.example.com", true),
		Entry("no .svc.", "host.example.com.", "", false),
		Entry("nothing after .svc.", "10-0-0-1.cert-manager.svc.", "", false),
	)

	Describe("clusterDomain", func() {
		ctx := context.Background()
		const name = "cluster-domain-test"
		key := types.NamespacedName{Name: name, Namespace: DEFAULT}
		var (
			gitea       *hyperspikeiov1.Gitea
			failingList client.Client
		)
		reconciler := func(c client.Client) *GiteaReconciler {
			return &GiteaReconciler{Client: c, Scheme: k8sClient.Scheme(), Recorder: events.NewFakeRecorder(10)}
		}

		BeforeEach(func() {
			base, err := client.NewWithWatch(cfg, client.Options{Scheme: k8sClient.Scheme()})
			Expect(err).NotTo(HaveOccurred())
			failingList = interceptor.NewClient(base, interceptor.Funcs{
				List: func(context.Context, client.WithWatch, client.ObjectList, ...client.ListOption) error {
					return errors.New("pods is forbidden")
				},
			})
			newGitea(ctx, name)
			gitea = &hyperspikeiov1.Gitea{}
			Expect(k8sClient.Get(ctx, key, gitea)).To(Succeed())
		})
		AfterEach(func() {
			cleanup(ctx, &hyperspikeiov1.Gitea{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: DEFAULT}})
		})

		It("uses spec.clusterDomain when set", func() {
			gitea.Spec.ClusterDomain = "k8s.example.com"
			Expect(reconciler(failingList).clusterDomain(ctx, gitea)).To(Equal("k8s.example.com"))
		})

		It("falls back when cert-manager can't be listed", func() {
			GinkgoT().Setenv("CLUSTER_DOMAIN", "")
			Expect(reconciler(failingList).clusterDomain(ctx, gitea)).To(Equal("cluster.local"))
			GinkgoT().Setenv("CLUSTER_DOMAIN", "corp.internal")
			Expect(reconciler(failingList).clusterDomain(ctx, gitea)).To(Equal("corp.internal"))
		})

		It("never writes the detected domain back to the spec", func() {
			before := gitea.ResourceVersion
			Expect(reconciler(k8sClient).clusterDomain(ctx, gitea)).NotTo(BeEmpty())
			Expect(gitea.Spec.ClusterDomain).To(BeEmpty())
			live := &hyperspikeiov1.Gitea{}
			Expect(k8sClient.Get(ctx, key, live)).To(Succeed())
			Expect(live.ResourceVersion).To(Equal(before))
			Expect(live.Spec.ClusterDomain).To(BeEmpty())
		})
	})
})
