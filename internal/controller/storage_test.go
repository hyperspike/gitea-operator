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
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"

	hyperspikeiov1 "hyperspike.io/gitea-operator/api/v1"
)

var _ = Describe("Volume sizes", func() {
	ctx := context.Background()
	gib := func(n string) resource.Quantity { return resource.MustParse(n) }

	Describe("growPVC", func() {
		var (
			recorder *events.FakeRecorder
			owner    *hyperspikeiov1.Gitea
		)
		storageClass := func(name string, expand bool) {
			sc := &storagev1.StorageClass{
				ObjectMeta:           metav1.ObjectMeta{Name: name},
				Provisioner:          "example.com/fake",
				AllowVolumeExpansion: &expand,
			}
			Expect(k8sClient.Create(ctx, sc)).To(Succeed())
			DeferCleanup(func() { cleanup(ctx, sc) })
		}
		// boundPVC creates a PVC and marks it Bound: Kubernetes only lets the
		// requests of a bound claim change.
		boundPVC := func(name, class, size string) types.NamespacedName {
			pvc := &corev1.PersistentVolumeClaim{
				ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: DEFAULT},
				Spec: corev1.PersistentVolumeClaimSpec{
					AccessModes:      []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
					StorageClassName: &class,
					VolumeName:       name + "-pv",
					Resources: corev1.VolumeResourceRequirements{
						Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse(size)},
					},
				},
			}
			Expect(k8sClient.Create(ctx, pvc)).To(Succeed())
			pvc.Status.Phase = corev1.ClaimBound
			pvc.Status.Capacity = corev1.ResourceList{corev1.ResourceStorage: resource.MustParse(size)}
			Expect(k8sClient.Status().Update(ctx, pvc)).To(Succeed())
			DeferCleanup(func() { cleanup(ctx, pvc) })
			return types.NamespacedName{Name: name, Namespace: DEFAULT}
		}
		requested := func(key types.NamespacedName) resource.Quantity {
			pvc := &corev1.PersistentVolumeClaim{}
			Expect(k8sClient.Get(ctx, key, pvc)).To(Succeed())
			return pvc.Spec.Resources.Requests[corev1.ResourceStorage]
		}

		BeforeEach(func() {
			recorder = events.NewFakeRecorder(10)
			owner = &hyperspikeiov1.Gitea{ObjectMeta: metav1.ObjectMeta{Name: "storage-test", Namespace: DEFAULT}}
		})

		It("grows a PVC whose StorageClass allows expansion", func() {
			storageClass("expandable", true)
			key := boundPVC("grow-pvc", "expandable", "1Gi")

			Expect(growPVC(ctx, k8sClient, recorder, owner, key, gib("2Gi"))).To(Succeed())
			Expect(sameSize(requested(key), gib("2Gi"))).To(BeTrue())
			Expect(recorder.Events).To(Receive(ContainSubstring(reasonStorageExpanding)))
		})

		It("reports, without failing, a StorageClass that can't expand", func() {
			storageClass("fixed", false)
			key := boundPVC("fixed-pvc", "fixed", "1Gi")

			Expect(growPVC(ctx, k8sClient, recorder, owner, key, gib("2Gi"))).To(Succeed())
			Expect(sameSize(requested(key), gib("1Gi"))).To(BeTrue())
			Expect(recorder.Events).To(Receive(ContainSubstring(reasonStorageNotExpandable)))
		})

		It("reports a shrink instead of applying it", func() {
			storageClass("shrink", true)
			key := boundPVC("shrink-pvc", "shrink", "2Gi")

			Expect(growPVC(ctx, k8sClient, recorder, owner, key, gib("1Gi"))).To(Succeed())
			Expect(sameSize(requested(key), gib("2Gi"))).To(BeTrue())
			Expect(recorder.Events).To(Receive(ContainSubstring(reasonStorageShrink)))
		})

		It("leaves a PVC that's already the right size, or missing, alone", func() {
			storageClass("same", true)
			key := boundPVC("same-pvc", "same", "1Gi")

			Expect(growPVC(ctx, k8sClient, recorder, owner, key, gib("1024Mi"))).To(Succeed())
			Expect(growPVC(ctx, k8sClient, recorder, owner,
				types.NamespacedName{Name: "no-such-pvc", Namespace: DEFAULT}, gib("1Gi"))).To(Succeed())
			Expect(recorder.Events).To(BeEmpty())
		})
	})

	DescribeTable("growSize only grows a database volume",
		func(current, want, wantSize string, wantGrow bool) {
			recorder := events.NewFakeRecorder(1)
			size, grow := growSize(recorder, &hyperspikeiov1.Gitea{}, "database", current, gib(want))
			Expect(size).To(Equal(wantSize))
			Expect(grow).To(Equal(wantGrow))
		},
		Entry("grow", "15Gi", "20Gi", "20Gi", true),
		Entry("same size, different unit", "1Gi", "1024Mi", "1Gi", false),
		Entry("shrink is kept", "20Gi", "15Gi", "20Gi", false),
	)

	It("sizes a runner's volume from the spec, defaulting to 10Gi", func() {
		runner := &hyperspikeiov1.Runner{ObjectMeta: metav1.ObjectMeta{Name: "r", Namespace: DEFAULT}, Spec: hyperspikeiov1.RunnerSpec{Replicas: new(int32(1))}}
		claim := func(sts *appsv1.StatefulSet) resource.Quantity {
			return sts.Spec.VolumeClaimTemplates[0].Spec.Resources.Requests[corev1.ResourceStorage]
		}
		Expect(sameSize(claim(runnerStatefulSet(runner, testTarget("http://git"))), gib("10Gi"))).To(BeTrue())

		size := gib("25Gi")
		runner.Spec.Storage = &hyperspikeiov1.RunnerStorageSpec{Size: &size}
		Expect(sameSize(claim(runnerStatefulSet(runner, testTarget("http://git"))), size)).To(BeTrue())
	})

	It("sizes the Gitea data volume from the spec", func() {
		const name = "storage-sts"
		newGitea(ctx, name)
		gitea := &hyperspikeiov1.Gitea{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: DEFAULT}, gitea)).To(Succeed())
		size := gib("5Gi")
		gitea.Spec.Storage = &hyperspikeiov1.GiteaStorageSpec{GiteaSize: &size}
		DeferCleanup(func() {
			cleanup(ctx, &appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: DEFAULT}})
			cleanup(ctx, gitea)
		})

		r := &GiteaReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: events.NewFakeRecorder(20)}
		Expect(r.upsertGiteaSts(ctx, gitea, "")).To(Succeed())
		sts := &appsv1.StatefulSet{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: DEFAULT}, sts)).To(Succeed())
		got := sts.Spec.VolumeClaimTemplates[0].Spec.Resources.Requests[corev1.ResourceStorage]
		Expect(sameSize(got, size)).To(BeTrue())
	})
})

func sameSize(a, b resource.Quantity) bool { return a.Cmp(b) == 0 }
