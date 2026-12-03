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
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	g "code.gitea.io/sdk/gitea"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	hyperv1 "hyperspike.io/gitea-operator/api/v1"
)

// hookTarget is the owner of webhooks: a repository or an org.
type hookTarget interface {
	listHooks(opt g.ListHooksOptions) ([]*g.Hook, *g.Response, error)
	createHook(opt g.CreateHookOption) (*g.Hook, *g.Response, error)
	editHook(id int64, opt g.EditHookOption) (*g.Response, error)
	deleteHook(id int64) (*g.Response, error)
}

type repoHooks struct {
	h           *g.Client
	owner, repo string
}

func (t repoHooks) listHooks(opt g.ListHooksOptions) ([]*g.Hook, *g.Response, error) {
	return t.h.ListRepoHooks(t.owner, t.repo, opt)
}
func (t repoHooks) createHook(opt g.CreateHookOption) (*g.Hook, *g.Response, error) {
	return t.h.CreateRepoHook(t.owner, t.repo, opt)
}
func (t repoHooks) editHook(id int64, opt g.EditHookOption) (*g.Response, error) {
	return t.h.EditRepoHook(t.owner, t.repo, id, opt)
}
func (t repoHooks) deleteHook(id int64) (*g.Response, error) {
	return t.h.DeleteRepoHook(t.owner, t.repo, id)
}

type orgHooks struct {
	h   *g.Client
	org string
}

func (t orgHooks) listHooks(opt g.ListHooksOptions) ([]*g.Hook, *g.Response, error) {
	return t.h.ListOrgHooks(t.org, opt)
}
func (t orgHooks) createHook(opt g.CreateHookOption) (*g.Hook, *g.Response, error) {
	return t.h.CreateOrgHook(t.org, opt)
}
func (t orgHooks) editHook(id int64, opt g.EditHookOption) (*g.Response, error) {
	return t.h.EditOrgHook(t.org, id, opt)
}
func (t orgHooks) deleteHook(id int64) (*g.Response, error) {
	return t.h.DeleteOrgHook(t.org, id)
}

// webhook is a spec webhook with its defaults filled in.
type webhook struct {
	hyperv1.Webhook
	secret string
	// secretSource changes when the secret does (see secretValue).
	secretSource string
}

func (w *webhook) hookType() string {
	if w.Type == "" {
		return "gitea"
	}
	return w.Type
}

func (w *webhook) contentType() string {
	if w.ContentType == "" {
		return "json"
	}
	return w.ContentType
}

func (w *webhook) events() []string {
	if len(w.Events) == 0 {
		return []string{"push"}
	}
	return w.Events
}

func (w *webhook) active() bool {
	return w.Active == nil || *w.Active
}

func (w *webhook) config() map[string]string {
	cfg := map[string]string{"url": w.URL, "content_type": w.contentType()}
	if w.secret != "" {
		cfg["secret"] = w.secret
	}
	return cfg
}

// specHash identifies the hook's settings, so an edit is sent only when they
// change. The forge returns a hook's events expanded (pull_request becomes
// pull_request, pull_request_assign, ...), so they can't be compared with
// the spec directly.
func (w *webhook) specHash() string {
	b, _ := json.Marshal([]any{w.hookType(), w.contentType(), w.events(), w.BranchFilter, w.active()})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}

// applied is what WebhookStatus.Applied records.
func (w *webhook) applied() string {
	return w.specHash() + "/" + w.secretSource
}

// drifted reports whether the forge's hook was changed outside the
// operator in a way the forge reports faithfully.
func (w *webhook) drifted(h *g.Hook) bool {
	if h.Config["url"] != w.URL || h.Active != w.active() || h.BranchFilter != w.BranchFilter {
		return true
	}
	switch w.hookType() {
	case "gitea", "forgejo", "gogs":
		return h.Config["content_type"] != w.contentType()
	}
	return false
}

// listAllHooks lists every hook of target.
func listAllHooks(target hookTarget) ([]*g.Hook, error) {
	var all []*g.Hook
	for page := 1; ; page++ {
		batch, _, err := target.listHooks(g.ListHooksOptions{ListOptions: g.ListOptions{Page: page, PageSize: giteaPageSize}})
		if err != nil {
			return nil, fmt.Errorf("listing webhooks: %w", err)
		}
		all = append(all, batch...)
		if len(batch) < giteaPageSize {
			return all, nil
		}
	}
}

