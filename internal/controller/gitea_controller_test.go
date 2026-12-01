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

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	zalandov1 "github.com/zalando/postgres-operator/pkg/apis/acid.zalan.do/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	hyperspikeiov1 "hyperspike.io/gitea-operator/api/v1"
)

var _ = Describe("Gitea Controller", func() {
	ctx := context.Background()
	key := types.NamespacedName{Name: "gitea-test", Namespace: DEFAULT}

	AfterEach(func() {
		cleanup(ctx, &zalandov1.Postgresql{ObjectMeta: metav1.ObjectMeta{Name: key.Name + "-" + key.Name, Namespace: DEFAULT}})
		cleanup(ctx, &hyperspikeiov1.Gitea{ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: DEFAULT}})
	})

	It("ignores a Gitea that no longer exists", func() {
		r := &GiteaReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: events.NewFakeRecorder(100)}
		res, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: key})
		Expect(err).NotTo(HaveOccurred())
		Expect(res.RequeueAfter).To(BeZero())
	})

	It("provisions a Postgresql and waits for it to come up", func() {
		newGitea(ctx, key.Name)

		r := &GiteaReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: events.NewFakeRecorder(100)}
		res, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: key})
		Expect(err).NotTo(HaveOccurred())
		Expect(res.RequeueAfter).To(BeNumerically(">", 0))

		pg := &zalandov1.Postgresql{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: key.Name + "-" + key.Name, Namespace: DEFAULT}, pg)).To(Succeed())
		Expect(metav1.IsControlledBy(pg, mustGetGitea(ctx, key))).To(BeTrue())

		g := mustGetGitea(ctx, key)
		Expect(g.Status.Ready).To(BeFalse())
	})
})

func mustGetGitea(ctx context.Context, key types.NamespacedName) *hyperspikeiov1.Gitea {
	g := &hyperspikeiov1.Gitea{}
	Expect(k8sClient.Get(ctx, key, g)).To(Succeed())
	return g
}
