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
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	hyperv1 "hyperspike.io/gitea-operator/api/v1"
	hyperspikeClient "hyperspike.io/gitea-operator/internal/client"
)

// forgeInfo is which forge a managed Runner's runners register with, and
// whether it can run ephemeral runners: Gitea from 1.26.2, the oldest the
// gitea/runner image registers with (1.25 lists queued jobs); Forgejo from
// 15, which creates ephemeral runners over REST.
type forgeInfo struct {
	forgejo   bool
	version   string
	ephemeral bool
}

// detectForge asks the forge for its version. Forgejo reports its own
// version with the Gitea version it is compatible with appended, as
// "17.0.2+gitea-1.22.0".
func detectForge(h *hyperspikeClient.Client) (forgeInfo, error) {
	v, _, err := h.ServerVersion()
	if err != nil {
		return forgeInfo{}, fmt.Errorf("reading the forge's version: %w", err)
	}
	f := forgeInfo{forgejo: strings.Contains(v, "+gitea-"), version: v}
	major, minor, patch := versionParts(v)
	switch {
	case f.forgejo:
		f.ephemeral = major >= 15
	default:
		// Gitea numbered its releases 1.x until 1.27, then 28 and on.
		f.ephemeral = major > 1 || (major == 1 && (minor > 26 || (minor == 26 && patch >= 2)))
	}
	return f, nil
}

// versionParts parses the major, minor and patch numbers of a version such
// as "v1.27.3", "28.4.0" or "17.0.2+gitea-1.22.0"; unparsable parts are 0.
func versionParts(v string) (major, minor, patch int) {
	v = strings.TrimPrefix(v, "v")
	if i := strings.IndexAny(v, "+-"); i >= 0 {
		v = v[:i]
	}
	parts := strings.Split(v, ".")
	nums := make([]int, 3)
	for i := 0; i < len(parts) && i < len(nums); i++ {
		nums[i], _ = strconv.Atoi(parts[i])
	}
	return nums[0], nums[1], nums[2]
}

// queuedJob is a job waiting for a runner.
type queuedJob struct {
	id     int64
	labels []string
	// handle names the job attempt on Forgejo, which a runner can ask for.
	handle string
}

// forgeQueue is a scope's Actions queue: the jobs waiting for a runner,
// and which runners are busy.
type forgeQueue struct {
	queued []queuedJob
	// busyRunners are the names of runners running a job (Gitea).
	busyRunners map[string]bool
	// runningHandles are the handles of jobs a runner has taken (Forgejo).
	runningHandles map[string]bool
	// waitingHandles are the handles of jobs still waiting (Forgejo).
	waitingHandles map[string]bool
}

// scopePrefix is the API path a scope's Actions endpoints hang off.
func (s runnerScope) prefix() string {
	if s.org == "" {
		return "/api/v1/admin"
	}
	return "/api/v1/orgs/" + s.org
}

// queueCacheTTL is how long a scope's queue is reused, so Runners sharing
// an org, reconciled one after another, read it once.
const queueCacheTTL = 5 * time.Second

type cachedQueue struct {
	q   *forgeQueue
	at  time.Time
	err error
}

var (
	queueCacheMu sync.Mutex
	queueCache   = map[string]cachedQueue{}
)

// readQueue returns the scope's queue, from a cache shared by the Runners
// polling it, unless the cached copy is older than notBefore: a job the
// forge reported queued since.
func readQueue(h *hyperspikeClient.Client, scope runnerScope, f forgeInfo, notBefore time.Time) (*forgeQueue, error) {
	key := scope.key(h.URL())
	queueCacheMu.Lock()
	c, ok := queueCache[key]
	queueCacheMu.Unlock()
	if ok && time.Since(c.at) < queueCacheTTL && !c.at.Before(notBefore) {
		return c.q, c.err
	}
	var q *forgeQueue
	var err error
	if f.forgejo {
		q, err = readForgejoQueue(h, scope)
	} else {
		q, err = readGiteaQueue(h, scope)
	}
	queueCacheMu.Lock()
	queueCache[key] = cachedQueue{q: q, at: time.Now(), err: err}
	queueCacheMu.Unlock()
	return q, err
}

