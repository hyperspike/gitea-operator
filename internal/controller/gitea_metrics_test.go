/*
Copyright 2026 Dan Molik.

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

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"

	hyperspikeiov1 "hyperspike.io/gitea-operator/api/v1"
)

var _ = Describe("Gitea metrics token", func() {
	ctx := context.Background()
	const name = "metrics-token-test"
	var (
		r     *GiteaReconciler
		gitea *hyperspikeiov1.Gitea
	)

	BeforeEach(func() {
		r = &GiteaReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: events.NewFakeRecorder(20)}
		newGitea(ctx, name)
		gitea = &hyperspikeiov1.Gitea{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: DEFAULT}, gitea)).To(Succeed())
	})
	AfterEach(func() {
		cleanup(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name + "-metrics-token", Namespace: DEFAULT}})
		cleanup(ctx, &hyperspikeiov1.Gitea{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: DEFAULT}})
	})

	It("has no token and metrics off without spec.prometheus", func() {
		token, err := r.metricsToken(ctx, gitea)
		Expect(err).NotTo(HaveOccurred())
		Expect(token).To(BeEmpty())
		Expect(metricsSvc(gitea, token)).To(Equal("ENABLED=false"))
	})

	It("requires a token that stays the same across reconciles", func() {
		gitea.Spec.Prometheus = true
		first, err := r.metricsToken(ctx, gitea)
		Expect(err).NotTo(HaveOccurred())
		Expect(first).To(HaveLen(32))
		second, err := r.metricsToken(ctx, gitea)
		Expect(err).NotTo(HaveOccurred())
		Expect(second).To(Equal(first))

		Expect(metricsSvc(gitea, first)).To(ContainSubstring("ENABLED=true"))
		Expect(metricsSvc(gitea, first)).To(ContainSubstring("TOKEN=" + first))

		secret := &corev1.Secret{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name + "-metrics-token", Namespace: DEFAULT}, secret)).To(Succeed())
		Expect(metav1.IsControlledBy(secret, gitea)).To(BeTrue())
	})
})
