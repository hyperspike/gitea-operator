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
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	hyperv1 "hyperspike.io/forge-operator/api/v1"
	hclient "hyperspike.io/forge-operator/internal/client"
)

var _ = Describe("Gitea migration to Forge", func() {
	ctx := context.Background()

	newLegacy := func() *GiteaReconciler {
		rec := events.NewFakeRecorder(100)
		return &GiteaReconciler{
			Client:    k8sClient,
			APIReader: k8sClient,
			Recorder:  rec,
			Forge:     &ForgeReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: rec},
		}
	}
	reconcileGitea := func(key types.NamespacedName) {
		_, err := newLegacy().Reconcile(ctx, reconcile.Request{NamespacedName: key})
		Expect(err).NotTo(HaveOccurred())
	}

	// createGitea creates a Gitea as an older operator left it: with the
	// object storage finalizer, a tracking label, and a Secret it owns.
	createGitea := func(name string) (*hyperv1.Gitea, *corev1.Secret) {
		g := &hyperv1.Gitea{
			ObjectMeta: metav1.ObjectMeta{
				Name: name, Namespace: DEFAULT,
				Labels:     map[string]string{"app.kubernetes.io/instance": "infra"},
				Finalizers: []string{objectFinalizer},
			},
			Spec: hyperv1.ForgeSpec{Image: "gitea/gitea:1.25"},
		}
		Expect(k8sClient.Create(ctx, g)).To(Succeed())
		s := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name + "-owned", Namespace: DEFAULT}}
		Expect(controllerutil.SetControllerReference(g, s, k8sClient.Scheme())).To(Succeed())
		Expect(k8sClient.Create(ctx, s)).To(Succeed())
		return g, s
	}
	getForge := func(key types.NamespacedName) *hyperv1.Forge {
		f := &hyperv1.Forge{}
		Expect(k8sClient.Get(ctx, key, f)).To(Succeed())
		return f
	}
	getGitea := func(key types.NamespacedName) *hyperv1.Gitea {
		g := &hyperv1.Gitea{}
		Expect(k8sClient.Get(ctx, key, g)).To(Succeed())
		return g
	}
	migratedReason := func(key types.NamespacedName) string {
		c := meta.FindStatusCondition(getGitea(key).Status.Conditions, conditionMigrated)
		if c == nil {
			return ""
		}
		return c.Reason
	}
	// applyForge writes the Forge's spec as kubectl would.
	applyForge := func(key types.NamespacedName, image string) {
		f := getForge(key)
		f.Spec.Image = image
		Expect(k8sClient.Update(ctx, f, client.FieldOwner("kubectl-client-side-apply"))).To(Succeed())
	}

	It("moves a Gitea and its objects to a Forge", func() {
		g, s := createGitea("legacy-move")
		key := client.ObjectKeyFromObject(g)
		reconcileGitea(key)

		f := getForge(key)
		Expect(f.Spec.Image).To(Equal("gitea/gitea:1.25"))
		Expect(f.Labels).NotTo(HaveKey("app.kubernetes.io/instance"), "tracking labels would get the Forge pruned")
		Expect(f.Annotations).To(HaveKeyWithValue(giteaUIDAnnotation, string(g.UID)))
		Expect(f.Annotations).To(HaveKeyWithValue(objectPrefixAnnotation, hclient.LegacyNamePrefix),
			"a Gitea with the finalizer named its bucket with the legacy prefix")
		Expect(f.Finalizers).To(ContainElement(objectFinalizer))

		got := getGitea(key)
		Expect(got.Finalizers).NotTo(ContainElement(objectFinalizer), "the Forge cleans up its object storage now")
		Expect(got.Finalizers).To(ContainElement(giteaFinalizer))
		Expect(migratedReason(key)).To(Equal(reasonMirrored))

		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(s), s)).To(Succeed())
		owner := metav1.GetControllerOf(s)
		Expect(owner).NotTo(BeNil())
		Expect(owner.Kind).To(Equal("Forge"))
		Expect(owner.UID).To(Equal(f.UID))

		Expect(instanceUID(f)).To(Equal(g.UID))
		Expect(backupBucketName(f)).To(Equal(backupBucketName(asForge(g))), "the backup bucket keeps its name")
	})

	It("holds the Forge reconciler until the Gitea's objects have moved", func() {
		g, _ := createGitea("legacy-wait")
		key := client.ObjectKeyFromObject(g)
		// A Forge applied beside the Gitea before the operator moved it.
		f := &hyperv1.Forge{ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: DEFAULT}}
		Expect(k8sClient.Create(ctx, f, client.FieldOwner("kubectl-client-side-apply"))).To(Succeed())

		r := &ForgeReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: events.NewFakeRecorder(10)}
		_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: key})
		Expect(err).NotTo(HaveOccurred())
		ready := meta.FindStatusCondition(getForge(key).Status.Conditions, conditionReady)
		Expect(ready).NotTo(BeNil())
		Expect(ready.Reason).To(Equal(reasonMigrating))

		reconcileGitea(key)
		migrating, err := r.migratingFromGitea(ctx, getForge(key))
		Expect(err).NotTo(HaveOccurred())
		Expect(migrating).To(BeFalse())
		Expect(migratedReason(key)).To(Equal(reasonManagedDirectly), "a Forge someone applied is theirs")
	})

	It("copies the Gitea's spec until the Forge is managed directly", func() {
		g, _ := createGitea("legacy-mirror")
		key := client.ObjectKeyFromObject(g)
		reconcileGitea(key)

		g = getGitea(key)
		g.Spec.Image = "gitea/gitea:1.26"
		Expect(k8sClient.Update(ctx, g)).To(Succeed())
		reconcileGitea(key)
		Expect(getForge(key).Spec.Image).To(Equal("gitea/gitea:1.26"))

		applyForge(key, "codeberg.org/forgejo/forgejo:13")
		g = getGitea(key)
		g.Spec.Image = "gitea/gitea:1.27"
		Expect(k8sClient.Update(ctx, g)).To(Succeed())
		reconcileGitea(key)
		Expect(getForge(key).Spec.Image).To(Equal("codeberg.org/forgejo/forgejo:13"))
		Expect(migratedReason(key)).To(Equal(reasonManagedDirectly))
	})

	It("copies the Forge's status to the Gitea", func() {
		g, _ := createGitea("legacy-status")
		key := client.ObjectKeyFromObject(g)
		reconcileGitea(key)
		f := getForge(key)
		f.Status.Ready = true
		f.Status.Host = "legacy.example.com"
		meta.SetStatusCondition(&f.Status.Conditions, metav1.Condition{
			Type: conditionReady, Status: metav1.ConditionTrue, Reason: "Running", ObservedGeneration: f.Generation,
		})
		Expect(k8sClient.Status().Update(ctx, f)).To(Succeed())
		reconcileGitea(key)

		got := getGitea(key)
		Expect(got.Status.Ready).To(BeTrue())
		Expect(got.Status.Host).To(Equal("legacy.example.com"))
		ready := meta.FindStatusCondition(got.Status.Conditions, conditionReady)
		Expect(ready).NotTo(BeNil())
		Expect(ready.ObservedGeneration).To(Equal(got.Generation))
		Expect(meta.IsStatusConditionTrue(got.Status.Conditions, conditionMigrated)).To(BeTrue())
	})

	It("deletes the Forge with the Gitea unless it is managed directly", func() {
		g, _ := createGitea("legacy-delete")
		key := client.ObjectKeyFromObject(g)
		reconcileGitea(key)
		Expect(k8sClient.Delete(ctx, getGitea(key))).To(Succeed())
		reconcileGitea(key)
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, key, &hyperv1.Gitea{}))).To(BeTrue())
		// The object storage finalizer holds the Forge for its own cleanup.
		Expect(getForge(key).DeletionTimestamp.IsZero()).To(BeFalse())

		g, _ = createGitea("legacy-keep")
		key = client.ObjectKeyFromObject(g)
		reconcileGitea(key)
		applyForge(key, "gitea/gitea:1.26")
		Expect(k8sClient.Delete(ctx, getGitea(key))).To(Succeed())
		reconcileGitea(key)
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, key, &hyperv1.Gitea{}))).To(BeTrue())
		Expect(getForge(key).DeletionTimestamp.IsZero()).To(BeTrue())
	})

	It("moves the objects of a Gitea deleted beside a Forge applied in its place", func() {
		g, s := createGitea("legacy-swap")
		key := client.ObjectKeyFromObject(g)
		Expect(k8sClient.Create(ctx, &hyperv1.Forge{ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: DEFAULT}},
			client.FieldOwner("argocd-controller"))).To(Succeed())
		// Deleted before the operator saw it: the Gitea still holds its
		// objects and its object storage finalizer.
		Expect(k8sClient.Delete(ctx, getGitea(key))).To(Succeed())
		reconcileGitea(key)

		f := getForge(key)
		Expect(f.DeletionTimestamp.IsZero()).To(BeTrue())
		Expect(f.Finalizers).To(ContainElement(objectFinalizer))
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(s), s)).To(Succeed())
		Expect(metav1.GetControllerOf(s).UID).To(Equal(f.UID))
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, key, &hyperv1.Gitea{}))).To(BeTrue())
	})
})

var _ = Describe("reownRefs", func() {
	It("replaces only the Gitea's reference", func() {
		forge := &hyperv1.Forge{ObjectMeta: metav1.ObjectMeta{Name: "legacy", UID: "forge-uid"}}
		refs := []metav1.OwnerReference{
			{APIVersion: "v1", Kind: "ConfigMap", Name: "unrelated", UID: "other-uid"},
			{APIVersion: "hyperspike.io/v1", Kind: "Gitea", Name: "legacy", UID: "gitea-uid",
				Controller: new(true), BlockOwnerDeletion: new(true)},
		}
		got, moved := reownRefs(refs, "gitea-uid", forge)
		Expect(moved).To(BeTrue())
		Expect(got[0]).To(Equal(refs[0]))
		Expect(got[1]).To(Equal(metav1.OwnerReference{APIVersion: "hyperspike.io/v1", Kind: "Forge", Name: "legacy",
			UID: "forge-uid", Controller: new(true), BlockOwnerDeletion: new(true)}))

		_, moved = reownRefs(refs[:1], "gitea-uid", forge)
		Expect(moved).To(BeFalse())
	})
})
