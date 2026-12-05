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
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/rand"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"
	ctrlmetrics "sigs.k8s.io/controller-runtime/pkg/metrics"

	hyperv1 "hyperspike.io/forge-operator/api/v1"
)

const (
	// forgejoRunnerImage runs Forgejo's ephemeral runners: only
	// forgejo-runner can take a job by its handle.
	forgejoRunnerImage = "data.forgejo.org/forgejo/runner:13.3.0"

	// runnerModeLabel marks the pods of an Ephemeral Runner.
	runnerModeLabel = "hyperspike.io/runner-mode"
	runnerModeValue = "ephemeral"
	// runnerHandleAnnotation is the Forgejo job handle a pod was started
	// for, and runnerIDAnnotation the id of the runner it registers as.
	runnerHandleAnnotation = "hyperspike.io/runner-job-handle"
	runnerIDAnnotation     = "hyperspike.io/runner-id"

	// conditionJobsUnmatched is True while queued jobs match no Runner.
	conditionJobsUnmatched = "JobsUnmatched"

	// reasonPodsNotStarting is Ready's reason while runner pods don't
	// start within idleTimeout.
	reasonPodsNotStarting = "RunnerPodsNotStarting"

	runnerTokenDir = "/runner-token"

	defaultMaxRunners   = 10
	defaultPollInterval = 20 * time.Second
	defaultIdleTimeout  = 5 * time.Minute

	// unsupportedRecheck is how often a forge too old for ephemeral
	// runners is asked its version again. Nothing watches an external
	// forge, so its upgrade is noticed only this way.
	unsupportedRecheck = 10 * time.Minute
)

// runnerQueuedJobs is the operator's view of each Ephemeral Runner's
// queue, which neither forge exports.
var runnerQueuedJobs = prometheus.NewGaugeVec(prometheus.GaugeOpts{
	Name: "forge_operator_runner_queued_jobs",
	Help: "Queued Actions jobs assigned to an Ephemeral Runner.",
}, []string{"namespace", "name"})

var runnerPods = prometheus.NewGaugeVec(prometheus.GaugeOpts{
	Name: "forge_operator_runner_pods",
	Help: "Runner pods of an Ephemeral Runner, by state (active or idle).",
}, []string{"namespace", "name", "state"})

func init() {
	ctrlmetrics.Registry.MustRegister(runnerQueuedJobs, runnerPods)
}

func ephemeral(runner *hyperv1.Runner) bool {
	return runner.Spec.Mode == hyperv1.RunnerModeEphemeral
}

// autoscalingSettings are an Ephemeral Runner's autoscaling settings with
// their defaults.
type autoscalingSettings struct {
	maxRunners, minIdle int
	poll, idleTimeout   time.Duration
}

func runnerAutoscaling(runner *hyperv1.Runner) autoscalingSettings {
	s := autoscalingSettings{maxRunners: defaultMaxRunners, poll: defaultPollInterval, idleTimeout: defaultIdleTimeout}
	a := runner.Spec.Autoscaling
	if a == nil {
		return s
	}
	if a.MaxRunners != nil {
		s.maxRunners = int(*a.MaxRunners)
	}
	if a.MinIdle != nil {
		s.minIdle = int(*a.MinIdle)
	}
	if a.PollIntervalSeconds != nil {
		s.poll = time.Duration(*a.PollIntervalSeconds) * time.Second
	}
	if a.IdleTimeoutMinutes != nil {
		s.idleTimeout = time.Duration(*a.IdleTimeoutMinutes) * time.Minute
	}
	return s
}

// runnerGroup identifies the Runners that share a job queue: the same Org
// resource, the same Gitea resource, or the same external instance. It
// takes no API calls, so every Runner can find its peers from the cache.
func runnerGroup(runner *hyperv1.Runner) string {
	if i := runnerInstance(runner); i != nil {
		if i.Connection != nil {
			return "connection/" + i.Connection.URL
		}
		return "instance/" + instanceKey(*i, runner.Namespace).String()
	}
	if o := runner.Spec.Org; o != nil {
		ns := o.Namespace
		if ns == "" {
			ns = runner.Namespace
		}
		return "org/" + ns + "/" + o.Name
	}
	return ""
}

