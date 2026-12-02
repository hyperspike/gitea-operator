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
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/tools/events"

	hyperspikeiov1 "hyperspike.io/gitea-operator/api/v1"
)

var _ = Describe("Gitea SSH and scheduling", func() {
	ctx := context.Background()
	const name = "ssh-test"
	key := types.NamespacedName{Name: name, Namespace: DEFAULT}
	sshKey := types.NamespacedName{Name: name + "-ssh", Namespace: DEFAULT}

	var r *GiteaReconciler
	var gitea *hyperspikeiov1.Gitea

	// update applies fn to the live Gitea and refreshes the local copy.
	update := func(fn func(*hyperspikeiov1.Gitea)) {
		Expect(k8sClient.Get(ctx, key, gitea)).To(Succeed())
		fn(gitea)
		Expect(k8sClient.Update(ctx, gitea)).To(Succeed())
	}

	BeforeEach(func() {
		r = &GiteaReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: events.NewFakeRecorder(20)}
		newGitea(ctx, name)
		gitea = &hyperspikeiov1.Gitea{}
		Expect(k8sClient.Get(ctx, key, gitea)).To(Succeed())
	})

	AfterEach(func() {
		cleanup(ctx, &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: sshKey.Name, Namespace: DEFAULT}})
		cleanup(ctx, &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: DEFAULT}})
		cleanup(ctx, &appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: DEFAULT}})
		cleanup(ctx, &hyperspikeiov1.Gitea{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: DEFAULT}})
	})

	Describe("in-cluster Service", func() {
		It("exposes http and ssh", func() {
			Expect(r.upsertGiteaSvc(ctx, gitea)).To(Succeed())
			svc := &corev1.Service{}
			Expect(k8sClient.Get(ctx, key, svc)).To(Succeed())
			Expect(svc.Spec.Ports).To(HaveLen(2))
			Expect(svc.Spec.Ports[1].Name).To(Equal("ssh"))
			Expect(svc.Spec.Ports[1].Port).To(BeEquivalentTo(22))
			Expect(svc.Spec.Ports[1].TargetPort).To(Equal(intstr.FromString("ssh")))
		})

		It("adds ssh to a Service created by an older operator", func() {
			old := &corev1.Service{
				ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: DEFAULT},
				Spec: corev1.ServiceSpec{
					Selector: labels(name),
					Ports:    []corev1.ServicePort{{Name: "http", Port: 80, TargetPort: intstr.FromString("http")}},
				},
			}
			Expect(k8sClient.Create(ctx, old)).To(Succeed())

			Expect(r.upsertGiteaSvc(ctx, gitea)).To(Succeed())
			svc := &corev1.Service{}
			Expect(k8sClient.Get(ctx, key, svc)).To(Succeed())
			Expect(svc.Spec.Ports).To(HaveLen(2))

			rv := svc.ResourceVersion
			Expect(r.upsertGiteaSvc(ctx, gitea)).To(Succeed())
			Expect(k8sClient.Get(ctx, key, svc)).To(Succeed())
			Expect(svc.ResourceVersion).To(Equal(rv), "a second reconcile should not update")
		})
	})

	Describe("external SSH LoadBalancer", func() {
		getSSH := func() *corev1.Service {
			svc := &corev1.Service{}
			Expect(k8sClient.Get(ctx, sshKey, svc)).To(Succeed())
			return svc
		}

		It("is not created unless externalSSH is set", func() {
			Expect(r.upsertSSHService(ctx, gitea)).To(Succeed())
			Expect(apierrors.IsNotFound(k8sClient.Get(ctx, sshKey, &corev1.Service{}))).To(BeTrue())
		})

		It("is created from spec.sshService", func() {
			class := "example.com/lb"
			update(func(g *hyperspikeiov1.Gitea) {
				g.Spec.ExternalSSH = true
				g.Spec.SSHService = &hyperspikeiov1.SSHServiceSpec{
					Annotations:              map[string]string{"metallb.universe.tf/loadBalancerIPs": "203.0.113.10"},
					LoadBalancerClass:        &class,
					LoadBalancerSourceRanges: []string{"198.51.100.0/24"},
					ExternalTrafficPolicy:    corev1.ServiceExternalTrafficPolicyLocal,
				}
			})
			Expect(r.upsertSSHService(ctx, gitea)).To(Succeed())

			svc := getSSH()
			Expect(svc.Spec.Type).To(Equal(corev1.ServiceTypeLoadBalancer))
			Expect(svc.Spec.Ports).To(HaveLen(1))
			Expect(svc.Spec.Ports[0].Port).To(BeEquivalentTo(22))
			Expect(svc.Spec.Selector).To(Equal(labels(name)))
			Expect(svc.Annotations).To(HaveKeyWithValue("metallb.universe.tf/loadBalancerIPs", "203.0.113.10"))
			Expect(svc.Spec.LoadBalancerClass).To(HaveValue(Equal(class)))
			Expect(svc.Spec.LoadBalancerSourceRanges).To(ConsistOf("198.51.100.0/24"))
			Expect(svc.Spec.ExternalTrafficPolicy).To(Equal(corev1.ServiceExternalTrafficPolicyLocal))
			Expect(metav1.IsControlledBy(svc, gitea)).To(BeTrue())
		})

		It("is updated in place, keeping its node port and others' annotations", func() {
			update(func(g *hyperspikeiov1.Gitea) {
				g.Spec.ExternalSSH = true
				g.Spec.SSHService = &hyperspikeiov1.SSHServiceSpec{Annotations: map[string]string{"a": "1", "b": "2"}}
			})
			Expect(r.upsertSSHService(ctx, gitea)).To(Succeed())
			svc := getSSH()
			nodePort := svc.Spec.Ports[0].NodePort
			svc.Annotations["cloud.example.com/added-by-controller"] = "x"
			Expect(k8sClient.Update(ctx, svc)).To(Succeed())

			update(func(g *hyperspikeiov1.Gitea) {
				g.Spec.SSHService.Annotations = map[string]string{"a": "changed"}
				g.Spec.SSHService.ExternalTrafficPolicy = corev1.ServiceExternalTrafficPolicyLocal
			})
			Expect(r.upsertSSHService(ctx, gitea)).To(Succeed())

			svc = getSSH()
			Expect(svc.Annotations).To(HaveKeyWithValue("a", "changed"))
			Expect(svc.Annotations).NotTo(HaveKey("b"))
			Expect(svc.Annotations).To(HaveKeyWithValue("cloud.example.com/added-by-controller", "x"))
			Expect(svc.Spec.Ports[0].NodePort).To(Equal(nodePort))
			Expect(svc.Spec.ExternalTrafficPolicy).To(Equal(corev1.ServiceExternalTrafficPolicyLocal))

			rv := svc.ResourceVersion
			Expect(r.upsertSSHService(ctx, gitea)).To(Succeed())
			Expect(getSSH().ResourceVersion).To(Equal(rv), "a second reconcile should not update")
		})

		It("is removed when externalSSH is turned off", func() {
			update(func(g *hyperspikeiov1.Gitea) { g.Spec.ExternalSSH = true })
			Expect(r.upsertSSHService(ctx, gitea)).To(Succeed())
			getSSH()

			update(func(g *hyperspikeiov1.Gitea) { g.Spec.ExternalSSH = false })
			Expect(r.upsertSSHService(ctx, gitea)).To(Succeed())
			Expect(apierrors.IsNotFound(k8sClient.Get(ctx, sshKey, &corev1.Service{}))).To(BeTrue())
		})

		It("leaves a same-named Service it doesn't own alone", func() {
			foreign := &corev1.Service{
				ObjectMeta: metav1.ObjectMeta{Name: sshKey.Name, Namespace: DEFAULT},
				Spec:       corev1.ServiceSpec{Ports: []corev1.ServicePort{{Port: 22}}},
			}
			Expect(k8sClient.Create(ctx, foreign)).To(Succeed())

			Expect(r.upsertSSHService(ctx, gitea)).To(Succeed())
			Expect(k8sClient.Get(ctx, sshKey, &corev1.Service{})).To(Succeed())
		})
	})

	Describe("SSH domain", func() {
		It("defaults to the ingress host", func() {
			gitea.Spec.Ingress.Host = "git.example.com"
			Expect(serverSvc(gitea)).To(ContainSubstring("SSH_DOMAIN=git.example.com\n"))
		})

		It("uses sshHostname when set", func() {
			gitea.Spec.Ingress.Host = "git.example.com"
			gitea.Spec.SSHHostname = "ssh.example.com"
			Expect(serverSvc(gitea)).To(ContainSubstring("SSH_DOMAIN=ssh.example.com\n"))
			gitea.Spec.TLS = true
			Expect(serverSvc(gitea)).To(ContainSubstring("SSH_DOMAIN=ssh.example.com\n"))
		})
	})

	Describe("pod template", func() {
		live := func() *appsv1.StatefulSet {
			sts := &appsv1.StatefulSet{}
			Expect(k8sClient.Get(ctx, key, sts)).To(Succeed())
			return sts
		}

		It("applies node selector, tolerations and affinity to an existing StatefulSet", func() {
			Expect(r.upsertGiteaSts(ctx, gitea, "")).To(Succeed())
			update(func(g *hyperspikeiov1.Gitea) {
				g.Spec.NodeSelector = map[string]string{"node.example.com/public-ip": "true"}
				g.Spec.Tolerations = []corev1.Toleration{{Key: "edge", Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoSchedule}}
				g.Spec.Affinity = &corev1.Affinity{NodeAffinity: &corev1.NodeAffinity{
					RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{
						NodeSelectorTerms: []corev1.NodeSelectorTerm{{MatchExpressions: []corev1.NodeSelectorRequirement{{
							Key: "topology.kubernetes.io/zone", Operator: corev1.NodeSelectorOpIn, Values: []string{"edge-a"},
						}}}},
					},
				}}
			})
			Expect(r.upsertGiteaSts(ctx, gitea, "")).To(Succeed())

			sts := live()
			pod := sts.Spec.Template.Spec
			Expect(pod.NodeSelector).To(HaveKeyWithValue("node.example.com/public-ip", "true"))
			Expect(pod.Tolerations).To(HaveLen(1))
			Expect(pod.Affinity.NodeAffinity).NotTo(BeNil())

			Expect(r.upsertGiteaSts(ctx, gitea, "")).To(Succeed())
			Expect(live().ResourceVersion).To(Equal(sts.ResourceVersion), "a second reconcile should not roll the pod")
		})

		It("clears settings removed from the spec", func() {
			update(func(g *hyperspikeiov1.Gitea) { g.Spec.NodeSelector = map[string]string{"a": "b"} })
			Expect(r.upsertGiteaSts(ctx, gitea, "")).To(Succeed())

			update(func(g *hyperspikeiov1.Gitea) { g.Spec.NodeSelector = nil })
			Expect(r.upsertGiteaSts(ctx, gitea, "")).To(Succeed())
			Expect(live().Spec.Template.Spec.NodeSelector).To(BeEmpty())
		})

		It("rolls out a new image", func() {
			Expect(r.upsertGiteaSts(ctx, gitea, "")).To(Succeed())
			update(func(g *hyperspikeiov1.Gitea) { g.Spec.Image = "gitea/gitea:1.27.0" })
			Expect(r.upsertGiteaSts(ctx, gitea, "")).To(Succeed())
			Expect(live().Spec.Template.Spec.Containers[0].Image).To(Equal("gitea/gitea:1.27.0"))
		})

		It("brings a StatefulSet from an older operator up to date once", func() {
			old := &appsv1.StatefulSet{
				ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: DEFAULT},
				Spec: appsv1.StatefulSetSpec{
					Selector: &metav1.LabelSelector{MatchLabels: labels(name)},
					VolumeClaimTemplates: []corev1.PersistentVolumeClaim{{
						ObjectMeta: metav1.ObjectMeta{Name: "data"},
						Spec: corev1.PersistentVolumeClaimSpec{
							AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
							Resources:   corev1.VolumeResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("1Gi")}},
						},
					}},
					Template: corev1.PodTemplateSpec{
						ObjectMeta: metav1.ObjectMeta{Labels: labels(name)},
						Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "gitea", Image: "gitea"}}},
					},
				},
			}
			Expect(k8sClient.Create(ctx, old)).To(Succeed())

			Expect(r.upsertGiteaSts(ctx, gitea, "")).To(Succeed())
			sts := live()
			Expect(sts.Spec.Template.Annotations).To(HaveKey(templateHashKey))
			Expect(sts.Spec.Template.Spec.Containers).To(HaveLen(2))

			Expect(r.upsertGiteaSts(ctx, gitea, "")).To(Succeed())
			Expect(live().ResourceVersion).To(Equal(sts.ResourceVersion))
		})
	})
})
