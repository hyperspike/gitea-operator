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
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	hyperspikeiov1 "hyperspike.io/gitea-operator/api/v1"
)

var _ = Describe("MigrateRepo Controller", func() {
	ctx := context.Background()
	key := types.NamespacedName{Name: "migraterepo-test", Namespace: DEFAULT}
	const (
		giteaName = "migraterepo-test-gitea"
		orgName   = "migraterepo-test-org"
	)

	newRepo := func(org *hyperspikeiov1.OrgRef) {
		repo := &hyperspikeiov1.MigrateRepo{
			ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace},
			Spec:       hyperspikeiov1.MigrateRepoSpec{Org: org},
		}
		Expect(k8sClient.Create(ctx, repo)).To(Succeed())
	}

	AfterEach(func() {
		cleanup(ctx, &hyperspikeiov1.MigrateRepo{ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: DEFAULT}})
		cleanup(ctx, &hyperspikeiov1.Org{ObjectMeta: metav1.ObjectMeta{Name: orgName, Namespace: DEFAULT}})
		cleanup(ctx, &hyperspikeiov1.Gitea{ObjectMeta: metav1.ObjectMeta{Name: giteaName, Namespace: DEFAULT}})
	})

	It("returns an error instead of panicking when no org is set", func() {
		newRepo(nil)
		r := &MigrateRepoReconciler{Client: k8sClient, Scheme: k8sClient.Scheme()}
		_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: key})
		Expect(err).To(MatchError(ContainSubstring("org reference is required")))
	})

	It("requeues while the Gitea instance is not ready", func() {
		newGitea(ctx, giteaName)
		newOrg(ctx, orgName, giteaName)
		newRepo(&hyperspikeiov1.OrgRef{Name: orgName})
		r := &MigrateRepoReconciler{Client: k8sClient, Scheme: k8sClient.Scheme()}
		res, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: key})
		Expect(err).NotTo(HaveOccurred())
		Expect(res.RequeueAfter).To(BeNumerically(">", 0))
	})
})
