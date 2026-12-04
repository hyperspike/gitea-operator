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
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"

	hyperspikeiov1 "hyperspike.io/forge-operator/api/v1"
)

var _ = Describe("Postgres pod RBAC", func() {
	ctx := context.Background()
	const name = "pg-rbac-test"
	key := types.NamespacedName{Name: name, Namespace: DEFAULT}
	var (
		r     *GiteaReconciler
		gitea *hyperspikeiov1.Gitea
	)
	legacyCRB := func(namespace string) *rbacv1.ClusterRoleBinding {
		return &rbacv1.ClusterRoleBinding{
			ObjectMeta: metav1.ObjectMeta{Name: name, Labels: labels(name)},
			Subjects:   []rbacv1.Subject{{Kind: "ServiceAccount", Name: postgresPod, Namespace: namespace}},
			RoleRef:    rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: postgresPod},
		}
	}
	crbExists := func() bool {
		err := k8sClient.Get(ctx, types.NamespacedName{Name: name}, &rbacv1.ClusterRoleBinding{})
		if apierrors.IsNotFound(err) {
			return false
		}
		Expect(err).NotTo(HaveOccurred())
		return true
	}
	pgKey := types.NamespacedName{Name: name + "-" + name, Namespace: DEFAULT}

	BeforeEach(func() {
		r = &GiteaReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: events.NewFakeRecorder(20)}
		newGitea(ctx, name)
		gitea = &hyperspikeiov1.Gitea{}
		Expect(k8sClient.Get(ctx, key, gitea)).To(Succeed())
	})
	AfterEach(func() {
		cleanup(ctx, &zalandov1.Postgresql{ObjectMeta: metav1.ObjectMeta{Name: pgKey.Name, Namespace: DEFAULT}})
		cleanup(ctx, &rbacv1.RoleBinding{ObjectMeta: metav1.ObjectMeta{Name: name + "-" + postgresPod, Namespace: DEFAULT}})
		cleanup(ctx, &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: name}})
		cleanup(ctx, &hyperspikeiov1.Gitea{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: DEFAULT}})
	})

	It("binds postgres-pod in the Gitea's namespace, owned by the Gitea", func() {
		Expect(r.upsertPostgresPodBinding(ctx, gitea)).To(Succeed())
		Expect(r.upsertPostgresPodBinding(ctx, gitea)).To(Succeed())

		rb := &rbacv1.RoleBinding{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name + "-" + postgresPod, Namespace: DEFAULT}, rb)).To(Succeed())
		Expect(rb.Subjects).To(ConsistOf(rbacv1.Subject{Kind: "ServiceAccount", Name: postgresPod, Namespace: DEFAULT}))
		Expect(rb.RoleRef).To(Equal(rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: postgresPod}))
		Expect(metav1.IsControlledBy(rb, gitea)).To(BeTrue())
	})

	It("replaces the legacy ClusterRoleBinding for this namespace", func() {
		Expect(k8sClient.Create(ctx, legacyCRB(DEFAULT))).To(Succeed())
		Expect(r.upsertPostgresPodBinding(ctx, gitea)).To(Succeed())
		Expect(crbExists()).To(BeFalse())
	})

	It("leaves a same-named ClusterRoleBinding for another namespace alone", func() {
		Expect(k8sClient.Create(ctx, legacyCRB("elsewhere"))).To(Succeed())
		Expect(r.upsertPostgresPodBinding(ctx, gitea)).To(Succeed())
		Expect(crbExists()).To(BeTrue())
	})

	It("creates the Postgresql even when a binding already exists, and recreates it", func() {
		Expect(k8sClient.Create(ctx, legacyCRB("elsewhere"))).To(Succeed())
		Expect(r.upsertPG(ctx, gitea)).To(Succeed())
		Expect(k8sClient.Get(ctx, pgKey, &zalandov1.Postgresql{})).To(Succeed())

		cleanup(ctx, &zalandov1.Postgresql{ObjectMeta: metav1.ObjectMeta{Name: pgKey.Name, Namespace: DEFAULT}})
		Expect(r.upsertPG(ctx, gitea)).To(Succeed())
		Expect(k8sClient.Get(ctx, pgKey, &zalandov1.Postgresql{})).To(Succeed())
	})

	It("keeps the default resources until spec.postgres.resources is set, then applies them", func() {
		Expect(r.upsertPG(ctx, gitea)).To(Succeed())
		pg := &zalandov1.Postgresql{}
		Expect(k8sClient.Get(ctx, pgKey, pg)).To(Succeed())
		Expect(pg.Spec.Resources.ResourceLimits.Memory).To(HaveValue(Equal("1280Mi")))
		rv := pg.ResourceVersion
		Expect(r.upsertPG(ctx, gitea)).To(Succeed())
		Expect(k8sClient.Get(ctx, pgKey, pg)).To(Succeed())
		Expect(pg.ResourceVersion).To(Equal(rv), "a second reconcile should not update")

		gitea.Spec.Postgres.Resources = &corev1.ResourceRequirements{
			Requests: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("1Gi")},
			Limits:   corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("4Gi")},
		}
		Expect(r.upsertPG(ctx, gitea)).To(Succeed())
		Expect(k8sClient.Get(ctx, pgKey, pg)).To(Succeed())
		Expect(pg.Spec.Resources.ResourceRequests.Memory).To(HaveValue(Equal("1Gi")))
		Expect(pg.Spec.Resources.ResourceLimits.Memory).To(HaveValue(Equal("4Gi")))
		Expect(pg.Spec.Resources.ResourceLimits.CPU).To(BeNil(), "cpu left out entirely stays Zalando's")
		rv = pg.ResourceVersion
		Expect(r.upsertPG(ctx, gitea)).To(Succeed())
		Expect(k8sClient.Get(ctx, pgKey, pg)).To(Succeed())
		Expect(pg.ResourceVersion).To(Equal(rv), "a second reconcile should not update")
	})

	It("doesn't update again when the live Postgresql drops a field", func() {
		gitea.Spec.Postgres.Resources = &corev1.ResourceRequirements{
			Limits: corev1.ResourceList{corev1.ResourceHugePagesPrefix + "2Mi": resource.MustParse("100Mi")},
		}
		Expect(r.upsertPG(ctx, gitea)).To(Succeed())
		pg := &zalandov1.Postgresql{}
		Expect(k8sClient.Get(ctx, pgKey, pg)).To(Succeed())
		Expect(pg.Annotations).To(HaveKey(postgresResourcesHashKey))
		// As an older CRD that prunes hugepages would store it.
		pg.Spec.ResourceLimits.HugePages2Mi = nil
		Expect(k8sClient.Update(ctx, pg)).To(Succeed())
		rv := pg.ResourceVersion
		Expect(r.upsertPG(ctx, gitea)).To(Succeed())
		Expect(k8sClient.Get(ctx, pgKey, pg)).To(Succeed())
		Expect(pg.ResourceVersion).To(Equal(rv))
	})

	It("fills a zalando cpu or memory request or limit left out without crossing the other", func() {
		got := zalandoResources(corev1.ResourceRequirements{
			Requests: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("4Gi")},
			Limits:   corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("5m")},
		})
		Expect(got.ResourceLimits.Memory).To(HaveValue(Equal("4Gi")), "raised to the request")
		Expect(got.ResourceRequests.CPU).To(HaveValue(Equal("5m")), "lowered to the limit")
		Expect(got.ResourceRequests.Memory).To(HaveValue(Equal("4Gi")))
		Expect(got.ResourceLimits.CPU).To(HaveValue(Equal("5m")))
		Expect(got.ResourceLimits.HugePages2Mi).To(BeNil())
	})

	It("rejects resources the zalando provider can't take", func() {
		g := &hyperspikeiov1.Gitea{
			ObjectMeta: metav1.ObjectMeta{Name: "pg-res-invalid", Namespace: DEFAULT},
			Spec: hyperspikeiov1.GiteaSpec{Postgres: hyperspikeiov1.PostgresSpec{
				Resources: &corev1.ResourceRequirements{
					Limits: corev1.ResourceList{corev1.ResourceEphemeralStorage: resource.MustParse("10Gi")},
				},
			}},
		}
		err := k8sClient.Create(ctx, g)
		Expect(apierrors.IsInvalid(err)).To(BeTrue(), "%v", err)
		Expect(err.Error()).To(ContainSubstring("zalando provider"))

		g.Spec.Postgres.Provider = Cnpg
		Expect(k8sClient.Create(ctx, g)).To(Succeed())
		cleanup(ctx, g)
	})

	It("gives CNPG spec.postgres.resources, or the defaults", func() {
		def := postgresResources(gitea)
		Expect(def.Limits.Memory().String()).To(Equal("1280Mi"))
		gitea.Spec.Postgres.Resources = &corev1.ResourceRequirements{
			Limits: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("4Gi")},
		}
		got := postgresResources(gitea)
		Expect(got.Limits.Memory().String()).To(Equal("4Gi"))
		Expect(got.Requests).To(BeEmpty())
	})
})
