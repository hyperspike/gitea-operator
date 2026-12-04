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
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	hyperspikeiov1 "hyperspike.io/gitea-operator/api/v1"
	hclient "hyperspike.io/gitea-operator/internal/client"
)

// testLabel is the runs-on label of the jobs in these tests.
const testLabel = "linux"

// forgeJob is a job in a fake forge's queue: Gitea's shape, or with handle
// Forgejo's.
func forgeJob(id int, handle string, labels ...string) map[string]any {
	if handle == "" {
		return map[string]any{"id": id, "labels": labels}
	}
	return map[string]any{"id": id, "handle": handle, "runs_on": labels, "task_id": 0, "status": "waiting"}
}

var _ = Describe("Runner job queue", func() {
	It("gives each queued job to the matching Runner with the fewest labels", func() {
		jobs := []queuedJob{
			{id: 1, labels: []string{testLabel}},
			{id: 2, labels: []string{testLabel, "GPU"}},
			{id: 3, labels: []string{"windows"}},
			{id: 4, labels: []string{testLabel}},
		}
		assigned, unmatched := assignJobs(jobs, []jobCandidate{
			{key: "ci/gpu", labels: []string{testLabel, "gpu"}},
			{key: "ci/b-small", labels: []string{testLabel}},
			{key: "ci/a-small", labels: []string{testLabel}},
		})
		Expect(unmatched).To(Equal(1))
		ids := func(js []queuedJob) []int64 {
			out := make([]int64, 0, len(js))
			for _, j := range js {
				out = append(out, j.id)
			}
			return out
		}
		// Ties go to the first by key; labels match ignoring case.
		Expect(ids(assigned["ci/a-small"])).To(Equal([]int64{1, 4}))
		Expect(ids(assigned["ci/gpu"])).To(Equal([]int64{2}))
		Expect(assigned).NotTo(HaveKey("ci/b-small"))
	})

	It("reads the forge and its version", func() {
		for v, want := range map[string][3]int{"1.27.3": {1, 27, 3}, "v1.24.0": {1, 24, 0}, "28.4.0": {28, 4, 0},
			"17.0.2+gitea-1.22.0": {17, 0, 2}, "1.26.0-rc1": {1, 26, 0}, "29": {29, 0, 0}} {
			major, minor, patch := versionParts(v)
			Expect([3]int{major, minor, patch}).To(Equal(want), v)
		}
	})

	It("claims only the registrations of its own pods", func() {
		runner := &hyperspikeiov1.Runner{ObjectMeta: metav1.ObjectMeta{Name: "build", Namespace: "ci"}}
		name := ephemeralPodName(runner)
		Expect(ephemeralRegistration(runner, ephemeralRegistrationName(name, "ci"))).To(BeTrue(), name)
		for _, other := range []string{
			"build-e-bcdfg.other",  // another namespace
			"build-e-0.ci",         // the StatefulSet of a Runner named build-e
			"build-e-x-e-bcdfg.ci", // the pods of a Runner named build-e-x
			"build-e-bcdfgh.ci",
			"build-0.ci",
		} {
			Expect(ephemeralRegistration(runner, other)).To(BeFalse(), other)
		}
	})

	It("groups Runners sharing a queue without asking the forge", func() {
		r := func(spec hyperspikeiov1.RunnerSpec) *hyperspikeiov1.Runner {
			return &hyperspikeiov1.Runner{ObjectMeta: metav1.ObjectMeta{Name: "x", Namespace: "ci"}, Spec: spec}
		}
		Expect(runnerGroup(r(hyperspikeiov1.RunnerSpec{Org: &hyperspikeiov1.OrgRef{Name: testOrgName}}))).To(Equal("org/ci/acme"))
		Expect(runnerGroup(r(hyperspikeiov1.RunnerSpec{Org: &hyperspikeiov1.OrgRef{Name: testOrgName, Namespace: "git-ns"}}))).
			To(Equal("org/git-ns/acme"))
		Expect(runnerGroup(r(hyperspikeiov1.RunnerSpec{Instance: &hyperspikeiov1.InstanceType{Name: "git-a"}}))).
			To(Equal("instance/ci/git-a"))
	})
})

