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
	g "code.gitea.io/sdk/gitea"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/yaml"

	hyperspikeiov1 "hyperspike.io/gitea-operator/api/v1"
)

var _ = Describe("Runner config", func() {
	runner := func(spec hyperspikeiov1.RunnerSpec) *hyperspikeiov1.Runner {
		return &hyperspikeiov1.Runner{ObjectMeta: metav1.ObjectMeta{Name: "ci", Namespace: DEFAULT}, Spec: spec}
	}
	render := func(r *hyperspikeiov1.Runner) *corev1.PodTemplateSpec {
		GinkgoHelper()
		sts := runnerStatefulSet(r, testTarget("https://git.example"))
		Expect(applyRunnerConfig(r, &sts.Spec.Template, false)).To(Succeed())
		return &sts.Spec.Template
	}
	parse := func(r *hyperspikeiov1.Runner) map[string]any {
		GinkgoHelper()
		cfg, err := runnerConfigYAML(r, false)
		Expect(err).NotTo(HaveOccurred())
		out := map[string]any{}
		Expect(yaml.Unmarshal([]byte(cfg), &out)).To(Succeed())
		return out
	}

	It("always writes a config, so stopping runners let their jobs finish", func() {
		r := runner(hyperspikeiov1.RunnerSpec{})
		Expect(parse(r)).To(HaveKeyWithValue("runner", SatisfyAll(
			HaveKeyWithValue("shutdown_timeout", "1h0m0s"),
			Not(HaveKey("labels")),
		)))
		tmpl := render(r)
		Expect(tmpl.Annotations).To(HaveKey(runnerConfigHash))
		Expect(tmpl.Spec.Containers[0].Env).To(ContainElement(HaveField("Name", "CONFIG_FILE")))
		Expect(tmpl.Spec.TerminationGracePeriodSeconds).To(HaveValue(BeEquivalentTo(61 * 60)))
	})

	It("takes the shutdown timeout from config, 0 cancelling jobs at once", func() {
		r := runner(hyperspikeiov1.RunnerSpec{Config: &hyperspikeiov1.RunnerConfig{ShutdownTimeoutMinutes: new(int32(0))}})
		Expect(parse(r)).To(HaveKeyWithValue("runner", HaveKeyWithValue("shutdown_timeout", "0s")))
		Expect(render(r).Spec.TerminationGracePeriodSeconds).To(HaveValue(BeEquivalentTo(60)))

		r.Spec.Config.ShutdownTimeoutMinutes = new(int32(180))
		Expect(parse(r)).To(HaveKeyWithValue("runner", HaveKeyWithValue("shutdown_timeout", "3h0m0s")))
		Expect(render(r).Spec.TerminationGracePeriodSeconds).To(HaveValue(BeEquivalentTo(181 * 60)))
	})

	It("renders labels and settings into act_runner's config.yaml", func() {
		out := parse(runner(hyperspikeiov1.RunnerSpec{
			Labels: []string{"ubuntu-latest:docker://node:20-bookworm"},
			Config: &hyperspikeiov1.RunnerConfig{
				Capacity:       new(int32(4)),
				TimeoutMinutes: new(int32(90)),
				Network:        "host",
				Cache:          &hyperspikeiov1.RunnerCacheConfig{Enabled: new(false)},
			},
		}))
		Expect(out).To(HaveKeyWithValue("runner", SatisfyAll(
			HaveKeyWithValue("labels", ConsistOf("ubuntu-latest:docker://node:20-bookworm")),
			HaveKeyWithValue("capacity", BeNumerically("==", 4)),
			HaveKeyWithValue("timeout", "1h30m0s"),
		)))
		Expect(out).To(HaveKeyWithValue("cache", HaveKeyWithValue("enabled", false)))
		Expect(out).To(HaveKeyWithValue("container", HaveKeyWithValue("network", "host")))
	})

	It("escapes ${ so gitea-runner doesn't expand it from its environment", func() {
		out := parse(runner(hyperspikeiov1.RunnerSpec{
			Labels: []string{"x:docker://img:${TAG}", "y:docker://img:$${TAG}"},
			Config: &hyperspikeiov1.RunnerConfig{Cache: &hyperspikeiov1.RunnerCacheConfig{
				Dir: "/c/$HOME", Host: "${X:-d}${{", // gitea-runner leaves these as written
			}},
		}))
		Expect(out).To(HaveKeyWithValue("runner", HaveKeyWithValue("labels",
			ConsistOf("x:docker://img:$${TAG}", "y:docker://img:$$${TAG}"))))
		Expect(out).To(HaveKeyWithValue("cache", SatisfyAll(
			HaveKeyWithValue("dir", "/c/$HOME"),
			HaveKeyWithValue("host", "${X:-d}${{"),
		)))
	})

	It("leaves settings that aren't set to act_runner's defaults", func() {
		out := parse(runner(hyperspikeiov1.RunnerSpec{Labels: []string{"linux:host"}}))
		Expect(out).To(HaveKeyWithValue("runner", Not(HaveKey("capacity"))))
		Expect(out).NotTo(HaveKey("cache"))
		Expect(out).NotTo(HaveKey("container"))
	})

	It("mounts the config, points act_runner at it, and rolls the pods when it changes", func() {
		r := runner(hyperspikeiov1.RunnerSpec{Labels: []string{"a:host"}})
		tmpl := render(r)
		c := tmpl.Spec.Containers[0]
		Expect(c.Env).To(ContainElement(corev1.EnvVar{Name: "CONFIG_FILE", Value: "/config/config.yaml"}))
		Expect(c.VolumeMounts).To(ContainElement(HaveField("MountPath", runnerConfigDir)))
		Expect(tmpl.Spec.Volumes).To(ContainElement(HaveField("ConfigMap.Name", "ci-config")))

		before := tmpl.Annotations[runnerConfigHash]
		Expect(before).NotTo(BeEmpty())
		r.Spec.Labels = []string{"b:host"}
		Expect(render(r).Annotations[runnerConfigHash]).NotTo(Equal(before))
	})

	It("sets resources on the runner and the Docker daemon sidecar", func() {
		cpu := corev1.ResourceRequirements{Limits: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("2")}}
		mem := corev1.ResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("1Gi")}}
		tmpl := render(runner(hyperspikeiov1.RunnerSpec{Resources: &cpu, DaemonResources: &mem}))
		Expect(tmpl.Spec.Containers).To(ContainElement(
			SatisfyAll(HaveField("Name", "runner"), HaveField("Resources", cpu))))
		Expect(tmpl.Spec.InitContainers).To(ContainElement(
			SatisfyAll(HaveField("Name", "daemon"), HaveField("Resources", mem))))

		rootless := render(runner(hyperspikeiov1.RunnerSpec{Rootless: true, Resources: &cpu, DaemonResources: &mem}))
		Expect(rootless.Spec.Containers).To(HaveLen(1))
		Expect(rootless.Spec.Containers[0].Resources).To(Equal(cpu))
	})
})