func runnerKey(runner *hyperv1.Runner) string {
	return runner.Namespace + "/" + runner.Name
}

// ephemeralPodLabels select an Ephemeral Runner's pods.
func ephemeralPodLabels(runner *hyperv1.Runner) map[string]string {
	l := maps.Clone(runnerPodLabels(runner))
	l[runnerModeLabel] = runnerModeValue
	return l
}

// ephemeralPodSelector selects an Ephemeral Runner's pods.
func ephemeralPodSelector(runner *hyperv1.Runner) client.MatchingLabels {
	return client.MatchingLabels{runnerModeLabel: runnerModeValue, "app.kubernetes.io/instance": runner.Name}
}

// ephemeralRegistrationName is the name a runner pod registers under, as
// Persistent runners do: the pod's name and namespace.
func ephemeralRegistrationName(pod, namespace string) string {
	return pod + "." + namespace
}

// ephemeralPodPrefix starts the names of an Ephemeral Runner's pods.
func ephemeralPodPrefix(runner *hyperv1.Runner) string {
	return runner.Name + "-e-"
}

// ephemeralPodName is a new name for one of the Runner's pods: the prefix
// and five characters from rand's alphabet. The operator names the pods
// rather than using generateName, which truncates long prefixes, so that
// ephemeralRegistration recognises every one.
func ephemeralPodName(runner *hyperv1.Runner) string {
	return ephemeralPodPrefix(runner) + rand.String(ephemeralIDLength)
}

const ephemeralIDLength = 5

// ephemeralID matches the part of a pod name ephemeralPodName chose.
var ephemeralID = regexp.MustCompile(`^[bcdfghjklmnpqrstvwxz2456789]{5}$`)

// ephemeralRegistration reports whether name is the registration of one
// of the Runner's ephemeral pods. The prefix alone would also claim the
// runners of another Runner whose name starts with it, such as the
// StatefulSet of a Runner named <runner>-e.
func ephemeralRegistration(runner *hyperv1.Runner, name string) bool {
	rest, ok := strings.CutPrefix(name, ephemeralPodPrefix(runner))
	if !ok {
		return false
	}
	id, ok := strings.CutSuffix(rest, "."+runner.Namespace)
	return ok && ephemeralID.MatchString(id)
}

// runnerPodState is what the queue says about a runner pod.
type runnerPodState struct {
	pod  *corev1.Pod
	busy bool
	// waiting is set for a Forgejo pod whose job is still queued.
	waiting bool
}