// fakeForge is a forge's Actions API for Ephemeral Runners: its queue, the
// runners it has registered, and the runners Forgejo creates over REST.
type fakeForge struct {
	*httptest.Server
	mu       sync.Mutex
	version  string
	queued   []map[string]any
	running  []map[string]any
	runners  []forgeRunner
	hooks    []map[string]any
	created  []string
	deleted  []string
	requests []string
	// pageSize caps a page of Gitea's lists, as MAX_RESPONSE_ITEMS does.
	pageSize int
}

func newFakeForge(version string) *fakeForge {
	f := &fakeForge{version: version}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.requests = append(f.requests, r.Method+" "+r.URL.RequestURI())
		forgejo := strings.Contains(f.version, "+gitea-")
		w.Header().Set("Content-Type", "application/json")
		write := func(status int, body any) {
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(body)
		}
		page := func(all []map[string]any) []map[string]any {
			if f.pageSize == 0 {
				return all
			}
			n, _ := strconv.Atoi(r.URL.Query().Get("page"))
			start := min(max(n-1, 0)*f.pageSize, len(all))
			return all[start:min(start+f.pageSize, len(all))]
		}
		p := r.URL.Path
		switch {
		case p == "/api/v1/version":
			write(http.StatusOK, map[string]string{"version": f.version})
		case r.Method == http.MethodPost && strings.HasSuffix(p, "/registration-token"):
			write(http.StatusOK, map[string]string{runnerTokenKey: "reg-token"})
		case !forgejo && strings.HasSuffix(p, "/actions/jobs"):
			jobs := f.queued
			if r.URL.Query().Get("status") == "in_progress" {
				jobs = f.running
			}
			write(http.StatusOK, map[string]any{"jobs": page(jobs), "total_count": len(jobs)})
		case forgejo && strings.HasSuffix(p, "/actions/runners/jobs"):
			write(http.StatusOK, append(append([]map[string]any{}, f.queued...), f.running...))
		case r.Method == http.MethodGet && strings.HasSuffix(p, "/actions/runners"):
			if forgejo {
				write(http.StatusOK, f.runners)
				return
			}
			write(http.StatusOK, map[string]any{"runners": f.runners, "total_count": len(f.runners)})
		case r.Method == http.MethodPost && strings.HasSuffix(p, "/actions/runners"):
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			name, _ := body["name"].(string)
			f.created = append(f.created, name)
			write(http.StatusCreated, map[string]any{"id": 100 + len(f.created), "uuid": "uuid-" + name, runnerTokenKey: "tok-" + name})
		case strings.HasSuffix(p, "/hooks") && r.Method == http.MethodGet:
			write(http.StatusOK, f.hooks)
		case strings.HasSuffix(p, "/hooks") && r.Method == http.MethodPost:
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			body["id"] = 500 + len(f.hooks)
			f.hooks = append(f.hooks, body)
			write(http.StatusCreated, body)
		case r.Method == http.MethodDelete:
			f.deleted = append(f.deleted, p[strings.LastIndex(p, "/")+1:])
			w.WriteHeader(http.StatusNoContent)
		default:
			write(http.StatusNotFound, map[string]string{"error": "not found"})
		}
	}))
	return f
}

func (f *fakeForge) set(fn func(f *fakeForge)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f)
	// A new queue must be read, not the cached one.
	queueCacheMu.Lock()
	clear(queueCache)
	queueCacheMu.Unlock()
}

func (f *fakeForge) get(fn func(f *fakeForge)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f)
}