var _ = Describe("Repo settings helpers", func() {
	It("makes a non-empty spec authoritative, and otherwise removes only what the operator added", func() {
		Expect(authoritative([]string{"a"}, []string{"b", "c"}, nil)).To(Equal([]string{"a"}))
		Expect(authoritative(nil, []string{"a", "b", "c"}, []string{"b"})).To(Equal([]string{"a", "c"}))
	})

	It("compares SSH keys without their options or comment", func() {
		Expect(sshKeyBody("ssh-ed25519 AAAA alice@laptop")).To(Equal("ssh-ed25519 AAAA"))
		Expect(sshKeyBody(`no-pty ssh-rsa BBBB`)).To(Equal("ssh-rsa BBBB"))
	})

	It("normalises label colours as the forge returns them", func() {
		Expect(labelColor("#EE0701")).To(Equal("ee0701"))
		Expect(labelColor("ee0701")).To(Equal("ee0701"))
	})

	It("replaces a webhook only when the secret it was written with changed", func() {
		w := &webhook{Webhook: hyperspikeiov1.Webhook{URL: "https://ci.example/hook"}, secretSource: "hook/secret:uid@2"}
		Expect(secretChanged(w.applied(), "hook/secret:uid@2")).To(BeFalse())
		Expect(secretChanged(w.applied(), "hook/secret:uid@3")).To(BeTrue())
		Expect(secretChanged("", "")).To(BeFalse())
		Expect(secretChanged("", "hook/secret:uid@2")).To(BeTrue())
	})

	It("matches a forge branch protection to the spec, treating null lists as empty", func() {
		spec := &hyperspikeiov1.BranchProtection{Rule: "main", RequiredApprovals: 1, EnableStatusCheck: true,
			StatusCheckContexts: []string{"ci/build"}}
		s := &repoSettings{}
		forge := protectionFromSpec(spec)
		Expect(s.protectionMatches(forge, spec)).To(BeTrue())
		forge.RequiredApprovals = 2
		Expect(s.protectionMatches(forge, spec)).To(BeFalse())
	})

	It("matches the push allowlist as the forge stores it", func() {
		const bob = "bob"
		org := &repoSettings{}
		user := &repoSettings{ownerIsUser: true}

		// Without enablePush the forge keeps no allowlist.
		spec := &hyperspikeiov1.BranchProtection{Rule: "main", PushAllowlistUsers: []string{bob}}
		Expect(org.protectionMatches(protectionFromSpec(spec), spec)).To(BeTrue())

		// Usernames come back in the forge's case.
		spec = &hyperspikeiov1.BranchProtection{Rule: "main", EnablePush: true, PushAllowlistUsers: []string{"Carol"}}
		forge := protectionFromSpec(spec)
		forge.EnablePushWhitelist, forge.PushWhitelistUsernames = true, []string{"carol"}
		Expect(org.protectionMatches(forge, spec)).To(BeTrue())

		// A user's repository has no teams to allow.
		spec = &hyperspikeiov1.BranchProtection{Rule: "main", EnablePush: true,
			PushAllowlistUsers: []string{bob}, PushAllowlistTeams: []string{"ops"}}
		forge = protectionFromSpec(spec)
		forge.EnablePushWhitelist, forge.PushWhitelistUsernames = true, []string{bob}
		Expect(user.protectionMatches(forge, spec)).To(BeTrue())
		Expect(org.protectionMatches(forge, spec)).To(BeFalse())
	})

	It("compares collaborator names ignoring case", func() {
		Expect(authoritative(nil, []string{"dave", "erin"}, []string{"Dave"})).To(Equal([]string{"erin"}))
	})
})