// reconcileEphemeral follows the forge's queue: it starts a runner pod for
// each queued job assigned to the Runner, up to maxRunners, keeps minIdle
// pods waiting on Gitea, removes pods that finished or sat idle past
// idleTimeout, and the registrations their pods left. It polls, since a
// forge's queue can't be watched; the pods are watched, so one that
// finishes is removed at once.
func (r *RunnerReconciler) reconcileEphemeral(ctx context.Context, runner *hyperv1.Runner,
	m *managedRunner, t runnerTarget) (ctrl.Result, error) {
	settings := runnerAutoscaling(runner)
	requeue := ctrl.Result{RequeueAfter: settings.poll}
	fail := func(err error) (ctrl.Result, error) {
		markReadyCondition(runner, &runner.Status.Conditions, err, "", "", "")
		return ctrl.Result{}, err
	}
	notReady := func(reason, message string, recheck time.Duration) (ctrl.Result, error) {
		markCondition(runner, &runner.Status.Conditions, conditionReady, metav1.ConditionFalse, reason, message)
		return ctrl.Result{RequeueAfter: recheck}, nil
	}

	f, err := detectForge(m.h)
	if err != nil {
		return fail(err)
	}
	switch {
	case !f.ephemeral && f.forgejo:
		return notReady("EphemeralUnsupported",
			fmt.Sprintf("Ephemeral runners need Forgejo 15 or later; the forge is %s", f.version), unsupportedRecheck)
	case !f.ephemeral:
		return notReady("EphemeralUnsupported",
			fmt.Sprintf("Ephemeral runners need Gitea 1.26.2 or later; the forge is %s", f.version), unsupportedRecheck)
	case f.forgejo && runner.Spec.Rootless:
		// Changing the spec reconciles the Runner again.
		return notReady("RootlessUnsupported", "Ephemeral runners on Forgejo run forgejo-runner, which has no rootless image", 0)
	case f.forgejo && kubernetesBackend(runner):
		return notReady("KubernetesBackendUnsupported",
			"Ephemeral runners on Forgejo run forgejo-runner, which has no Kubernetes backend", 0)
	}

	if err := r.upsertEphemeralObjects(ctx, runner, m, f); err != nil {
		return fail(err)
	}
	r.reconcileRunnerWebhook(ctx, runner, m, f)
	queuedAt, _ := time.Parse(time.RFC3339Nano, runner.Annotations[runnerJobQueuedAnnotation])
	q, err := readQueue(m.h, m.scope, f, queuedAt)
	if err != nil {
		return fail(fmt.Errorf("reading the job queue of %s: %w", m.scope, err))
	}
	mine, unmatched, err := r.assignedJobs(ctx, runner, q)
	if err != nil {
		return fail(err)
	}
	r.markJobsUnmatched(runner, m, unmatched)
	states, err := r.ephemeralPods(ctx, runner, q, f)
	if err != nil {
		return fail(err)
	}

	// A failed start still counts the pods started before it, and reaps:
	// the error is returned once the status reflects them.
	created, scaleErr := r.scaleUpEphemeral(ctx, runner, m, t, f, settings, mine, states)
	stuck, err := r.reapEphemeral(ctx, runner, m, f, settings, mine, states)
	if err != nil {
		return fail(errors.Join(scaleErr, err))
	}
	if err := r.pruneEphemeralRegistrations(ctx, runner, m, f, q); err != nil {
		log.FromContext(ctx).Error(err, "removing registrations of runner pods that are gone")
	}
	if created > 0 {
		forgetQueue(m.h, m.scope)
	}

	active, idle, pending := 0, created, false
	for _, s := range states {
		switch {
		case s.busy:
			active++
		case s.pod.DeletionTimestamp.IsZero() && !slices.Contains(stuck, s.pod):
			idle++
			pending = pending || s.pod.Status.Phase == corev1.PodPending
		}
	}
	runner.Status.Replicas = int32(active + idle) // #nosec G115 -- bounded by maxRunners
	runner.Status.Selector = metav1.FormatLabelSelector(&metav1.LabelSelector{MatchLabels: ephemeralPodSelector(runner)})
	runner.Status.QueuedJobs = int32(len(mine)) // #nosec G115 -- bounded by the forge's queue
	runner.Status.ActiveRunners = int32(active) // #nosec G115 -- bounded by maxRunners
	runner.Status.IdleRunners = int32(idle)     // #nosec G115 -- bounded by maxRunners
	runnerQueuedJobs.WithLabelValues(runner.Namespace, runner.Name).Set(float64(len(mine)))
	runnerPods.WithLabelValues(runner.Namespace, runner.Name, "active").Set(float64(active))
	runnerPods.WithLabelValues(runner.Namespace, runner.Name, "idle").Set(float64(idle))
	runner.Status.Provisioned = true
	if scaleErr != nil {
		return fail(scaleErr)
	}
	if r.markPodsNotStarting(runner, settings, stuck, pending || created > 0) {
		return requeue, nil
	}
	markCondition(runner, &runner.Status.Conditions, conditionReady, metav1.ConditionTrue, reasonSynced,
		fmt.Sprintf("following the job queue of %s", m.scope))
	return requeue, nil
}

