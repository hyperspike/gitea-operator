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
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	autoscalingv1 "k8s.io/api/autoscaling/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	"sigs.k8s.io/controller-runtime/pkg/client"

	hyperspikeiov1 "hyperspike.io/forge-operator/api/v1"
	hclient "hyperspike.io/forge-operator/internal/client"
)

// sign signs the job event body the tests deliver.
func sign(secret string) string {
	const body = `{"action":"queued","workflow_job":{"id":1}}`
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(body))
	return hex.EncodeToString(mac.Sum(nil))
}

var _ = Describe("Runner webhook", func() {
	ctx := context.Background()
	key := types.NamespacedName{Name: "hooked", Namespace: DEFAULT}
	const body = `{"action":"queued","workflow_job":{"id":1}}`

	It("scales Persistent runners through the scale subresource", func() {
		runner := &hyperspikeiov1.Runner{ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace},
			Spec: hyperspikeiov1.RunnerSpec{Org: &hyperspikeiov1.OrgRef{Name: testOrgName}}}
		Expect(k8sClient.Create(ctx, runner)).To(Succeed())
		DeferCleanup(func() { cleanup(ctx, runner) })
		scale := &autoscalingv1.Scale{}
		Expect(k8sClient.SubResource("scale").Get(ctx, runner, scale)).To(Succeed())
		Expect(scale.Spec.Replicas).To(BeEquivalentTo(1))
		scale.Spec.Replicas = 3
		Expect(k8sClient.SubResource("scale").Update(ctx, runner, client.WithSubResourceBody(scale))).To(Succeed())
		Expect(k8sClient.Get(ctx, key, runner)).To(Succeed())
		Expect(runner.Spec.Replicas).To(HaveValue(BeEquivalentTo(3)))

		runner.Status.Replicas = 2
		runner.Status.Selector = metav1.FormatLabelSelector(&metav1.LabelSelector{MatchLabels: labels(key.Name)})
		Expect(k8sClient.Status().Update(ctx, runner)).To(Succeed())
		Expect(k8sClient.SubResource("scale").Get(ctx, runner, scale)).To(Succeed())
		Expect(scale.Status.Replicas).To(BeEquivalentTo(2))
		Expect(scale.Status.Selector).To(ContainSubstring("app.kubernetes.io/instance=" + key.Name))
	})

	It("checks the forge's signature", func() {
		Expect(validSignature([]byte("s3cret"), []byte(body), sign("s3cret"))).To(BeTrue())
		Expect(validSignature([]byte("s3cret"), []byte(body), sign("other"))).To(BeFalse())
		Expect(validSignature([]byte("s3cret"), []byte(body), "zz")).To(BeFalse())
		Expect(validSignature(nil, []byte(body), sign(""))).To(BeFalse())
	})

	It("finds the host forges must be allowed to deliver to", func() {
		for url, host := range map[string]string{
			"http://forge-operator-runner-webhook.forge-operator-system.svc:9444": "forge-operator-runner-webhook.forge-operator-system.svc",
			"https://hooks.example.com/ops":                                       "hooks.example.com",
		} {
			Expect(WebhookHost(url)).To(Equal(host))
		}
		_, err := WebhookHost("hooks.example.com")
		Expect(err).To(HaveOccurred())
	})

	It("stamps the Runner on a signed job event, and ignores the rest", func() {
		runner := &hyperspikeiov1.Runner{ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace},
			Spec: hyperspikeiov1.RunnerSpec{Org: &hyperspikeiov1.OrgRef{Name: testOrgName}}}
		Expect(k8sClient.Create(ctx, runner)).To(Succeed())
		secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: runnerWebhookSecretName(runner), Namespace: DEFAULT},
			Data: map[string][]byte{runnerWebhookSecretKey: []byte("s3cret")}}
		Expect(k8sClient.Create(ctx, secret)).To(Succeed())
		DeferCleanup(func() {
			cleanup(ctx, runner)
			cleanup(ctx, secret)
		})
		srv := &RunnerWebhookServer{Client: k8sClient, Reader: k8sClient}
		deliver := func(path, event, signature string) int {
			req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
			req.Header.Set("X-Gitea-Event", event)
			req.Header.Set("X-Gitea-Signature", signature)
			rec := httptest.NewRecorder()
			srv.ServeHTTP(rec, req)
			return rec.Code
		}
		path := runnerWebhookPath + DEFAULT + "/" + key.Name
		Expect(deliver(path, "workflow_job", sign("wrong"))).To(Equal(http.StatusUnauthorized))
		Expect(deliver(runnerWebhookPath+DEFAULT+"/nope", "workflow_job", sign("s3cret"))).To(Equal(http.StatusNotFound))
		Expect(deliver(path, "push", sign("s3cret"))).To(Equal(http.StatusNoContent))
		Expect(k8sClient.Get(ctx, key, runner)).To(Succeed())
		Expect(runner.Annotations).NotTo(HaveKey(runnerJobQueuedAnnotation))

		for _, event := range []string{"workflow_job", "workflow_job_waiting"} {
			Expect(deliver(path, event, sign("s3cret"))).To(Equal(http.StatusAccepted))
		}
		Expect(k8sClient.Get(ctx, key, runner)).To(Succeed())
		stamped, err := time.Parse(time.RFC3339Nano, runner.Annotations[runnerJobQueuedAnnotation])
		Expect(err).NotTo(HaveOccurred())
		Expect(stamped).To(BeTemporally("~", time.Now(), time.Minute))
	})

	It("creates the org webhook for an Ephemeral org Runner, and removes it", func() {
		forge := newFakeForge("17.0.2+gitea-1.22.0")
		defer forge.Close()
		tokenRef := corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: "hook-forge-token"}, Key: runnerTokenKey}
		token := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: tokenRef.Name, Namespace: DEFAULT},
			Data: map[string][]byte{runnerTokenKey: []byte("admin")}}
		Expect(k8sClient.Create(ctx, token)).To(Succeed())
		runner := &hyperspikeiov1.Runner{ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace},
			Spec: hyperspikeiov1.RunnerSpec{Mode: hyperspikeiov1.RunnerModeEphemeral, Labels: []string{"x:host"},
				Org: &hyperspikeiov1.OrgRef{Name: testOrgName}}}
		Expect(k8sClient.Create(ctx, runner)).To(Succeed())
		DeferCleanup(func() {
			cleanup(ctx, runner)
			cleanup(ctx, token)
			cleanup(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: runnerWebhookSecretName(runner), Namespace: DEFAULT}})
		})
		h, _, err := hclient.Build(ctx, k8sClient, &hyperspikeiov1.InstanceType{Connection: &hyperspikeiov1.GiteaConnection{
			URL: forge.URL, TokenSecretRef: tokenRef}}, DEFAULT)
		Expect(err).NotTo(HaveOccurred())
		m := &managedRunner{h: h, scope: runnerScope{org: testOrgName}}
		r := &RunnerReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: events.NewFakeRecorder(20),
			WebhookURL: "http://ops.example:9444/"}

		Expect(r.syncRunnerWebhook(ctx, runner, m, forgeInfo{forgejo: true})).To(Succeed())
		Expect(runner.Status.WebhookID).To(BeEquivalentTo(500))
		secret := &corev1.Secret{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: runnerWebhookSecretName(runner), Namespace: DEFAULT}, secret)).To(Succeed())
		forge.get(func(f *fakeForge) {
			Expect(f.hooks).To(HaveLen(1))
			Expect(f.hooks[0]).To(HaveKeyWithValue("type", "forgejo"))
			Expect(f.hooks[0]).To(HaveKeyWithValue("events", ConsistOf("workflow_job_waiting")))
			Expect(f.hooks[0]).To(HaveKeyWithValue("config", SatisfyAll(
				HaveKeyWithValue("url", "http://ops.example:9444/runners/"+DEFAULT+"/"+key.Name),
				HaveKeyWithValue("secret", string(secret.Data[runnerWebhookSecretKey])))))
		})
		// Recorded: not created again.
		Expect(r.syncRunnerWebhook(ctx, runner, m, forgeInfo{forgejo: true})).To(Succeed())
		forge.get(func(f *fakeForge) { Expect(f.hooks).To(HaveLen(1)) })

		// Without the webhook server, it goes, with its secret.
		r.WebhookURL = ""
		Expect(r.syncRunnerWebhook(ctx, runner, m, forgeInfo{forgejo: true})).To(Succeed())
		Expect(runner.Status.WebhookID).To(BeZero())
		forge.get(func(f *fakeForge) { Expect(f.deleted).To(ContainElement("500")) })
		err = k8sClient.Get(ctx, types.NamespacedName{Name: runnerWebhookSecretName(runner), Namespace: DEFAULT}, &corev1.Secret{})
		Expect(apierrors.IsNotFound(err)).To(BeTrue())
	})
})

