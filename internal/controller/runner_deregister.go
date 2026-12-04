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
	"net/http"
	"regexp"
	"strconv"

	g "code.gitea.io/sdk/gitea"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"

	hyperv1 "hyperspike.io/gitea-operator/api/v1"
	hyperspikeClient "hyperspike.io/gitea-operator/internal/client"
)

// runnerFinalizer holds a Runner until its runners are removed from the org.
const runnerFinalizer = "runner.hyperspike.io/finalizer"

// errRunnerAPIUnsupported means the forge has no API to list and delete
// runners that the operator understands: Gitea before 1.25, and Forgejo.
var errRunnerAPIUnsupported = errors.New("the forge has no API to remove runners")

// runnerOrdinal returns the StatefulSet ordinal of a registered runner of
// runner. gitea-runner registers as <runner>-<n>.<namespace>; runners that
// registered before the namespace was added are <runner>-<n>, which an
// org-scoped Runner still claims. The admin API lists every runner on the
// instance, org and repository ones too, so an instance-wide Runner only
// claims the namespaced form.
func runnerOrdinal(runner *hyperv1.Runner, scope runnerScope, registered string) (int, bool) {
	suffix := `\.` + regexp.QuoteMeta(runner.Namespace)
	if scope.org != "" {
		suffix = `(?:` + suffix + `)?`
	}
	m := regexp.MustCompile(`^` + regexp.QuoteMeta(runner.Name) + `-(\d+)` + suffix + `$`).FindStringSubmatch(registered)
	if m == nil {
		return 0, false
	}
	n, err := strconv.Atoi(m[1])
	return n, err == nil
}

// pruneRunners removes the runner's registrations in scope whose ordinal
// is keep or higher, so replicas scaled away and a deleted Runner don't stay
// listed as offline, along with those its ephemeral pods left when it was
// Ephemeral. With onlyOffline, runners still connected are left: a pod
// being scaled away finishes its job first.
func pruneRunners(h *hyperspikeClient.Client, scope runnerScope, runner *hyperv1.Runner,
	keep int, onlyOffline bool) (int, error) {
	var stale []*g.ActionRunner
	for page := 1; ; page++ {
		res, resp, err := scope.list(h, page)
		if err != nil {
			// A forge that doesn't route the API, or answers it in another
			// shape (Forgejo's runner API returns a bare list), can't be
			// pruned through it.
			if resp == nil || resp.StatusCode == http.StatusNotFound ||
				resp.StatusCode == http.StatusMethodNotAllowed || resp.StatusCode == http.StatusOK {
				return 0, fmt.Errorf("%w: %w", errRunnerAPIUnsupported, err)
			}
			return 0, err
		}
		for _, ar := range res.Runners {
			n, ok := runnerOrdinal(runner, scope, ar.Name)
			owned := (ok && n >= keep) || ephemeralRegistration(runner, ar.Name)
			if !owned || (onlyOffline && ar.Status != offlineStatus) {
				continue
			}
			stale = append(stale, ar)
		}
		if len(res.Runners) < giteaPageSize {
			break
		}
	}
	var errs []error
	removed := 0
	for _, ar := range stale {
		resp, err := scope.delete(h, ar.ID)
		if err != nil && (resp == nil || resp.StatusCode != http.StatusNotFound) {
			errs = append(errs, fmt.Errorf("removing runner %s: %w", ar.Name, err))
			continue
		}
		removed++
	}
	return removed, errors.Join(errs...)
}

// finalizeRunner removes a deleted Runner's registrations from its org or
// instance, then releases the finalizer. Removing them is a courtesy: when
// the forge can't be reached or has no API for it, a Warning event says so
// and the Runner is released anyway, rather than held for something a
// person can do in the forge's settings. A remote forge's registrations
// are left to its admins.
func (r *RunnerReconciler) finalizeRunner(ctx context.Context, runner *hyperv1.Runner) error {
	if !controllerutil.ContainsFinalizer(runner, runnerFinalizer) {
		return nil
	}
	if runner.Spec.Remote == nil {
		r.removeRegistrations(ctx, runner)
	}
	forgetRunnerMetrics(runner)
	controllerutil.RemoveFinalizer(runner, runnerFinalizer)
	return r.Update(ctx, runner)
}

func (r *RunnerReconciler) removeRegistrations(ctx context.Context, runner *hyperv1.Runner) {
	m, _, err := r.resolveManagedRunner(ctx, runner)
	if err != nil || m == nil {
		log.FromContext(ctx).Info("can't reach the runner's forge; leaving its registrations", "error", err)
		return
	}
	if err := r.deleteRunnerWebhook(ctx, runner, m); err != nil {
		r.Recorder.Eventf(runner, nil, corev1.EventTypeWarning, "WebhookNotRemoved", "Delete",
			"remove the webhook %d from org %s: %v", runner.Status.WebhookID, m.scope.org, err)
	}
	if ephemeral(runner) {
		// The pods go with the Runner and finish their jobs, after which
		// the forge removes their runners; the offline ones go now, with
		// any its StatefulSet left when it was Persistent.
		f, err := detectForge(m.h)
		if err == nil {
			err = removeEphemeralRegistrations(m, f, runner, func(string) bool { return false })
		}
		if err != nil {
			r.Recorder.Eventf(runner, nil, corev1.EventTypeWarning, "RunnersNotRemoved", "Delete",
				"remove the offline runners named %s<id>.%s in the settings of %s: %v",
				ephemeralPodPrefix(runner), runner.Namespace, m.scope, err)
		}
		return
	}
	n, err := pruneRunners(m.h, m.scope, runner, 0, false)
	switch {
	case err != nil:
		r.Recorder.Eventf(runner, nil, corev1.EventTypeWarning, "RunnersNotRemoved", "Delete",
			"remove the runners named %s-<n>.%s in the settings of %s: %v", runner.Name, runner.Namespace, m.scope, err)
	case n > 0:
		r.Recorder.Eventf(runner, nil, corev1.EventTypeNormal, "RunnersRemoved", "Delete",
			"removed %d runners from %s", n, m.scope)
	}
}