// upsertEphemeralObjects keeps what an Ephemeral Runner's pods share and
// removes the StatefulSet of a Runner that was Persistent.
func (r *RunnerReconciler) upsertEphemeralObjects(ctx context.Context, runner *hyperv1.Runner,
	m *managedRunner, f forgeInfo) error {
	if err := r.upsertRunnerSA(ctx, runner); err != nil {
		return fmt.Errorf("service account: %w", err)
	}
	if len(m.h.CA) > 0 {
		if err := r.upsertRunnerCA(ctx, runner, m.h.CA); err != nil {
			return fmt.Errorf("CA ConfigMap: %w", err)
		}
	}
	if err := r.upsertRunnerSubID(ctx, runner); err != nil {
		return fmt.Errorf("subordinate ID ConfigMap: %w", err)
	}
	if err := r.upsertRunnerJobRBAC(ctx, runner); err != nil {
		return err
	}
	if err := r.upsertRunnerConfig(ctx, runner, f.forgejo); err != nil {
		return fmt.Errorf("config ConfigMap: %w", err)
	}
	sts := &appsv1.StatefulSet{}
	err := r.Get(ctx, client.ObjectKey{Name: runner.Name, Namespace: runner.Namespace}, sts)
	if err == nil && metav1.IsControlledBy(sts, runner) && sts.DeletionTimestamp.IsZero() {
		// Its pods finish their jobs on SIGTERM; its retention policy
		// deletes their volumes.
		if err := r.Delete(ctx, sts); client.IgnoreNotFound(err) != nil {
			return fmt.Errorf("statefulset: %w", err)
		}
		r.Recorder.Eventf(runner, nil, corev1.EventTypeNormal, "Deleted", "StatefulSetDeleted",
			"StatefulSet %s deleted: the Runner is Ephemeral", runner.Name)
	} else if client.IgnoreNotFound(err) != nil {
		return err
	}
	if f.forgejo {
		// Forgejo's runners get their own credentials; no registration
		// token is kept.
		return r.pruneRunnerObject(ctx, runner, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{
			Name: runner.Name, Namespace: runner.Namespace}})
	}
	return nil
}

// assignedJobs splits the queue between the Ephemeral Runners sharing it
// and returns this Runner's share, and how many jobs no Runner matches.
func (r *RunnerReconciler) assignedJobs(ctx context.Context, runner *hyperv1.Runner, q *forgeQueue) ([]queuedJob, int, error) {
	all := &hyperv1.RunnerList{}
	if err := r.List(ctx, all); err != nil {
		return nil, 0, err
	}
	group := runnerGroup(runner)
	candidates := []jobCandidate{{key: runnerKey(runner), labels: runnerLabelNames(runner)}}
	for i := range all.Items {
		peer := &all.Items[i]
		if runnerKey(peer) == runnerKey(runner) || !ephemeral(peer) ||
			!peer.DeletionTimestamp.IsZero() || runnerGroup(peer) != group {
			continue
		}
		candidates = append(candidates, jobCandidate{key: runnerKey(peer), labels: runnerLabelNames(peer)})
	}
	assigned, unmatched := assignJobs(q.queued, candidates)
	return assigned[runnerKey(runner)], unmatched, nil
}

// ephemeralPods lists the Runner's pods and what the queue says of them.
// Pods that ended are deleted, with, on Forgejo, the runner they
// registered if it never took its job.
func (r *RunnerReconciler) ephemeralPods(ctx context.Context, runner *hyperv1.Runner,
	q *forgeQueue, f forgeInfo) ([]runnerPodState, error) {
	pods := &corev1.PodList{}
	if err := r.List(ctx, pods, client.InNamespace(runner.Namespace), ephemeralPodSelector(runner)); err != nil {
		return nil, err
	}
	var states []runnerPodState
	for i := range pods.Items {
		p := &pods.Items[i]
		if !metav1.IsControlledBy(p, runner) {
			continue
		}
		if p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed {
			if err := client.IgnoreNotFound(r.Delete(ctx, p)); err != nil {
				return nil, err
			}
			continue
		}
		s := runnerPodState{pod: p}
		if f.forgejo {
			h := p.Annotations[runnerHandleAnnotation]
			s.busy, s.waiting = q.runningHandles[h], q.waitingHandles[h]
		} else {
			s.busy = q.busyRunners[ephemeralRegistrationName(p.Name, p.Namespace)]
		}
		states = append(states, s)
	}
	return states, nil
}

