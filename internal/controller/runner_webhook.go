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
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	g "code.gitea.io/sdk/gitea"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"

	hyperv1 "hyperspike.io/gitea-operator/api/v1"
)

const (
	// runnerWebhookPath is where the forge delivers a Runner's webhook:
	// <path>/<namespace>/<name>.
	runnerWebhookPath = "/runners/"
	// runnerWebhookSecretKey is the key of <runner>-webhook holding the
	// secret the forge signs deliveries with.
	runnerWebhookSecretKey = "secret"
	// runnerWebhookMaxBody caps a delivery; job events are a few KiB.
	runnerWebhookMaxBody = 1 << 20
)

// runnerJobQueuedAnnotation is stamped on a Runner when its forge reports
// a queued job. The update has the Runner reconciled by whichever
// replica leads, and a stamp newer than the cached queue has it read
// again.
const runnerJobQueuedAnnotation = "hyperspike.io/job-queued"

// runnerWebhookEvents are the events that mean a job was queued: Gitea's
// workflow_job (action queued), and Forgejo's workflow_job_waiting.
var runnerWebhookEvents = map[string]bool{"workflow_job": true, "workflow_job_waiting": true}

func runnerWebhookSecretName(runner *hyperv1.Runner) string {
	return runner.Name + "-webhook"
}

// RunnerWebhookServer receives the forges' job events for Ephemeral
// Runners and has the Runner reconciled at once, instead of at its next
// poll. A delivery only triggers a reconcile, which reads the queue
// itself, so a lost event costs nothing; deliveries must still carry the
// Runner's signature. It runs on every replica: it stamps the Runner,
// which the leader watches.
type RunnerWebhookServer struct {
	// Client stamps Runners.
	Client client.Client
	// Reader reads Runners and their webhook Secrets from the API server.
	Reader client.Reader
	// Addr is the address the server listens on.
	Addr string
}

// NeedLeaderElection runs the server on every replica, since the Service
// sends deliveries to any of them.
func (s *RunnerWebhookServer) NeedLeaderElection() bool { return false }