var _ = Describe("Ephemeral Runner", func() {
	ctx := context.Background()
	key := types.NamespacedName{Name: "eph", Namespace: DEFAULT}
	const tokenSecret = "eph-forge-token"
	var forge *fakeForge

	reconciler := func() *RunnerReconciler {
		return &RunnerReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: events.NewFakeRecorder(100)}
	}
	newRunner := func(mutate func(*hyperspikeiov1.RunnerSpec)) *hyperspikeiov1.Runner {
		spec := hyperspikeiov1.RunnerSpec{
			Mode:   hyperspikeiov1.RunnerModeEphemeral,
			Labels: []string{testLabel + ":docker://node:20"},
			Instance: &hyperspikeiov1.InstanceType{Connection: &hyperspikeiov1.GiteaConnection{
				URL: forge.URL,
				TokenSecretRef: corev1.SecretKeySelector{
					LocalObjectReference: corev1.LocalObjectReference{Name: tokenSecret}, Key: runnerTokenKey},
			}},
		}
		if mutate != nil {
			mutate(&spec)
		}
		return &hyperspikeiov1.Runner{ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace}, Spec: spec}
	}
	pods := func() []corev1.Pod {
		GinkgoHelper()
		list := &corev1.PodList{}
		Expect(k8sClient.List(ctx, list, client.InNamespace(DEFAULT), client.MatchingLabels{runnerModeLabel: runnerModeValue})).To(Succeed())
		var live []corev1.Pod
		for _, p := range list.Items {
			if p.DeletionTimestamp.IsZero() {
				live = append(live, p)
			}
		}
		return live
	}
	reconcileOnce := func() (reconcile.Result, *hyperspikeiov1.Runner) {
		GinkgoHelper()
		res, err := reconciler().Reconcile(ctx, reconcile.Request{NamespacedName: key})
		Expect(err).NotTo(HaveOccurred())
		runner := &hyperspikeiov1.Runner{}
		Expect(k8sClient.Get(ctx, key, runner)).To(Succeed())
		return res, runner
	}

	BeforeEach(func() {
		Expect(k8sClient.Create(ctx, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: tokenSecret, Namespace: DEFAULT},
			Data:       map[string][]byte{runnerTokenKey: []byte("admin")},
		})).To(Succeed())
	})
	AfterEach(func() {
		runner := &hyperspikeiov1.Runner{}
		if k8sClient.Get(ctx, key, runner) == nil {
			runner.Finalizers = nil
			Expect(client.IgnoreNotFound(k8sClient.Update(ctx, runner))).To(Succeed())
		}
		cleanup(ctx, &hyperspikeiov1.Runner{ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace}})
		cleanup(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: tokenSecret, Namespace: DEFAULT}})
		cleanup(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: DEFAULT}})
		Expect(k8sClient.DeleteAllOf(ctx, &corev1.Pod{}, client.InNamespace(DEFAULT),
			client.MatchingLabels{runnerModeLabel: runnerModeValue}, client.GracePeriodSeconds(0))).To(Succeed())
		Expect(k8sClient.DeleteAllOf(ctx, &corev1.Secret{}, client.InNamespace(DEFAULT),
			client.MatchingLabels{"app.kubernetes.io/instance": key.Name})).To(Succeed())
		forge.Close()
		queueCacheMu.Lock()
		clear(queueCache)
		queueCacheMu.Unlock()
	})

	It("rejects remote, unlabelled and autoscaling-without-Ephemeral specs", func() {
		forge = newFakeForge("1.27.3")
		remote := &hyperspikeiov1.RunnerRemote{URL: "https://git.example.com", RegistrationTokenSecretRef: corev1.SecretKeySelector{
			LocalObjectReference: corev1.LocalObjectReference{Name: "t"}, Key: runnerTokenKey}}
		for _, c := range []struct {
			mutate func(*hyperspikeiov1.RunnerSpec)
			msg    string
		}{
			{func(s *hyperspikeiov1.RunnerSpec) { s.Instance, s.Remote = nil, remote }, "need the forge's API"},
			{func(s *hyperspikeiov1.RunnerSpec) { s.Labels = nil }, "need labels"},
			{func(s *hyperspikeiov1.RunnerSpec) {
				s.Mode = hyperspikeiov1.RunnerModePersistent
				s.Autoscaling = &hyperspikeiov1.RunnerAutoscaling{}
			}, "autoscaling needs mode Ephemeral"},
		} {
			mutate, msg := c.mutate, c.msg
			Expect(k8sClient.Create(ctx, newRunner(mutate))).To(MatchError(ContainSubstring(msg)))
		}
	})

	It("starts a gitea-runner pod per queued job on Gitea, up to maxRunners, and polls", func() {
		forge = newFakeForge("1.27.3")
		forge.set(func(f *fakeForge) {
			f.queued = []map[string]any{forgeJob(1, "", testLabel), forgeJob(2, "", testLabel),
				forgeJob(3, "", testLabel), forgeJob(4, "", "macos")}
		})
		Expect(k8sClient.Create(ctx, newRunner(func(s *hyperspikeiov1.RunnerSpec) {
			s.Autoscaling = &hyperspikeiov1.RunnerAutoscaling{MaxRunners: new(int32(2)), PollIntervalSeconds: new(int32(15))}
		}))).To(Succeed())
		// A StatefulSet left from Persistent mode goes.
		l := labels(key.Name)
		Expect(k8sClient.Create(ctx, &appsv1.StatefulSet{
			ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: DEFAULT, Labels: l},
			Spec: appsv1.StatefulSetSpec{Selector: &metav1.LabelSelector{MatchLabels: l}, Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: l},
				Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "runner", Image: runnerImage}}}}},
		})).To(Succeed())
		runner := &hyperspikeiov1.Runner{}
		Expect(k8sClient.Get(ctx, key, runner)).To(Succeed())
		sts := &appsv1.StatefulSet{}
		Expect(k8sClient.Get(ctx, key, sts)).To(Succeed())
		Expect(controllerutil.SetControllerReference(runner, sts, k8sClient.Scheme())).To(Succeed())
		Expect(k8sClient.Update(ctx, sts)).To(Succeed())

		reconcileOnce() // adds the finalizer
		res, runner := reconcileOnce()
		Expect(res.RequeueAfter).To(Equal(15 * time.Second))
		Expect(meta.IsStatusConditionTrue(runner.Status.Conditions, conditionReady)).To(BeTrue(),
			"%v", runner.Status.Conditions)
		Expect(runner.Status.QueuedJobs).To(BeEquivalentTo(3))
		Expect(meta.IsStatusConditionTrue(runner.Status.Conditions, conditionJobsUnmatched)).To(BeTrue())
		err := k8sClient.Get(ctx, key, sts)
		Expect(apierrors.IsNotFound(err) || !sts.DeletionTimestamp.IsZero()).To(BeTrue())

		ps := pods()
		Expect(ps).To(HaveLen(2), "capped at maxRunners")
		p := ps[0]
		Expect(p.Name).To(HavePrefix("eph-e-"))
		Expect(p.Spec.RestartPolicy).To(Equal(corev1.RestartPolicyNever))
		Expect(metav1.IsControlledBy(&p, runner)).To(BeTrue())
		c := p.Spec.Containers[0]
		Expect(c.Image).To(Equal(runnerImage))
		Expect(c.Env).To(ContainElement(corev1.EnvVar{Name: "GITEA_RUNNER_EPHEMERAL", Value: "1"}))
		Expect(p.Spec.Volumes).To(ContainElement(SatisfyAll(HaveField("Name", dataVolume), HaveField("EmptyDir", Not(BeNil())))))
		Expect(k8sClient.Get(ctx, key, &corev1.Secret{})).To(Succeed(), "the registration token is kept")

		// A pod that took a job is busy; one that finished goes; one
		// sitting idle past idleTimeout while nothing is queued is
		// removed, with the registration its predecessor left.
		forge.set(func(f *fakeForge) {
			f.queued = nil
			busy := forgeJob(1, "", testLabel)
			busy["runner_name"] = ephemeralRegistrationName(ps[0].Name, DEFAULT)
			f.running = []map[string]any{busy}
			f.runners = []forgeRunner{
				{ID: 7, Name: ephemeralRegistrationName("eph-e-gzn2x", DEFAULT), Status: offlineStatus},
				{ID: 8, Name: ephemeralRegistrationName(ps[0].Name, DEFAULT), Status: "online"},
				{ID: 9, Name: ephemeralRegistrationName("other-e-x", DEFAULT), Status: offlineStatus},
				// Left by the StatefulSet when the Runner was Persistent.
				{ID: 10, Name: ephemeralRegistrationName("eph-0", DEFAULT), Status: offlineStatus},
				// A Persistent Runner named eph-e.
				{ID: 11, Name: ephemeralRegistrationName("eph-e-0", DEFAULT), Status: offlineStatus},
			}
		})
		done := &ps[1]
		done.Status.Phase = corev1.PodSucceeded
		Expect(k8sClient.Status().Update(ctx, done)).To(Succeed())
		_, runner = reconcileOnce()
		Expect(pods()).To(ConsistOf(HaveField("Name", ps[0].Name)))
		Expect(runner.Status.ActiveRunners).To(BeEquivalentTo(1))
		Expect(runner.Status.IdleRunners).To(BeEquivalentTo(0))
		Expect(meta.IsStatusConditionTrue(runner.Status.Conditions, conditionJobsUnmatched)).To(BeFalse())
		forge.get(func(f *fakeForge) { Expect(f.deleted).To(ConsistOf("7", "10")) })

		// Reaping, with a pod that has waited past idleTimeout.
		forge.set(func(f *fakeForge) { f.running, f.runners, f.deleted = nil, nil, nil })
		m := &managedRunner{h: nil}
		states := []runnerPodState{{pod: ps[0].DeepCopy()}}
		states[0].pod.CreationTimestamp = metav1.NewTime(time.Now().Add(-time.Hour))
		states[0].pod.Status.Phase = corev1.PodRunning
		stuck, err := reconciler().reapEphemeral(ctx, runner, m, forgeInfo{}, runnerAutoscaling(runner), nil, states)
		Expect(err).NotTo(HaveOccurred())
		Expect(stuck).To(BeEmpty(), "a running pod isn't stuck")
		Expect(pods()).To(BeEmpty())
	})

	It("reads every page of Gitea's queue when pages are smaller than asked for", func() {
		forge = newFakeForge("1.27.3")
		forge.set(func(f *fakeForge) {
			f.pageSize = 2
			f.queued = []map[string]any{forgeJob(1, "", testLabel), forgeJob(2, "", testLabel), forgeJob(3, "", testLabel)}
		})
		Expect(k8sClient.Create(ctx, newRunner(nil))).To(Succeed())
		reconcileOnce()
		_, runner := reconcileOnce()
		Expect(runner.Status.QueuedJobs).To(BeEquivalentTo(3))
		Expect(pods()).To(HaveLen(3))
	})

	It("keeps minIdle pods waiting on Gitea", func() {
		forge = newFakeForge("1.27.3")
		Expect(k8sClient.Create(ctx, newRunner(func(s *hyperspikeiov1.RunnerSpec) {
			s.Autoscaling = &hyperspikeiov1.RunnerAutoscaling{MinIdle: new(int32(1))}
		}))).To(Succeed())
		reconcileOnce()
		_, runner := reconcileOnce()
		Expect(pods()).To(HaveLen(1))
		Expect(runner.Status.IdleRunners).To(BeEquivalentTo(1))
		reconcileOnce()
		Expect(pods()).To(HaveLen(1), "the idle pod counts")

		// A pod being deleted takes no job: another replaces it.
		terminating := pods()[0]
		terminating.Finalizers = append(terminating.Finalizers, "test.hyperspike.io/hold")
		Expect(k8sClient.Update(ctx, &terminating)).To(Succeed())
		Expect(k8sClient.Delete(ctx, &terminating)).To(Succeed())
		DeferCleanup(func() {
			p := &corev1.Pod{}
			if k8sClient.Get(ctx, client.ObjectKeyFromObject(&terminating), p) == nil {
				p.Finalizers = nil
				Expect(client.IgnoreNotFound(k8sClient.Update(ctx, p))).To(Succeed())
			}
		})
		reconcileOnce()
		Expect(pods()).To(ConsistOf(HaveField("Name", Not(Equal(terminating.Name)))))

		// Back to Persistent: the pods go even when the status, whose
		// write may have failed, doesn't say the Runner was Ephemeral, and
		// the registrations its pods left are removed.
		_, runner = reconcileOnce()
		meta.RemoveStatusCondition(&runner.Status.Conditions, conditionJobsUnmatched)
		Expect(k8sClient.Status().Update(ctx, runner)).To(Succeed())
		left := ephemeralRegistrationName(pods()[0].Name, DEFAULT)
		forge.set(func(f *fakeForge) {
			f.runners = []forgeRunner{{ID: 12, Name: left, Status: offlineStatus}}
		})
		runner.Spec.Mode, runner.Spec.Autoscaling = hyperspikeiov1.RunnerModePersistent, nil
		Expect(k8sClient.Update(ctx, runner)).To(Succeed())
		_, runner = reconcileOnce()
		Expect(pods()).To(BeEmpty())
		Expect(runner.Status.IdleRunners).To(BeZero())
		forge.get(func(f *fakeForge) { Expect(f.deleted).To(ContainElement("12")) })
		cleanup(ctx, &appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: DEFAULT}})
	})

	It("forgets a deleted Runner's metrics", func() {
		forge = newFakeForge("1.27.3")
		Expect(k8sClient.Create(ctx, newRunner(nil))).To(Succeed())
		reconcileOnce()
		_, runner := reconcileOnce()
		Expect(k8sClient.Delete(ctx, runner)).To(Succeed())
		_, err := reconciler().Reconcile(ctx, reconcile.Request{NamespacedName: key})
		Expect(err).NotTo(HaveOccurred())
		Expect(runnerQueuedJobs.DeleteLabelValues(key.Namespace, key.Name)).To(BeFalse())
		Expect(runnerPods.DeleteLabelValues(key.Namespace, key.Name, "idle")).To(BeFalse())
	})

	It("reports a Gitea too old for ephemeral runners", func() {
		// gitea/runner 6 registers with 1.26.2 and later.
		forge = newFakeForge("1.26.1")
		Expect(k8sClient.Create(ctx, newRunner(nil))).To(Succeed())
		reconcileOnce()
		res, runner := reconcileOnce()
		Expect(meta.FindStatusCondition(runner.Status.Conditions, conditionReady).Reason).To(Equal("EphemeralUnsupported"))
		Expect(res.RequeueAfter).To(Equal(unsupportedRecheck), "an upgraded forge is noticed")
		Expect(pods()).To(BeEmpty())
	})

	It("replaces runner pods that don't start within idleTimeout and reports them", func() {
		forge = newFakeForge("1.27.3")
		forge.set(func(f *fakeForge) { f.queued = []map[string]any{forgeJob(1, "", testLabel)} })
		Expect(k8sClient.Create(ctx, newRunner(nil))).To(Succeed())
		reconcileOnce()
		_, runner := reconcileOnce()
		ps := pods()
		Expect(ps).To(HaveLen(1))

		// The pod has been Pending, unschedulable, past idleTimeout, while
		// its job is still queued.
		old := ps[0].DeepCopy()
		old.CreationTimestamp = metav1.NewTime(time.Now().Add(-time.Hour))
		old.Status.Phase = corev1.PodPending
		old.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodScheduled, Status: corev1.ConditionFalse,
			Reason: "Unschedulable", Message: "0/3 nodes are available"}}
		rec := events.NewFakeRecorder(10)
		r := &RunnerReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: rec}
		settings := runnerAutoscaling(runner)
		mine := []queuedJob{{id: 1, labels: []string{testLabel}}}
		stuck, err := r.reapEphemeral(ctx, runner, &managedRunner{}, forgeInfo{}, settings, mine,
			[]runnerPodState{{pod: old}})
		Expect(err).NotTo(HaveOccurred())
		Expect(stuck).To(ConsistOf(old))
		Expect(pods()).To(BeEmpty())
		Expect(r.markPodsNotStarting(runner, settings, stuck, false)).To(BeTrue())
		ready := meta.FindStatusCondition(runner.Status.Conditions, conditionReady)
		Expect(ready.Status).To(Equal(metav1.ConditionFalse))
		Expect(ready.Reason).To(Equal(reasonPodsNotStarting))
		Expect(ready.Message).To(ContainSubstring("Unschedulable: 0/3 nodes are available"))
		Expect(rec.Events).To(Receive(ContainSubstring(reasonPodsNotStarting)))
		Expect(r.markPodsNotStarting(runner, settings, stuck, false)).To(BeTrue())
		Expect(rec.Events).NotTo(Receive(), "the event is only on the transition")
		Expect(k8sClient.Status().Update(ctx, runner)).To(Succeed())

		// Its replacement is started, and Ready stays False until it starts.
		_, runner = reconcileOnce()
		ps = pods()
		Expect(ps).To(HaveLen(1))
		Expect(meta.FindStatusCondition(runner.Status.Conditions, conditionReady).Reason).To(Equal(reasonPodsNotStarting))
		ps[0].Status.Phase = corev1.PodRunning
		Expect(k8sClient.Status().Update(ctx, &ps[0])).To(Succeed())
		_, runner = reconcileOnce()
		Expect(meta.IsStatusConditionTrue(runner.Status.Conditions, conditionReady)).To(BeTrue(), "%v", runner.Status.Conditions)
	})

	It("tells why a pod hasn't started", func() {
		pod := &corev1.Pod{Status: corev1.PodStatus{Phase: corev1.PodPending}}
		Expect(podStartProblem(pod)).To(Equal("still Pending"))
		pod.Status.InitContainerStatuses = []corev1.ContainerStatus{{Name: "dind",
			State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff", Message: "not found"}}}}
		pod.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "runner",
			State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "PodInitializing"}}}}
		Expect(podStartProblem(pod)).To(Equal("dind: ImagePullBackOff: not found"))
	})

	It("starts a forgejo-runner pod bound to each queued job's handle on Forgejo", func() {
		forge = newFakeForge("17.0.2+gitea-1.22.0")
		forge.set(func(f *fakeForge) {
			f.queued = []map[string]any{forgeJob(1, "h-1", testLabel)}
		})
		Expect(k8sClient.Create(ctx, newRunner(nil))).To(Succeed())
		reconcileOnce()
		_, runner := reconcileOnce()
		Expect(meta.IsStatusConditionTrue(runner.Status.Conditions, conditionReady)).To(BeTrue(), "%v", runner.Status.Conditions)
		ps := pods()
		Expect(ps).To(HaveLen(1))
		p := ps[0]
		Expect(p.Annotations).To(HaveKeyWithValue(runnerHandleAnnotation, "h-1"))
		Expect(p.Annotations).To(HaveKeyWithValue(runnerIDAnnotation, "101"))
		c := p.Spec.Containers[0]
		Expect(c.Image).To(Equal(forgejoRunnerImage))
		Expect(c.Command).To(ContainElements("one-job", "--handle", "h-1", "--wait", "--uuid", "uuid-"+p.Name+"."+DEFAULT))
		Expect(c.Env).NotTo(ContainElement(HaveField("Name", HavePrefix("GITEA_"))))
		forge.get(func(f *fakeForge) { Expect(f.created).To(ConsistOf(p.Name + "." + DEFAULT)) })
		secret := &corev1.Secret{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: runnerTokenSecretName(p.Name), Namespace: DEFAULT}, secret)).To(Succeed())
		Expect(secret.Data).To(HaveKeyWithValue(runnerTokenKey, []byte("tok-"+p.Name+"."+DEFAULT)))
		Expect(secret.OwnerReferences).To(ContainElement(HaveField("UID", p.UID)))
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, key, &corev1.Secret{}))).To(BeTrue(), "no registration token on Forgejo")

		// The job has its pod: no second one.
		reconcileOnce()
		Expect(pods()).To(HaveLen(1))

		// Another runner took the job: the pod goes once it is idle past
		// idleTimeout, with its runner.
		forge.set(func(f *fakeForge) { f.queued = nil })
		states := []runnerPodState{{pod: p.DeepCopy()}}
		states[0].pod.CreationTimestamp = metav1.NewTime(time.Now().Add(-time.Hour))
		states[0].pod.Status.Phase = corev1.PodRunning
		h, _, err := hclient.Build(ctx, k8sClient, runner.Spec.Instance, DEFAULT)
		Expect(err).NotTo(HaveOccurred())
		_, err = reconciler().reapEphemeral(ctx, runner, &managedRunner{h: h}, forgeInfo{forgejo: true},
			runnerAutoscaling(runner), nil, states)
		Expect(err).NotTo(HaveOccurred())
		Expect(pods()).To(BeEmpty())
		forge.get(func(f *fakeForge) { Expect(f.deleted).To(ContainElement("101")) })
	})

	It("removes a Forgejo pod and its runner when the token Secret can't be created", func() {
		forge = newFakeForge("17.0.2+gitea-1.22.0")
		forge.set(func(f *fakeForge) { f.queued = []map[string]any{forgeJob(1, "h-1", testLabel)} })
		Expect(k8sClient.Create(ctx, newRunner(nil))).To(Succeed())
		failing := reconciler()
		failing.Client = failTokenSecrets{k8sClient}
		_, err := failing.Reconcile(ctx, reconcile.Request{NamespacedName: key})
		Expect(err).To(MatchError(ContainSubstring("runner token Secret")))
		Expect(pods()).To(BeEmpty())
		forge.get(func(f *fakeForge) { Expect(f.deleted).To(ConsistOf("101")) })

		// The next poll starts the job's pod.
		reconcileOnce()
		Expect(pods()).To(HaveLen(1))
	})

	It("refuses rootless Ephemeral runners on Forgejo", func() {
		forge = newFakeForge("17.0.2+gitea-1.22.0")
		Expect(k8sClient.Create(ctx, newRunner(func(s *hyperspikeiov1.RunnerSpec) { s.Rootless = true }))).To(Succeed())
		reconcileOnce()
		_, runner := reconcileOnce()
		Expect(meta.FindStatusCondition(runner.Status.Conditions, conditionReady).Reason).To(Equal("RootlessUnsupported"))
	})
})

// failTokenSecrets fails the creation of runner token Secrets.
type failTokenSecrets struct{ client.Client }

func (c failTokenSecrets) Create(ctx context.Context, obj client.Object, opts ...client.CreateOption) error {
	if s, ok := obj.(*corev1.Secret); ok && strings.HasSuffix(s.Name, "-token") {
		return apierrors.NewServiceUnavailable("injected")
	}
	return c.Client.Create(ctx, obj, opts...)
}