// scaleUpEphemeral starts runner pods for the Runner's queued jobs: on
// Gitea, enough that every queued job and minIdle more have a pod not yet
// busy; on Forgejo, one for each queued job without one, bound to it by
// its handle. It returns how many it started.
func (r *RunnerReconciler) scaleUpEphemeral(ctx context.Context, runner *hyperv1.Runner, m *managedRunner,
	t runnerTarget, f forgeInfo, settings autoscalingSettings, mine []queuedJob, states []runnerPodState) (int, error) {
	room := settings.maxRunners - len(states)
	if room <= 0 {
		return 0, nil
	}
	created := 0
	if f.forgejo {
		bound := map[string]bool{}
		for _, s := range states {
			bound[s.pod.Annotations[runnerHandleAnnotation]] = true
		}
		for _, j := range mine {
			if created == room {
				break
			}
			if bound[j.handle] || j.handle == "" {
				continue
			}
			if err := r.startForgejoRunner(ctx, runner, m, t, j); err != nil {
				return created, err
			}
			created++
		}
		return created, nil
	}

	// A pod being deleted takes no new job.
	unassigned := 0
	for _, s := range states {
		if !s.busy && s.pod.DeletionTimestamp.IsZero() {
			unassigned++
		}
	}
	want := min(len(mine)+settings.minIdle-unassigned, room)
	if want <= 0 {
		return 0, nil
	}
	// Runners about to register need the forge's current token.
	if err := r.upsertRunnerSecret(ctx, runner, m, func() (bool, error) { return true, nil }); err != nil {
		return 0, fmt.Errorf("registration token: %w", err)
	}
	for range want {
		pod, err := ephemeralGiteaPod(runner, t, ephemeralPodName(runner))
		if err != nil {
			return created, err
		}
		if err := r.createRunnerPod(ctx, runner, pod); err != nil {
			return created, err
		}
		created++
	}
	return created, nil
}

func (r *RunnerReconciler) createRunnerPod(ctx context.Context, runner *hyperv1.Runner, pod *corev1.Pod) error {
	if err := controllerutil.SetControllerReference(runner, pod, r.Scheme); err != nil {
		return err
	}
	if err := r.Create(ctx, pod); err != nil {
		return fmt.Errorf("runner pod: %w", err)
	}
	return nil
}

// startForgejoRunner registers an ephemeral runner for job and starts the
// pod that takes it, with the runner's token in a Secret the pod owns.
func (r *RunnerReconciler) startForgejoRunner(ctx context.Context, runner *hyperv1.Runner, m *managedRunner,
	t runnerTarget, job queuedJob) error {
	name := ephemeralPodName(runner)
	creds, err := createForgejoRunner(m.h, m.scope, ephemeralRegistrationName(name, runner.Namespace))
	if err != nil {
		return err
	}
	removeRunner := func(what string) {
		if derr := deleteForgeRunner(m.h, m.scope, creds.ID); derr != nil {
			log.FromContext(ctx).Error(derr, what, "runner", creds.ID)
		}
	}
	pod, err := ephemeralForgejoPod(runner, t, name, job.handle, creds)
	if err == nil {
		err = r.createRunnerPod(ctx, runner, pod)
	}
	if err != nil {
		removeRunner("removing the runner of a pod that wasn't created")
		return err
	}
	// The pod waits for its token Secret, which goes with the pod. Without
	// it the pod would never start, and, bound to a job still queued,
	// never be reaped: it goes, and the job gets a new pod next poll.
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: runnerTokenSecretName(name), Namespace: runner.Namespace,
			Labels: labels(runner.Name)},
		Type:       corev1.SecretTypeOpaque,
		StringData: map[string]string{runnerTokenKey: creds.Token},
	}
	err = controllerutil.SetOwnerReference(pod, secret, r.Scheme)
	if err == nil {
		err = r.Create(ctx, secret)
	}
	if err != nil {
		if derr := client.IgnoreNotFound(r.Delete(ctx, pod)); derr != nil {
			log.FromContext(ctx).Error(derr, "removing a runner pod without its token", "pod", name)
		}
		removeRunner("removing the runner of a pod without its token")
		return fmt.Errorf("runner token Secret: %w", err)
	}
	return nil
}

func runnerTokenSecretName(pod string) string {
	return pod + "-token"
}