var _ = Describe("Token secrets", func() {
	It("finds tokens that would share a Secret, defaults included", func() {
		u := &hyperspikeiov1.User{ObjectMeta: metav1.ObjectMeta{Name: "ci"}}
		u.Spec.Tokens = []hyperspikeiov1.AccessToken{
			{Name: "a", SecretName: "shared"},
			{Name: "b", SecretName: "shared"},
			{Name: "c", SecretName: "ci-d-token"},
			{Name: "d"},
			{Name: "e"},
		}
		Expect(duplicateTokenSecrets(u)).To(Equal(map[string]bool{"shared": true, "ci-d-token": true}))
	})
})

var _ = Describe("Runner config rollout", func() {
	It("waits for every pod to run the current template", func() {
		sts := &appsv1.StatefulSet{}
		sts.Generation = 2
		sts.Spec.Replicas = new(int32(2))
		sts.Status = appsv1.StatefulSetStatus{ObservedGeneration: 2, CurrentRevision: "a", UpdateRevision: "b", UpdatedReplicas: 1}
		Expect(statefulSetRolledOut(sts)).To(BeFalse())
		sts.Status.CurrentRevision, sts.Status.UpdatedReplicas = "b", 2
		Expect(statefulSetRolledOut(sts)).To(BeTrue())
		sts.Generation = 3
		Expect(statefulSetRolledOut(sts)).To(BeFalse())
	})
})

// protectionFromSpec is the forge's view of a rule created from spec.
func protectionFromSpec(b *hyperspikeiov1.BranchProtection) *g.BranchProtection {
	return &g.BranchProtection{
		RuleName: b.Rule, EnablePush: b.EnablePush, RequiredApprovals: b.RequiredApprovals,
		EnableStatusCheck: b.EnableStatusCheck, StatusCheckContexts: b.StatusCheckContexts,
		DismissStaleApprovals: b.DismissStaleApprovals, BlockOnRejectedReviews: b.BlockOnRejectedReviews,
	}
}