var _ = Describe("Runner Kubernetes backend", func() {
	ctx := context.Background()
	key := types.NamespacedName{Name: "k8s-jobs", Namespace: DEFAULT}
	const k8sLabel = "ubuntu-latest:kubernetes://docker.gitea.com/runner-images:ubuntu-latest"

	It("validates its labels and refuses rootless", func() {
		for _, c := range []struct {
			spec hyperspikeiov1.RunnerSpec
			msg  string
		}{
			{hyperspikeiov1.RunnerSpec{Labels: []string{"ubuntu:docker://node:20"}}, "name:kubernetes://image"},
			{hyperspikeiov1.RunnerSpec{}, "name:kubernetes://image"},
			{hyperspikeiov1.RunnerSpec{Labels: []string{k8sLabel}, Rootless: true}, "runs no Docker daemon"},
		} {
			c.spec.Backend = hyperspikeiov1.RunnerBackendKubernetes
			c.spec.Org = &hyperspikeiov1.OrgRef{Name: testOrgName}
			err := k8sClient.Create(ctx, &hyperspikeiov1.Runner{
				ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace}, Spec: c.spec})
			Expect(err).To(MatchError(ContainSubstring(c.msg)))
		}
	})

	It("runs an unprivileged runner alone, and grants it job pods in its namespace", func() {
		runner := &hyperspikeiov1.Runner{ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace},
			Spec: hyperspikeiov1.RunnerSpec{Org: &hyperspikeiov1.OrgRef{Name: testOrgName},
				Backend: hyperspikeiov1.RunnerBackendKubernetes, Labels: []string{k8sLabel, "tools:host"}}}
		Expect(k8sClient.Create(ctx, runner)).To(Succeed())
		DeferCleanup(func() { cleanup(ctx, runner) })

		pod := runnerStatefulSet(runner, testTarget("https://git.example")).Spec.Template.Spec
		Expect(pod.InitContainers).To(BeEmpty())
		Expect(pod.Containers).To(HaveLen(1))
		c := pod.Containers[0]
		Expect(c.Image).To(Equal(runnerImage))
		Expect(c.SecurityContext.Privileged).To(BeNil())
		Expect(c.SecurityContext.AllowPrivilegeEscalation).To(HaveValue(BeFalse()))
		Expect(pod.SecurityContext.RunAsNonRoot).To(HaveValue(BeTrue()))
		Expect(pod.AutomountServiceAccountToken).To(HaveValue(BeTrue()))
		Expect(c.Env).To(ContainElement(corev1.EnvVar{Name: "HOME", Value: "/data"}))
		Expect(c.Env).NotTo(ContainElement(HaveField("Name", "DOCKER_HOST")))

		r := &RunnerReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: events.NewFakeRecorder(20)}
		Expect(r.upsertRunnerJobRBAC(ctx, runner)).To(Succeed())
		role := &rbacv1.Role{}
		jobs := types.NamespacedName{Name: runnerJobsName(runner), Namespace: DEFAULT}
		Expect(k8sClient.Get(ctx, jobs, role)).To(Succeed())
		Expect(role.Rules).To(Equal(runnerJobRules()))
		binding := &rbacv1.RoleBinding{}
		Expect(k8sClient.Get(ctx, jobs, binding)).To(Succeed())
		Expect(binding.Subjects).To(ConsistOf(rbacv1.Subject{Kind: "ServiceAccount", Name: key.Name, Namespace: DEFAULT}))

		// Back to Docker: the grant goes (there is no StatefulSet to roll).
		runner.Spec.Backend = hyperspikeiov1.RunnerBackendDocker
		Expect(r.upsertRunnerJobRBAC(ctx, runner)).To(Succeed())
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, jobs, &rbacv1.Role{}))).To(BeTrue())
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, jobs, &rbacv1.RoleBinding{}))).To(BeTrue())
	})
})