// reapEphemeral removes runner pods that have waited past idleTimeout
// when the queue doesn't need them: on Gitea, idle pods beyond the
// Runner's queued jobs and minIdle, oldest first; on Forgejo, pods whose
// job is no longer queued (another runner took it, or it was cancelled).
// A pod that took a job meanwhile finishes it before it stops.
//
// Pods still Pending past idleTimeout, unscheduled or unable to pull an
// image, are removed whatever the queue says, since they hold the jobs
// they were started for: the next poll starts others. They are returned.
func (r *RunnerReconciler) reapEphemeral(ctx context.Context, runner *hyperv1.Runner, m *managedRunner,
	f forgeInfo, settings autoscalingSettings, mine []queuedJob, states []runnerPodState) ([]*corev1.Pod, error) {
	var stuck, candidates []*corev1.Pod
	idle := 0
	for _, s := range states {
		p := s.pod
		if s.busy || !p.DeletionTimestamp.IsZero() {
			continue
		}
		old := time.Since(p.CreationTimestamp.Time) >= settings.idleTimeout
		if old && p.Status.Phase == corev1.PodPending {
			stuck = append(stuck, p)
			continue
		}
		idle++
		if !old || (f.forgejo && s.waiting) {
			continue
		}
		candidates = append(candidates, p)
	}
	if !f.forgejo {
		excess := idle - len(mine) - settings.minIdle
		slices.SortFunc(candidates, func(a, b *corev1.Pod) int {
			return a.CreationTimestamp.Compare(b.CreationTimestamp.Time)
		})
		candidates = candidates[:max(0, min(excess, len(candidates)))]
	}
	for _, p := range slices.Concat(stuck, candidates) {
		if err := client.IgnoreNotFound(r.Delete(ctx, p)); err != nil {
			return nil, err
		}
		if id, err := strconv.ParseInt(p.Annotations[runnerIDAnnotation], 10, 64); err == nil {
			if err := deleteForgeRunner(m.h, m.scope, id); err != nil {
				log.FromContext(ctx).Error(err, "removing the runner of a removed pod", "pod", p.Name)
			}
		}
	}
	if len(candidates) > 0 {
		r.Recorder.Eventf(runner, nil, corev1.EventTypeNormal, "RunnersScaledDown", "Scale",
			"removed %d runner pods the job queue no longer needs", len(candidates))
	}
	return stuck, nil
}

// markPodsNotStarting sets Ready False while runner pods don't start: when
// pods were removed for not starting within idleTimeout, and after that
// while their replacements are still Pending, so a pod that can never
// start (a bad image, a node selector nothing matches) doesn't flap Ready
// each time it is replaced. pending is whether any of the Runner's pods is
// waiting to start. It reports whether it set the condition.
func (r *RunnerReconciler) markPodsNotStarting(runner *hyperv1.Runner, settings autoscalingSettings,
	stuck []*corev1.Pod, pending bool) bool {
	prev := meta.FindStatusCondition(runner.Status.Conditions, conditionReady)
	was := prev != nil && prev.Status == metav1.ConditionFalse && prev.Reason == reasonPodsNotStarting
	if len(stuck) == 0 {
		if !was || !pending {
			return false
		}
		// Keep the message about the pods removed.
		markCondition(runner, &runner.Status.Conditions, conditionReady, metav1.ConditionFalse,
			reasonPodsNotStarting, prev.Message)
		return true
	}
	msg := fmt.Sprintf("runner pod %s didn't start within %s (%s); it was replaced",
		stuck[0].Name, settings.idleTimeout, podStartProblem(stuck[0]))
	if len(stuck) > 1 {
		msg = fmt.Sprintf("%d runner pods, such as %s, didn't start within %s (%s); they were replaced",
			len(stuck), stuck[0].Name, settings.idleTimeout, podStartProblem(stuck[0]))
	}
	markCondition(runner, &runner.Status.Conditions, conditionReady, metav1.ConditionFalse, reasonPodsNotStarting, msg)
	if !was {
		r.Recorder.Eventf(runner, nil, corev1.EventTypeWarning, reasonPodsNotStarting, "Scale", "%s", msg)
	}
	return true
}

// podStartProblem says why a Pending pod hasn't started: why it isn't
// scheduled, or what a container is waiting on.
func podStartProblem(p *corev1.Pod) string {
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodScheduled && c.Status == corev1.ConditionFalse {
			return strings.TrimSuffix(c.Reason+": "+c.Message, ": ")
		}
	}
	for _, cs := range slices.Concat(p.Status.InitContainerStatuses, p.Status.ContainerStatuses) {
		w := cs.State.Waiting
		if w == nil || w.Reason == "" || w.Reason == "ContainerCreating" || w.Reason == "PodInitializing" {
			continue
		}
		return strings.TrimSuffix(cs.Name+": "+w.Reason+": "+w.Message, ": ")
	}
	return "still Pending"
}