// forgetQueue drops a scope's cached queue, after the operator changed
// what is running on it.
func forgetQueue(h *hyperspikeClient.Client, scope runnerScope) {
	queueCacheMu.Lock()
	delete(queueCache, scope.key(h.URL()))
	queueCacheMu.Unlock()
}

// getForgeJSON GETs path on the forge and decodes the answer into out.
func getForgeJSON(h *hyperspikeClient.Client, path string, out any) error {
	resp, err := h.GetJSON(h.URL() + path)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s: %s: %s", path, resp.Status, strings.TrimSpace(string(body)))
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("decoding %s: %w", path, err)
	}
	return nil
}

// giteaJob is a job in Gitea's Actions jobs list. Gitea's "queued" status
// is a job waiting for a runner; "waiting" and "pending" are jobs blocked
// on others.
type giteaJob struct {
	ID         int64    `json:"id"`
	Labels     []string `json:"labels"`
	RunnerName string   `json:"runner_name"`
}

// giteaJobsPageSize is the page size for Gitea's jobs list.
const giteaJobsPageSize = 50

// readGiteaJobs reads every page of the scope's jobs with status. It stops
// at total_count rather than at a short page, since Gitea caps a page at
// its MAX_RESPONSE_ITEMS, which may be below the limit asked for.
func readGiteaJobs(h *hyperspikeClient.Client, scope runnerScope, status string) ([]giteaJob, error) {
	var jobs []giteaJob
	for page := 1; ; page++ {
		var out struct {
			Jobs       []giteaJob `json:"jobs"`
			TotalCount int64      `json:"total_count"`
		}
		path := fmt.Sprintf("%s/actions/jobs?status=%s&page=%d&limit=%d", scope.prefix(), status, page, giteaJobsPageSize)
		if err := getForgeJSON(h, path, &out); err != nil {
			return nil, err
		}
		jobs = append(jobs, out.Jobs...)
		if len(out.Jobs) == 0 || int64(len(jobs)) >= out.TotalCount {
			return jobs, nil
		}
	}
}

func readGiteaQueue(h *hyperspikeClient.Client, scope runnerScope) (*forgeQueue, error) {
	queued, err := readGiteaJobs(h, scope, "queued")
	if err != nil {
		return nil, err
	}
	running, err := readGiteaJobs(h, scope, "in_progress")
	if err != nil {
		return nil, err
	}
	q := &forgeQueue{busyRunners: map[string]bool{}}
	for _, j := range queued {
		q.queued = append(q.queued, queuedJob{id: j.ID, labels: j.Labels})
	}
	for _, j := range running {
		if j.RunnerName != "" {
			q.busyRunners[j.RunnerName] = true
		}
	}
	return q, nil
}

// forgejoJob is a job in Forgejo's runner jobs list, which holds the jobs
// waiting for a runner and the ones running.
type forgejoJob struct {
	ID     int64    `json:"id"`
	Handle string   `json:"handle"`
	RunsOn []string `json:"runs_on"`
	TaskID int64    `json:"task_id"`
	Status string   `json:"status"`
}

func readForgejoQueue(h *hyperspikeClient.Client, scope runnerScope) (*forgeQueue, error) {
	var jobs []forgejoJob
	if err := getForgeJSON(h, scope.prefix()+"/actions/runners/jobs", &jobs); err != nil {
		return nil, err
	}
	q := &forgeQueue{runningHandles: map[string]bool{}, waitingHandles: map[string]bool{}}
	for _, j := range jobs {
		if j.TaskID != 0 {
			q.runningHandles[j.Handle] = true
			continue
		}
		q.waitingHandles[j.Handle] = true
		q.queued = append(q.queued, queuedJob{id: j.ID, labels: j.RunsOn, handle: j.Handle})
	}
	return q, nil
}

// runnerLabelNames are the names of a Runner's labels, which jobs' runs-on
// match: "ubuntu-latest:docker://node:20" is "ubuntu-latest".
func runnerLabelNames(runner *hyperv1.Runner) []string {
	names := make([]string, 0, len(runner.Spec.Labels))
	for _, l := range runner.Spec.Labels {
		name, _, _ := strings.Cut(l, ":")
		names = append(names, name)
	}
	return names
}

// jobCandidate is an Ephemeral Runner that queued jobs can be assigned to.
type jobCandidate struct {
	key    string
	labels []string
}

