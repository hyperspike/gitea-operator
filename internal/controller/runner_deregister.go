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

// errRunnerAPIUnsupported means the forge has no API to list and delete an
// org's runners: Gitea before 1.25, and Forgejo releases without it.
var errRunnerAPIUnsupported = errors.New("the forge has no API to remove an org's runners")

// runnerOrdinal returns the StatefulSet ordinal of a registered runner of
// runner: act_runner registers under its pod's hostname, <runner>-<n>.
func runnerOrdinal(runner *hyperv1.Runner, registered string) (int, bool) {
	m := regexp.MustCompile(`^` + regexp.QuoteMeta(runner.Name) + `-(\d+)$`).FindStringSubmatch(registered)
	if m == nil {
		return 0, false
	}
	n, err := strconv.Atoi(m[1])
	return n, err == nil
}

// pruneRunners removes the runner's registrations from its org whose ordinal
// is keep or higher, so replicas scaled away and a deleted Runner don't stay
// listed as offline. With onlyOffline, runners still connected are left: a
// pod being scaled away finishes its job first.
func pruneRunners(h *hyperspikeClient.Client, org *hyperv1.Org, runner *hyperv1.Runner,
	keep int, onlyOffline bool) (int, error) {
	var stale []*g.ActionRunner
	for page := 1; ; page++ {
		res, resp, err := h.ListOrgActionRunners(org.GiteaName(), g.ListActionRunnersOptions{
			ListOptions: g.ListOptions{Page: page, PageSize: giteaPageSize},
		})
		if err != nil {
			if resp == nil || resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed {
				return 0, fmt.Errorf("%w: %w", errRunnerAPIUnsupported, err)
			}
			return 0, err
		}
		for _, ar := range res.Runners {
			n, ok := runnerOrdinal(runner, ar.Name)
			if !ok || n < keep || (onlyOffline && ar.Status != "offline") {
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
		resp, err := h.DeleteOrgActionRunner(org.GiteaName(), ar.ID)
		if err != nil && (resp == nil || resp.StatusCode != http.StatusNotFound) {
			errs = append(errs, fmt.Errorf("removing runner %s: %w", ar.Name, err))
			continue
		}
		removed++
	}
	return removed, errors.Join(errs...)
}

// finalizeRunner removes a deleted Runner's registrations from its org, then
// releases the finalizer. Removing them is a courtesy: when the forge can't
// be reached or has no API for it, a Warning event says so and the Runner is
// released anyway, rather than held for something a person can do in the
// org's settings.
func (r *RunnerReconciler) finalizeRunner(ctx context.Context, runner *hyperv1.Runner) error {
	if !controllerutil.ContainsFinalizer(runner, runnerFinalizer) {
		return nil
	}
	h, _, org, err := hyperspikeClient.BuildFromOrg(ctx, r.Client, runner.Spec.Org, runner.Namespace)
	switch {
	case err != nil || h == nil:
		log.FromContext(ctx).Info("can't reach the runner's forge; leaving its registrations", "error", err)
	default:
		if n, err := pruneRunners(h, org, runner, 0, false); err != nil {
			r.Recorder.Eventf(runner, nil, corev1.EventTypeWarning, "RunnersNotRemoved", "Delete",
				"remove the runners named %s-<n> in org %s's settings: %v", runner.Name, org.GiteaName(), err)
		} else if n > 0 {
			r.Recorder.Eventf(runner, nil, corev1.EventTypeNormal, "RunnersRemoved", "Delete",
				"removed %d runners from org %s", n, org.GiteaName())
		}
	}
	controllerutil.RemoveFinalizer(runner, runnerFinalizer)
	return r.Update(ctx, runner)
}