// pruneEphemeralRegistrations removes the Runner's registrations whose pod
// is gone: a pod deleted before it took a job, or killed during one,
// leaves its runner listed offline, as do the StatefulSet's pods of a
// Runner that was Persistent. Runners that are busy are left.
func (r *RunnerReconciler) pruneEphemeralRegistrations(ctx context.Context, runner *hyperv1.Runner,
	m *managedRunner, f forgeInfo, q *forgeQueue) error {
	pods := &corev1.PodList{}
	if err := r.List(ctx, pods, client.InNamespace(runner.Namespace), ephemeralPodSelector(runner)); err != nil {
		return err
	}
	live := map[string]bool{}
	for i := range pods.Items {
		live[ephemeralRegistrationName(pods.Items[i].Name, runner.Namespace)] = true
	}
	return removeEphemeralRegistrations(m, f, runner, func(name string) bool {
		return live[name] || (q != nil && q.busyRunners[name])
	})
}

// removeEphemeralRegistrations deletes the offline registrations of the
// Runner's pods, ephemeral or left by its StatefulSet, for which keep is
// false.
func removeEphemeralRegistrations(m *managedRunner, f forgeInfo, runner *hyperv1.Runner, keep func(string) bool) error {
	registered, err := listForgeRunners(m.h, m.scope, f)
	if err != nil {
		return err
	}
	var errs []error
	for _, fr := range registered {
		_, persistent := runnerOrdinal(runner, m.scope, fr.Name)
		owned := persistent || ephemeralRegistration(runner, fr.Name)
		if !owned || fr.Status != offlineStatus || keep(fr.Name) {
			continue
		}
		if err := deleteForgeRunner(m.h, m.scope, fr.ID); err != nil {
			errs = append(errs, err)
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("removing runners: %v", errs)
	}
	return nil
}

// markJobsUnmatched sets JobsUnmatched, and records an event when queued
// jobs start matching no Runner.
func (r *RunnerReconciler) markJobsUnmatched(runner *hyperv1.Runner, m *managedRunner, unmatched int) {
	prev := meta.FindStatusCondition(runner.Status.Conditions, conditionJobsUnmatched)
	if unmatched == 0 {
		markCondition(runner, &runner.Status.Conditions, conditionJobsUnmatched, metav1.ConditionFalse, "AllMatched",
			"every queued job matches an Ephemeral Runner's labels")
		return
	}
	msg := fmt.Sprintf("%d queued jobs in %s match no Ephemeral Runner's labels", unmatched, m.scope)
	markCondition(runner, &runner.Status.Conditions, conditionJobsUnmatched, metav1.ConditionTrue, "NoMatchingRunner", msg)
	if prev == nil || prev.Status != metav1.ConditionTrue {
		r.Recorder.Eventf(runner, nil, corev1.EventTypeWarning, "NoMatchingRunner", "Scale", "%s", msg)
	}
}

// deleteEphemeralPods removes the pods of a Runner that is no longer
// Ephemeral; they finish their jobs first. They are always listed, not
// only when the status says the Runner was Ephemeral: a status write that
// failed would leave them taking jobs.
func (r *RunnerReconciler) deleteEphemeralPods(ctx context.Context, runner *hyperv1.Runner) error {
	pods := &corev1.PodList{}
	if err := r.List(ctx, pods, client.InNamespace(runner.Namespace), ephemeralPodSelector(runner)); err != nil {
		return err
	}
	for i := range pods.Items {
		p := &pods.Items[i]
		if metav1.IsControlledBy(p, runner) && p.DeletionTimestamp.IsZero() {
			if err := client.IgnoreNotFound(r.Delete(ctx, p)); err != nil {
				return err
			}
		}
	}
	forgetRunnerMetrics(runner)
	runner.Status.QueuedJobs, runner.Status.ActiveRunners, runner.Status.IdleRunners = 0, 0, 0
	meta.RemoveStatusCondition(&runner.Status.Conditions, conditionJobsUnmatched)
	return nil
}

// forgetRunnerMetrics drops a Runner's series, once it is no longer
// Ephemeral or is deleted.
func forgetRunnerMetrics(runner *hyperv1.Runner) {
	for _, s := range []string{"active", "idle"} {
		runnerPods.DeleteLabelValues(runner.Namespace, runner.Name, s)
	}
	runnerQueuedJobs.DeleteLabelValues(runner.Namespace, runner.Name)
}

// ephemeralTemplate renders an ephemeral runner pod from the Persistent
// one: the same containers, config and CA, a scratch volume in place of
// the StatefulSet's, and no restarts, so the pod ends with its job.
func ephemeralTemplate(runner *hyperv1.Runner, t runnerTarget, forgejo bool) (*corev1.PodTemplateSpec, error) {
	tmpl := runnerStatefulSet(runner, t).Spec.Template
	if err := applyRunnerConfig(runner, &tmpl, forgejo); err != nil {
		return nil, err
	}
	applyRunnerCA(t, &tmpl)
	tmpl.Labels = ephemeralPodLabels(runner)
	tmpl.Spec.RestartPolicy = corev1.RestartPolicyNever
	tmpl.Spec.Volumes = append(tmpl.Spec.Volumes, corev1.Volume{
		Name: dataVolume, VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}},
	})
	return &tmpl, nil
}