// syncWebhooks brings target's webhooks in line with spec, recording the
// ones it manages in *status. A hook is found by the id recorded for its
// url, or, when none is recorded, adopted from a forge hook with the same
// url and type, so a lost status doesn't duplicate hooks. Hooks the
// operator created that the spec drops are deleted; others are left alone.
func syncWebhooks(ctx context.Context, c client.Reader, ns string, target hookTarget,
	spec []hyperv1.Webhook, status *[]hyperv1.WebhookStatus) error {
	if len(spec) == 0 && len(*status) == 0 {
		return nil
	}
	hooks, err := listAllHooks(target)
	if err != nil {
		return err
	}
	byID := map[int64]*g.Hook{}
	for _, h := range hooks {
		byID[h.ID] = h
	}

	var errs []error
	for _, s := range spec {
		w := &webhook{Webhook: s}
		if s.SecretRef != nil {
			if w.secret, w.secretSource, err = secretValue(ctx, c, ns, *s.SecretRef); err != nil {
				errs = append(errs, fmt.Errorf("webhook %s: %w", s.URL, err))
				continue
			}
		}
		i := slices.IndexFunc(*status, func(x hyperv1.WebhookStatus) bool { return x.URL == s.URL })
		var st hyperv1.WebhookStatus
		if i >= 0 {
			st = (*status)[i]
		} else {
			st = hyperv1.WebhookStatus{URL: s.URL}
		}
		if err := syncWebhook(target, w, &st, byID, hooks); err != nil {
			errs = append(errs, fmt.Errorf("webhook %s: %w", s.URL, err))
		}
		if st.ID == 0 {
			continue
		}
		if i >= 0 {
			(*status)[i] = st
		} else {
			*status = append(*status, st)
		}
	}

	*status = slices.DeleteFunc(*status, func(x hyperv1.WebhookStatus) bool {
		if slices.ContainsFunc(spec, func(s hyperv1.Webhook) bool { return s.URL == x.URL }) {
			return false
		}
		if resp, err := target.deleteHook(x.ID); err != nil && !isNotFound(resp) {
			errs = append(errs, fmt.Errorf("deleting webhook %s: %w", x.URL, err))
			return false
		}
		return true
	})
	if len(*status) == 0 {
		*status = nil
	}
	return errors.Join(errs...)
}

// syncWebhook creates, edits or replaces one hook, updating st. The forge
// can't change a hook's type, and doesn't reliably update its secret on an
// edit, so either change replaces the hook.
func syncWebhook(target hookTarget, w *webhook, st *hyperv1.WebhookStatus, byID map[int64]*g.Hook, hooks []*g.Hook) error {
	existing := byID[st.ID]
	if existing == nil {
		st.ID, st.Applied = 0, ""
		for _, h := range hooks {
			if h.Config["url"] == w.URL && h.Type == w.hookType() {
				existing, st.ID = h, h.ID
				break
			}
		}
	}
	if existing != nil && (existing.Type != w.hookType() || secretChanged(st.Applied, w.secretSource)) {
		if resp, err := target.deleteHook(existing.ID); err != nil && !isNotFound(resp) {
			return fmt.Errorf("replacing: %w", err)
		}
		existing, st.ID, st.Applied = nil, 0, ""
	}
	if existing == nil {
		created, _, err := target.createHook(g.CreateHookOption{
			Type:         g.HookType(w.hookType()),
			Config:       w.config(),
			Events:       w.events(),
			BranchFilter: w.BranchFilter,
			Active:       w.active(),
		})
		if err != nil {
			return fmt.Errorf("creating: %w", err)
		}
		st.ID, st.Applied = created.ID, w.applied()
		return nil
	}
	if st.Applied == w.applied() && !w.drifted(existing) {
		return nil
	}
	if _, err := target.editHook(existing.ID, g.EditHookOption{
		Config:       w.config(),
		Events:       w.events(),
		BranchFilter: w.BranchFilter,
		Active:       new(w.active()),
	}); err != nil {
		return fmt.Errorf("editing: %w", err)
	}
	st.Applied = w.applied()
	return nil
}

// secretChanged reports whether the secret a hook was last written with,
// recorded in applied, differs from source. An adopted hook, with nothing
// recorded, is given the spec's secret.
func secretChanged(applied, source string) bool {
	if applied == "" {
		return source != ""
	}
	_, prev, _ := strings.Cut(applied, "/")
	return prev != source
}

// webhookSecretRefs lists the Secret keys webhooks read.
func webhookSecretRefs(hooks []hyperv1.Webhook) []*corev1.SecretKeySelector {
	var refs []*corev1.SecretKeySelector
	for i := range hooks {
		if hooks[i].SecretRef != nil {
			refs = append(refs, hooks[i].SecretRef)
		}
	}
	return refs
}