// Start serves until ctx is done.
func (s *RunnerWebhookServer) Start(ctx context.Context) error {
	srv := &http.Server{
		Addr:              s.Addr,
		Handler:           s,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
	errs := make(chan error, 1)
	go func() { errs <- srv.ListenAndServe() }()
	select {
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return srv.Shutdown(shutdown) //nolint:contextcheck // ctx is already done
	case err := <-errs:
		return err
	}
}

func (s *RunnerWebhookServer) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	logger := log.FromContext(req.Context()).WithName("runner-webhook")
	if req.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	ns, name, ok := strings.Cut(strings.TrimPrefix(req.URL.Path, runnerWebhookPath), "/")
	if !strings.HasPrefix(req.URL.Path, runnerWebhookPath) || !ok || ns == "" || name == "" || strings.Contains(name, "/") {
		http.NotFound(w, req)
		return
	}
	body, err := io.ReadAll(io.LimitReader(req.Body, runnerWebhookMaxBody))
	if err != nil {
		http.Error(w, "reading the body", http.StatusBadRequest)
		return
	}
	key := types.NamespacedName{Namespace: ns, Name: name}
	runner := &hyperv1.Runner{}
	secret := &corev1.Secret{}
	if err := s.Reader.Get(req.Context(), key, runner); err != nil {
		http.NotFound(w, req)
		return
	}
	err = s.Reader.Get(req.Context(), types.NamespacedName{Namespace: ns, Name: runnerWebhookSecretName(runner)}, secret)
	if err != nil || !validSignature(secret.Data[runnerWebhookSecretKey], body, req.Header.Get("X-Gitea-Signature")) {
		// The same answer whether the Runner has no webhook or the
		// signature is wrong.
		http.Error(w, "invalid signature", http.StatusUnauthorized)
		return
	}
	if !runnerWebhookEvents[req.Header.Get("X-Gitea-Event")] {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	patch := client.MergeFrom(runner.DeepCopy())
	if runner.Annotations == nil {
		runner.Annotations = map[string]string{}
	}
	runner.Annotations[runnerJobQueuedAnnotation] = time.Now().UTC().Format(time.RFC3339Nano)
	if err := s.Client.Patch(req.Context(), runner, patch); err != nil {
		// The forge retries nothing, but the poll finds the job.
		logger.Error(err, "stamping a Runner with a queued job", "runner", key)
		http.Error(w, "stamping the Runner", http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

// validSignature checks the HMAC-SHA256 of body the forge sends, hex
// encoded, in X-Gitea-Signature (Forgejo sends it too).
func validSignature(secret, body []byte, signature string) bool {
	if len(secret) == 0 || signature == "" {
		return false
	}
	want, err := hex.DecodeString(signature)
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, secret)
	mac.Write(body)
	return hmac.Equal(mac.Sum(nil), want)
}

// runnerWebhookURL is where the forge delivers runner's events.
func (r *RunnerReconciler) runnerWebhookURL(runner *hyperv1.Runner) string {
	return strings.TrimSuffix(r.WebhookURL, "/") + runnerWebhookPath + runner.Namespace + "/" + runner.Name
}

// wantsWebhook reports whether runner should have a webhook: an Ephemeral
// Runner of an org, when the operator's webhook server is enabled. The
// forges don't send job events to instance-wide (system) webhooks.
func (r *RunnerReconciler) wantsWebhook(runner *hyperv1.Runner, m *managedRunner) bool {
	return r.WebhookURL != "" && ephemeral(runner) && runner.DeletionTimestamp.IsZero() && m != nil && m.scope.org != ""
}

// reconcileRunnerWebhook creates the org webhook that tells the operator
// when a job is queued, with a secret of its own, or removes it when the
// Runner no longer wants one. Failing to is reported, not fatal: the poll
// still finds the jobs.
func (r *RunnerReconciler) reconcileRunnerWebhook(ctx context.Context, runner *hyperv1.Runner, m *managedRunner, f forgeInfo) {
	if err := r.syncRunnerWebhook(ctx, runner, m, f); err != nil {
		log.FromContext(ctx).Error(err, "keeping the Runner's org webhook")
		r.Recorder.Eventf(runner, nil, corev1.EventTypeWarning, "WebhookFailed", "Reconcile",
			"the org webhook for queued jobs: %v; the queue is still polled", err)
	}
}

func (r *RunnerReconciler) syncRunnerWebhook(ctx context.Context, runner *hyperv1.Runner, m *managedRunner, f forgeInfo) error {
	if !r.wantsWebhook(runner, m) {
		return r.deleteRunnerWebhook(ctx, runner, m)
	}
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: runnerWebhookSecretName(runner), Namespace: runner.Namespace}}
	if _, err := controllerutil.CreateOrUpdate(ctx, r.Client, secret, func() error {
		secret.Labels = labels(runner.Name)
		if len(secret.Data[runnerWebhookSecretKey]) == 0 {
			buf := make([]byte, 32)
			if _, err := rand.Read(buf); err != nil {
				return err
			}
			secret.Data = map[string][]byte{runnerWebhookSecretKey: []byte(hex.EncodeToString(buf))}
			// A new secret needs a new webhook.
			runner.Status.WebhookID = 0
		}
		return controllerutil.SetControllerReference(runner, secret, r.Scheme)
	}); err != nil {
		return fmt.Errorf("webhook secret: %w", err)
	}
	if runner.Status.WebhookID != 0 {
		return nil
	}
	url := r.runnerWebhookURL(runner)
	// A webhook left by an earlier attempt, whose id wasn't recorded, has
	// a secret the operator can't read back: replace it.
	hooks, _, err := m.h.ListOrgHooks(m.scope.org, g.ListHooksOptions{ListOptions: g.ListOptions{PageSize: giteaPageSize}})
	if err != nil {
		return fmt.Errorf("listing the org's webhooks: %w", err)
	}
	for _, h := range hooks {
		if h.URL == url || h.Config["url"] == url {
			if resp, err := m.h.DeleteOrgHook(m.scope.org, h.ID); err != nil && !isNotFound(resp) {
				return fmt.Errorf("replacing webhook %d: %w", h.ID, err)
			}
		}
	}
	hookType, events := g.HookTypeGitea, []string{"workflow_job"}
	if f.forgejo {
		hookType, events = g.HookType("forgejo"), []string{"workflow_job_waiting"}
	}
	hook, _, err := m.h.CreateOrgHook(m.scope.org, g.CreateHookOption{
		Type:   hookType,
		Active: true,
		Events: events,
		Config: map[string]string{
			"url":          url,
			"content_type": "json",
			"secret":       string(secret.Data[runnerWebhookSecretKey]),
		},
	})
	if err != nil {
		return fmt.Errorf("creating the org webhook: %w", err)
	}
	runner.Status.WebhookID = hook.ID
	r.Recorder.Eventf(runner, nil, corev1.EventTypeNormal, "WebhookCreated", "Reconcile",
		"org %s tells the operator when a job is queued, through webhook %d", m.scope.org, hook.ID)
	return nil
}

// deleteRunnerWebhook removes the Runner's org webhook and its secret.
func (r *RunnerReconciler) deleteRunnerWebhook(ctx context.Context, runner *hyperv1.Runner, m *managedRunner) error {
	if id := runner.Status.WebhookID; id != 0 && m != nil && m.scope.org != "" {
		if resp, err := m.h.DeleteOrgHook(m.scope.org, id); err != nil && !isNotFound(resp) {
			return fmt.Errorf("deleting webhook %d: %w", id, err)
		}
		runner.Status.WebhookID = 0
	}
	secret := &corev1.Secret{}
	err := r.Get(ctx, types.NamespacedName{Name: runnerWebhookSecretName(runner), Namespace: runner.Namespace}, secret)
	if err == nil && metav1.IsControlledBy(secret, runner) {
		return client.IgnoreNotFound(r.Delete(ctx, secret))
	}
	return client.IgnoreNotFound(err)
}

// errNoWebhookURL is returned when the webhook server is enabled without
// the URL the forges reach it at.
var errNoWebhookURL = errors.New("--runner-webhook-url is required with --runner-webhook-bind-address")

// WebhookHost is the host of url, for the forges' webhook allowlist.
func WebhookHost(url string) (string, error) {
	if url == "" {
		return "", errNoWebhookURL
	}
	_, rest, ok := strings.Cut(url, "://")
	if !ok {
		return "", fmt.Errorf("runner webhook URL %q has no scheme", url)
	}
	host, _, _ := strings.Cut(rest, "/")
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	return host, nil
}