// ephemeralGiteaPod is a gitea-runner pod that registers as ephemeral:
// Gitea gives it one job and removes it when the job is done, and the
// runner exits.
func ephemeralGiteaPod(runner *hyperv1.Runner, t runnerTarget, name string) (*corev1.Pod, error) {
	tmpl, err := ephemeralTemplate(runner, t, false)
	if err != nil {
		return nil, err
	}
	c := &tmpl.Spec.Containers[0]
	c.Env = append(c.Env, corev1.EnvVar{Name: "GITEA_RUNNER_EPHEMERAL", Value: "1"})
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:        name,
			Namespace:   runner.Namespace,
			Labels:      tmpl.Labels,
			Annotations: tmpl.Annotations,
		},
		Spec: tmpl.Spec,
	}, nil
}

// ephemeralForgejoPod is a forgejo-runner pod that takes the job with
// handle, as the runner Forgejo created for it, and exits. --wait keeps it
// waiting while the job is held, for example by a concurrency group.
func ephemeralForgejoPod(runner *hyperv1.Runner, t runnerTarget, name, handle string,
	creds forgejoRunnerCredentials) (*corev1.Pod, error) {
	tmpl, err := ephemeralTemplate(runner, t, true)
	if err != nil {
		return nil, err
	}
	c := &tmpl.Spec.Containers[0]
	c.Image = defaultImage(forgejoRunnerImage)
	c.Command = []string{"forgejo-runner", "-c", runnerConfigDir + "/" + runnerConfigKey, "one-job",
		"--url", t.url, "--uuid", creds.UUID,
		"--token-url", "file://" + runnerTokenDir + "/" + runnerTokenKey,
		"--handle", handle, "--wait"}
	// The registration settings are gitea-runner's; forgejo-runner gets
	// its credentials above.
	c.Env = slices.DeleteFunc(c.Env, func(e corev1.EnvVar) bool {
		return strings.HasPrefix(e.Name, "GITEA_") || e.Name == "CONFIG_FILE"
	})
	c.VolumeMounts = append(c.VolumeMounts, corev1.VolumeMount{Name: "runner-token", MountPath: runnerTokenDir, ReadOnly: true})
	tmpl.Spec.Volumes = append(tmpl.Spec.Volumes, corev1.Volume{Name: "runner-token", VolumeSource: corev1.VolumeSource{
		Secret: &corev1.SecretVolumeSource{SecretName: runnerTokenSecretName(name)},
	}})
	annotations := maps.Clone(tmpl.Annotations)
	if annotations == nil {
		annotations = map[string]string{}
	}
	annotations[runnerHandleAnnotation] = handle
	annotations[runnerIDAnnotation] = strconv.FormatInt(creds.ID, 10)
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:        name,
			Namespace:   runner.Namespace,
			Labels:      tmpl.Labels,
			Annotations: annotations,
		},
		Spec: tmpl.Spec,
	}, nil
}
