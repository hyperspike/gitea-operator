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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	hyperspikeiov1 "hyperspike.io/gitea-operator/api/v1"
)

var _ = Describe("Runner Controller", func() {
	ctx := context.Background()
	key := types.NamespacedName{Name: "runner-test", Namespace: DEFAULT}
	const (
		giteaName = "runner-test-gitea"
		orgName   = "runner-test-org"
	)

	newRunner := func(org *hyperspikeiov1.OrgRef) {
		runner := &hyperspikeiov1.Runner{
			ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace},
			Spec:       hyperspikeiov1.RunnerSpec{Org: org},
		}
		Expect(k8sClient.Create(ctx, runner)).To(Succeed())
	}
	reconciler := func() *RunnerReconciler {
		return &RunnerReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: events.NewFakeRecorder(100)}
	}

	AfterEach(func() {
		cleanup(ctx, &hyperspikeiov1.Runner{ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: DEFAULT}})
		cleanup(ctx, &hyperspikeiov1.Org{ObjectMeta: metav1.ObjectMeta{Name: orgName, Namespace: DEFAULT}})
		cleanup(ctx, &hyperspikeiov1.Gitea{ObjectMeta: metav1.ObjectMeta{Name: giteaName, Namespace: DEFAULT}})
	})

	It("returns an error instead of panicking when no org is set", func() {
		newRunner(nil)
		_, err := reconciler().Reconcile(ctx, reconcile.Request{NamespacedName: key})
		Expect(err).To(MatchError(ContainSubstring("org reference is required")))
	})

	It("waits while the Gitea instance is not ready", func() {
		newGitea(ctx, giteaName)
		newOrg(ctx, orgName, giteaName)
		newRunner(&hyperspikeiov1.OrgRef{Name: orgName})
		res, err := reconciler().Reconcile(ctx, reconcile.Request{NamespacedName: key})
		runner := &hyperspikeiov1.Runner{}
		Expect(k8sClient.Get(ctx, key, runner)).To(Succeed())
		expectWaiting(res, err, runner.Status.Conditions, reasonGiteaNotReady)
	})

	It("waits for an org that does not exist", func() {
		newRunner(&hyperspikeiov1.OrgRef{Name: orgName})
		res, err := reconciler().Reconcile(ctx, reconcile.Request{NamespacedName: key})
		runner := &hyperspikeiov1.Runner{}
		Expect(k8sClient.Get(ctx, key, runner)).To(Succeed())
		expectWaiting(res, err, runner.Status.Conditions, "OrgNotFound")
	})
})
