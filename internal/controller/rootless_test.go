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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"

	hyperspikeiov1 "hyperspike.io/gitea-operator/api/v1"
)

var _ = Describe("rootless", func() {
	ctx := context.Background()

	Describe("Gitea image", func() {
		DescribeTable("rootlessImage",
			func(in, want string) { Expect(rootlessImage(in)).To(Equal(want)) },
			Entry("tag", "gitea/gitea:1.27.3", "gitea/gitea:1.27.3-rootless"),
			Entry("no tag", "gitea/gitea", "gitea/gitea:latest-rootless"),
			Entry("registry with port", "registry.local:5000/gitea/gitea:1.27.3", "registry.local:5000/gitea/gitea:1.27.3-rootless"),
			Entry("registry with port, no tag", "registry.local:5000/gitea", "registry.local:5000/gitea:latest-rootless"),
			Entry("already rootless", "gitea/gitea:1.27.3-rootless", "gitea/gitea:1.27.3-rootless"),
			Entry("digest", "gitea/gitea@sha256:abc", "gitea/gitea@sha256:abc"),
		)
	})

	Describe("Gitea pod", func() {
		const name = "rootless-test"
		key := types.NamespacedName{Name: name, Namespace: DEFAULT}
		var r *GiteaReconciler
		var gitea *hyperspikeiov1.Gitea

		live := func() *appsv1.StatefulSet {
			sts := &appsv1.StatefulSet{}
			Expect(k8sClient.Get(ctx, key, sts)).To(Succeed())
			return sts
		}
		setRootless := func(on bool) {
			Expect(k8sClient.Get(ctx, key, gitea)).To(Succeed())
			gitea.Spec.Rootless = on
			Expect(k8sClient.Update(ctx, gitea)).To(Succeed())
		}

		BeforeEach(func() {
			r = &GiteaReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: events.NewFakeRecorder(20)}
			newGitea(ctx, name)
			gitea = &hyperspikeiov1.Gitea{}
			Expect(k8sClient.Get(ctx, key, gitea)).To(Succeed())
		})
		AfterEach(func() {
			cleanup(ctx, &appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: DEFAULT}})
			cleanup(ctx, &hyperspikeiov1.Gitea{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: DEFAULT}})
		})

		It("keeps the root image and pod by default", func() {
			Expect(r.upsertGiteaSts(ctx, gitea, "")).To(Succeed())
			pod := live().Spec.Template.Spec
			Expect(pod.SecurityContext.RunAsNonRoot).To(BeNil())
			Expect(pod.Containers[0].Image).To(Equal(gitea.Spec.Image))
			Expect(pod.Containers[0].SecurityContext.Capabilities.Add).To(ContainElement(corev1.Capability("SYS_CHROOT")))
		})

		It("runs every container restricted from the rootless image", func() {
			setRootless(true)
			Expect(r.upsertGiteaSts(ctx, gitea, "")).To(Succeed())
			pod := live().Spec.Template.Spec

			Expect(pod.SecurityContext.RunAsUser).To(HaveValue(BeEquivalentTo(1000)))
			Expect(pod.SecurityContext.FSGroup).To(HaveValue(BeEquivalentTo(1000)))
			Expect(pod.SecurityContext.RunAsNonRoot).To(HaveValue(BeTrue()))
			Expect(pod.SecurityContext.SeccompProfile.Type).To(Equal(corev1.SeccompProfileTypeRuntimeDefault))

			for _, c := range append(pod.InitContainers, pod.Containers...) {
				Expect(c.SecurityContext.AllowPrivilegeEscalation).To(HaveValue(BeFalse()), c.Name)
				Expect(c.SecurityContext.ReadOnlyRootFilesystem).To(HaveValue(BeTrue()), c.Name)
				Expect(c.SecurityContext.Capabilities.Drop).To(ConsistOf(corev1.Capability("ALL")), c.Name)
				Expect(c.SecurityContext.Capabilities.Add).To(BeEmpty(), c.Name)
				// anvil runs the sidecar and every init container but migrate.
				if c.Name == Gitea || c.Name == migrateContainer {
					Expect(c.Image).To(Equal(gitea.Spec.Image+"-rootless"), c.Name)
				} else {
					Expect(c.Image).To(Equal(anvilImage(gitea)), c.Name)
				}
			}
		})

		It("switches an existing instance in both directions without churn", func() {
			Expect(r.upsertGiteaSts(ctx, gitea, "")).To(Succeed())

			setRootless(true)
			Expect(r.upsertGiteaSts(ctx, gitea, "")).To(Succeed())
			sts := live()
			Expect(sts.Spec.Template.Spec.Containers[0].Image).To(HaveSuffix("-rootless"))
			Expect(r.upsertGiteaSts(ctx, gitea, "")).To(Succeed())
			Expect(live().ResourceVersion).To(Equal(sts.ResourceVersion))

			setRootless(false)
			Expect(r.upsertGiteaSts(ctx, gitea, "")).To(Succeed())
			pod := live().Spec.Template.Spec
			Expect(pod.Containers[0].Image).To(Equal(gitea.Spec.Image))
			Expect(pod.SecurityContext.RunAsNonRoot).To(BeNil())
		})
	})

	Describe("runner pod", func() {
		const url = "http://gitea.default.svc"
		runner := func(rootless, userns bool) *hyperspikeiov1.Runner {
			return &hyperspikeiov1.Runner{
				ObjectMeta: metav1.ObjectMeta{Name: "runner-rootless", Namespace: DEFAULT},
				Spec:       hyperspikeiov1.RunnerSpec{Replicas: new(int32(1)), Rootless: rootless, UserNamespaces: userns},
			}
		}
		mounts := func(c corev1.Container) map[string]string {
			m := map[string]string{}
			for _, v := range c.VolumeMounts {
				m[v.MountPath] = v.Name
			}
			return m
		}

		It("runs a pinned runner with a privileged root daemon by default", func() {
			pod := runnerStatefulSet(runner(false, false), testTarget(url)).Spec.Template.Spec
			Expect(pod.Containers).To(HaveLen(1))
			Expect(pod.Containers[0].Image).To(Equal(actRunnerImage))
			// The image's entrypoint execs act_runner, which must get SIGTERM.
			Expect(pod.Containers[0].Command).To(BeEmpty())
			// A native sidecar outlives the runner on shutdown, so the
			// jobs it waits for keep their Docker daemon.
			Expect(pod.InitContainers).To(HaveLen(1))
			d := pod.InitContainers[0]
			Expect(d.Image).To(Equal(dindImage))
			Expect(d.RestartPolicy).To(HaveValue(Equal(corev1.ContainerRestartPolicyAlways)))
			Expect(d.StartupProbe).NotTo(BeNil())
			Expect(d.SecurityContext.Privileged).To(HaveValue(BeTrue()))
			Expect(d.Env).To(ContainElement(corev1.EnvVar{Name: "DOCKER_TLS_CERTDIR", Value: "/certs"}))
		})

		It("runs a rootless daemon in the runner container", func() {
			pod := runnerStatefulSet(runner(true, false), testTarget(url)).Spec.Template.Spec
			Expect(pod.Containers).To(HaveLen(1))
			c := pod.Containers[0]
			Expect(c.Image).To(Equal(actRunnerRootlessImage))
			Expect(c.SecurityContext.Privileged).To(HaveValue(BeTrue()))
			Expect(pod.HostUsers).To(BeNil())
			Expect(pod.SecurityContext.RunAsUser).To(HaveValue(BeEquivalentTo(1000)))
			Expect(pod.SecurityContext.FSGroup).To(HaveValue(BeEquivalentTo(1000)))
			Expect(mounts(c)).To(HaveKeyWithValue("/home/rootless/.local/share", "docker-data"))
			Expect(mounts(c)).NotTo(HaveKey("/etc/subuid"))
			// s6-svscan stops only act_runner on SIGTERM, keeping dockerd
			// up for the jobs it waits for.
			Expect(c.Command[2]).To(ContainSubstring("/etc/s6/.s6-svscan/SIGTERM"))
			Expect(c.Command[2]).To(ContainSubstring("s6-svc -d /etc/s6/act_runner"))
		})

		It("drops privileged mode with user namespaces", func() {
			pod := runnerStatefulSet(runner(true, true), testTarget(url)).Spec.Template.Spec
			c := pod.Containers[0]
			Expect(pod.HostUsers).To(HaveValue(BeFalse()))
			Expect(c.SecurityContext.Privileged).To(BeNil())
			Expect(c.SecurityContext.ProcMount).To(HaveValue(Equal(corev1.UnmaskedProcMount)))
			Expect(c.SecurityContext.SeccompProfile.Type).To(Equal(corev1.SeccompProfileTypeUnconfined))
			Expect(c.SecurityContext.AppArmorProfile.Type).To(Equal(corev1.AppArmorProfileTypeUnconfined))
			Expect(c.SecurityContext.Capabilities.Drop).To(ConsistOf(corev1.Capability("ALL")))
			Expect(c.SecurityContext.Capabilities.Add).To(ConsistOf(corev1.Capability("SETUID"), corev1.Capability("SETGID")))
			Expect(mounts(c)).To(HaveKeyWithValue("/dev/net/tun", "tun"))
			Expect(mounts(c)).To(HaveKeyWithValue("/etc/subuid", "subid"))
			Expect(mounts(c)).To(HaveKeyWithValue("/etc/subgid", "subid"))
		})

		It("adds the instance CA to the runner container's trusted CAs", func() {
			for _, rootless := range []bool{false, true} {
				rn := runner(rootless, false)
				t := testTarget(url)
				t.ca = &corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{
					LocalObjectReference: corev1.LocalObjectReference{Name: runnerCAName(rn)}}}
				t.caHash = "abc"
				sts := runnerStatefulSet(rn, t)
				applyRunnerCA(t, &sts.Spec.Template)
				c := sts.Spec.Template.Spec.Containers[0]
				Expect(mounts(c)).To(HaveKeyWithValue(runnerCADir, runnerCAVol))
				Expect(c.Env).To(ContainElement(corev1.EnvVar{Name: "SSL_CERT_DIR", Value: "/etc/ssl/certs:" + runnerCADir}))
				Expect(sts.Spec.Template.Annotations).To(HaveKeyWithValue(runnerCAHash, "abc"))
			}
		})

		It("renders the same template hash every time", func() {
			a := runnerStatefulSet(runner(true, true), testTarget(url))
			b := runnerStatefulSet(runner(true, true), testTarget(url))
			Expect(setTemplateHash(&a.Spec.Template)).To(Succeed())
			Expect(setTemplateHash(&b.Spec.Template)).To(Succeed())
			Expect(a.Spec.Template.Annotations[templateHashKey]).To(Equal(b.Spec.Template.Annotations[templateHashKey]))

			c := runnerStatefulSet(runner(true, false), testTarget(url))
			Expect(setTemplateHash(&c.Spec.Template)).To(Succeed())
			Expect(c.Spec.Template.Annotations[templateHashKey]).NotTo(Equal(a.Spec.Template.Annotations[templateHashKey]))
		})
	})

	Describe("Runner reconcile", func() {
		key := types.NamespacedName{Name: "runner-rootless", Namespace: DEFAULT}
		subIDKey := types.NamespacedName{Name: key.Name + "-subid", Namespace: DEFAULT}
		var r *RunnerReconciler
		var rn *hyperspikeiov1.Runner

		set := func(rootless, userns bool) {
			Expect(k8sClient.Get(ctx, key, rn)).To(Succeed())
			rn.Spec.Rootless, rn.Spec.UserNamespaces = rootless, userns
			Expect(k8sClient.Update(ctx, rn)).To(Succeed())
		}
		live := func() *appsv1.StatefulSet {
			sts := &appsv1.StatefulSet{}
			Expect(k8sClient.Get(ctx, key, sts)).To(Succeed())
			return sts
		}

		BeforeEach(func() {
			r = &RunnerReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: events.NewFakeRecorder(20)}
			rn = &hyperspikeiov1.Runner{
				ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace},
				Spec:       hyperspikeiov1.RunnerSpec{Replicas: new(int32(1)), Org: &hyperspikeiov1.OrgRef{Name: "acme"}},
			}
			Expect(k8sClient.Create(ctx, rn)).To(Succeed())
		})
		AfterEach(func() {
			cleanup(ctx, &appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: DEFAULT}})
			cleanup(ctx, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: subIDKey.Name, Namespace: DEFAULT}})
			cleanup(ctx, &hyperspikeiov1.Runner{ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: DEFAULT}})
		})

		It("rejects userNamespaces without rootless", func() {
			Expect(k8sClient.Get(ctx, key, rn)).To(Succeed())
			rn.Spec.UserNamespaces = true
			err := k8sClient.Update(ctx, rn)
			Expect(apierrors.IsInvalid(err)).To(BeTrue(), "got %v", err)
			Expect(err.Error()).To(ContainSubstring("userNamespaces requires rootless"))
		})

		It("updates an existing runner when rootless is toggled, without churn", func() {
			Expect(r.upsertRunnerSts(ctx, rn, testTarget("http://gitea"))).To(Succeed())
			Expect(live().Spec.Template.Spec.Containers).To(HaveLen(1))
			Expect(live().Spec.Template.Spec.InitContainers).To(HaveLen(1))

			set(true, false)
			Expect(r.upsertRunnerSts(ctx, rn, testTarget("http://gitea"))).To(Succeed())
			sts := live()
			Expect(sts.Spec.Template.Spec.Containers).To(HaveLen(1))
			Expect(sts.Spec.Template.Spec.InitContainers).To(BeEmpty())
			Expect(sts.Spec.Template.Spec.Containers[0].Image).To(Equal(actRunnerRootlessImage))

			Expect(r.upsertRunnerSts(ctx, rn, testTarget("http://gitea"))).To(Succeed())
			Expect(live().ResourceVersion).To(Equal(sts.ResourceVersion))
		})

		It("still scales replicas", func() {
			Expect(r.upsertRunnerSts(ctx, rn, testTarget("http://gitea"))).To(Succeed())
			Expect(k8sClient.Get(ctx, key, rn)).To(Succeed())
			rn.Spec.Replicas = new(int32(3))
			Expect(k8sClient.Update(ctx, rn)).To(Succeed())
			Expect(r.upsertRunnerSts(ctx, rn, testTarget("http://gitea"))).To(Succeed())
			Expect(live().Spec.Replicas).To(HaveValue(BeEquivalentTo(3)))
		})

		It("manages the subordinate ID ConfigMap with user namespaces", func() {
			Expect(r.upsertRunnerSubID(ctx, rn)).To(Succeed())
			Expect(apierrors.IsNotFound(k8sClient.Get(ctx, subIDKey, &corev1.ConfigMap{}))).To(BeTrue())

			set(true, true)
			Expect(r.upsertRunnerSubID(ctx, rn)).To(Succeed())
			cm := &corev1.ConfigMap{}
			Expect(k8sClient.Get(ctx, subIDKey, cm)).To(Succeed())
			Expect(cm.Data).To(HaveKeyWithValue("subuid", "rootless:1001:64535\n"))
			Expect(cm.Data).To(HaveKeyWithValue("subgid", "rootless:1001:64535\n"))
			Expect(metav1.IsControlledBy(cm, rn)).To(BeTrue())

			set(true, false)
			Expect(r.upsertRunnerSubID(ctx, rn)).To(Succeed())
			Expect(apierrors.IsNotFound(k8sClient.Get(ctx, subIDKey, &corev1.ConfigMap{}))).To(BeTrue())
		})
	})
})