// assignJobs gives each queued job to exactly one candidate whose labels
// include all of the job's, so Runners sharing a queue don't each start a
// pod for the same job: the candidate with the fewest labels, the most
// specific fit, and then the first by key. Jobs no candidate matches are
// counted in unmatched.
func assignJobs(jobs []queuedJob, candidates []jobCandidate) (assigned map[string][]queuedJob, unmatched int) {
	sorted := slices.Clone(candidates)
	slices.SortFunc(sorted, func(a, b jobCandidate) int {
		if d := len(a.labels) - len(b.labels); d != 0 {
			return d
		}
		return strings.Compare(a.key, b.key)
	})
	assigned = map[string][]queuedJob{}
	for _, j := range jobs {
		matched := false
		for _, c := range sorted {
			if labelsCover(c.labels, j.labels) {
				assigned[c.key] = append(assigned[c.key], j)
				matched = true
				break
			}
		}
		if !matched {
			unmatched++
		}
	}
	return assigned, unmatched
}

// labelsCover reports whether have includes every label in want, as the
// forges match runs-on, ignoring case.
func labelsCover(have, want []string) bool {
	for _, w := range want {
		if !slices.ContainsFunc(have, func(h string) bool { return strings.EqualFold(h, w) }) {
			return false
		}
	}
	return true
}

// forgeRunner is a runner registered in a scope.
type forgeRunner struct {
	ID     int64  `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"`
}

// listForgeRunners lists the runners registered in scope. Gitea answers in
// pages of {runners, total_count}; Forgejo with a bare list.
func listForgeRunners(h *hyperspikeClient.Client, scope runnerScope, f forgeInfo) ([]forgeRunner, error) {
	path := scope.prefix() + "/actions/runners"
	if f.forgejo {
		var runners []forgeRunner
		err := getForgeJSON(h, path, &runners)
		return runners, err
	}
	var all []forgeRunner
	for page := 1; ; page++ {
		var out struct {
			Runners    []forgeRunner `json:"runners"`
			TotalCount int64         `json:"total_count"`
		}
		if err := getForgeJSON(h, fmt.Sprintf("%s?page=%d&limit=%d", path, page, giteaPageSize), &out); err != nil {
			return nil, err
		}
		all = append(all, out.Runners...)
		if len(out.Runners) == 0 || int64(len(all)) >= out.TotalCount {
			return all, nil
		}
	}
}

// deleteForgeRunner removes a runner from scope; one already gone is fine.
func deleteForgeRunner(h *hyperspikeClient.Client, scope runnerScope, id int64) error {
	path := fmt.Sprintf("%s/actions/runners/%d", scope.prefix(), id)
	req, err := http.NewRequest(http.MethodDelete, h.URL()+path, nil)
	if err != nil {
		return err
	}
	resp, err := h.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 && resp.StatusCode != http.StatusNotFound {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("DELETE %s: %s: %s", path, resp.Status, strings.TrimSpace(string(body)))
	}
	return nil
}

// forgejoRunnerCredentials is what Forgejo returns for a runner created
// over REST: the token is shown only then.
type forgejoRunnerCredentials struct {
	ID    int64  `json:"id"`
	UUID  string `json:"uuid"`
	Token string `json:"token"`
}

// createForgejoRunner registers an ephemeral runner named name in scope,
// which takes one job and is then removed by Forgejo.
func createForgejoRunner(h *hyperspikeClient.Client, scope runnerScope, name string) (forgejoRunnerCredentials, error) {
	var out forgejoRunnerCredentials
	body, err := json.Marshal(map[string]any{"name": name, "ephemeral": true})
	if err != nil {
		return out, err
	}
	path := scope.prefix() + "/actions/runners"
	resp, err := h.Post(h.URL()+path, "application/json", bytes.NewReader(body))
	if err != nil {
		return out, err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return out, err
	}
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		return out, fmt.Errorf("POST %s: %s: %s", path, resp.Status, strings.TrimSpace(string(raw)))
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return out, fmt.Errorf("decoding the runner Forgejo created: %w", err)
	}
	if out.UUID == "" || out.Token == "" {
		return out, fmt.Errorf("forgejo returned no runner credentials from %s", path)
	}
	return out, nil
}
