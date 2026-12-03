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
	"slices"
	"strings"

	g "code.gitea.io/sdk/gitea"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	hyperv1 "hyperspike.io/gitea-operator/api/v1"
)

// repoSettings syncs a repository's topics, collaborators, branch
// protections, deploy keys, labels, webhooks and Actions settings.
type repoSettings struct {
	c     client.Reader
	h     *g.Client
	owner string
	// ownerIsUser is set when a user, not an org, owns the repository; the
	// forge has no teams to allow then.
	ownerIsUser bool
	name        string
	repo        *hyperv1.Repo
}

// sync applies every setting, recording what the operator created in the
// Repo's status. A failing setting doesn't stop the others.
func (s *repoSettings) sync(ctx context.Context) error {
	m := s.repo.Status.Managed
	if m == nil {
		m = &hyperv1.RepoManagedStatus{}
	}
	errs := []error{
		s.syncTopics(m),
		s.syncCollaborators(m),
		s.syncBranchProtections(m),
		s.syncDeployKeys(ctx, m),
		s.syncLabels(m),
		syncWebhooks(ctx, s.c, s.repo.Namespace, repoHooks{h: s.h, owner: s.owner, repo: s.name},
			s.repo.Spec.Webhooks, &m.Webhooks),
		syncActions(ctx, s.c, s.repo.Namespace, repoActions{h: s.h, owner: s.owner, repo: s.name},
			s.repo.Spec.Actions, &s.repo.Status.Actions),
	}
	if len(m.Topics)+len(m.Collaborators)+len(m.BranchProtections)+len(m.DeployKeys)+len(m.Labels)+len(m.Webhooks) == 0 {
		m = nil
	}
	s.repo.Status.Managed = m
	return errors.Join(errs...)
}

// authoritative returns the names a list should hold in the forge: the spec
// when it is non-empty, which replaces whatever is there, and otherwise
// what is there less what the operator added before. Names are compared
// ignoring case, as the forge does for usernames.
func authoritative(spec, current, managed []string) []string {
	if len(spec) > 0 {
		return spec
	}
	return slices.DeleteFunc(slices.Clone(current), func(x string) bool { return containsFold(managed, x) })
}

func containsFold(list []string, x string) bool {
	return slices.ContainsFunc(list, func(y string) bool { return strings.EqualFold(x, y) })
}

func sameSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	a, b = slices.Sorted(slices.Values(a)), slices.Sorted(slices.Values(b))
	return slices.Equal(a, b)
}

// sameSetFold is sameSet ignoring case.
func sameSetFold(a, b []string) bool {
	lower := func(s []string) []string {
		out := make([]string, len(s))
		for i, x := range s {
			out[i] = strings.ToLower(x)
		}
		return out
	}
	return sameSet(lower(a), lower(b))
}

// syncTopics makes the topics exactly the spec's while it lists any, and
// removes the ones the operator set once it lists none.
func (s *repoSettings) syncTopics(m *hyperv1.RepoManagedStatus) error {
	spec := s.repo.Spec.Topics
	if len(spec) == 0 && len(m.Topics) == 0 {
		return nil
	}
	current, _, err := s.h.ListRepoTopics(s.owner, s.name, g.ListRepoTopicsOptions{})
	if err != nil {
		return fmt.Errorf("listing topics: %w", err)
	}
	want := authoritative(spec, current, m.Topics)
	if !sameSet(want, current) {
		if want == nil {
			want = []string{}
		}
		if _, err := s.h.SetRepoTopics(s.owner, s.name, want); err != nil {
			return fmt.Errorf("setting topics: %w", err)
		}
	}
	m.Topics = slices.Clone(spec)
	return nil
}

func collaboratorPermission(c hyperv1.RepoCollaborator) g.AccessMode {
	if c.Permission == "" {
		return g.AccessModeWrite
	}
	return g.AccessMode(c.Permission)
}

// syncCollaborators makes the collaborators exactly the spec's while it
// lists any, with the permission each is given, and removes the ones the
// operator added once it lists none.
func (s *repoSettings) syncCollaborators(m *hyperv1.RepoManagedStatus) error {
	spec := s.repo.Spec.Collaborators
	if len(spec) == 0 && len(m.Collaborators) == 0 {
		return nil
	}
	var current []string
	for page := 1; ; page++ {
		batch, _, err := s.h.ListCollaborators(s.owner, s.name, g.ListCollaboratorsOptions{
			ListOptions: g.ListOptions{Page: page, PageSize: giteaPageSize},
		})
		if err != nil {
			return fmt.Errorf("listing collaborators: %w", err)
		}
		for _, u := range batch {
			current = append(current, u.UserName)
		}
		if len(batch) < giteaPageSize {
			break
		}
	}
	names := make([]string, 0, len(spec))
	for _, c := range spec {
		names = append(names, c.User)
	}
	want := authoritative(names, current, m.Collaborators)

	var errs []error
	managed := slices.Clone(names)
	for _, u := range current {
		if containsFold(want, u) {
			continue
		}
		if resp, err := s.h.DeleteCollaborator(s.owner, s.name, u); err != nil && !isNotFound(resp) {
			errs = append(errs, fmt.Errorf("removing collaborator %s: %w", u, err))
			if containsFold(m.Collaborators, u) {
				// Keep it recorded, so the removal is retried.
				managed = append(managed, u)
			}
		}
	}
	for _, c := range spec {
		perm := collaboratorPermission(c)
		if containsFold(current, c.User) {
			got, _, err := s.h.CollaboratorPermission(s.owner, s.name, c.User)
			if err != nil {
				errs = append(errs, fmt.Errorf("reading collaborator %s: %w", c.User, err))
				continue
			}
			if got != nil && got.Permission == perm {
				continue
			}
		}
		if _, err := s.h.AddCollaborator(s.owner, s.name, c.User, g.AddCollaboratorOption{Permission: &perm}); err != nil {
			errs = append(errs, fmt.Errorf("adding collaborator %s: %w", c.User, err))
		}
	}
	m.Collaborators = managed
	return errors.Join(errs...)
}

// protectionRule is a forge rule's name: rule_name, or branch_name on
// releases that predate it.
func protectionRule(p *g.BranchProtection) string {
	if p.RuleName != "" {
		return p.RuleName
	}
	return p.BranchName
}

// pushAllowlist is the push allowlist the forge keeps for b: it ignores
// teams on a repository a user owns, and keeps an allowlist only while push
// is enabled. on reports whether the allowlist is enabled.
func (s *repoSettings) pushAllowlist(b *hyperv1.BranchProtection) (users, teams []string, on bool) {
	users = b.PushAllowlistUsers
	if !s.ownerIsUser {
		teams = b.PushAllowlistTeams
	}
	return users, teams, b.EnablePush && len(users)+len(teams) > 0
}

// protectionMatches reports whether the forge rule has the spec's settings,
// as the forge would store them. The forge returns empty lists as null, and
// usernames and team names in their own case; the allowlists aren't
// compared while it is off.
func (s *repoSettings) protectionMatches(p *g.BranchProtection, b *hyperv1.BranchProtection) bool {
	users, teams, allowlist := s.pushAllowlist(b)
	return p.EnablePush == b.EnablePush &&
		p.EnablePushWhitelist == allowlist &&
		(!allowlist || sameSetFold(p.PushWhitelistUsernames, users) && sameSetFold(p.PushWhitelistTeams, teams)) &&
		p.RequiredApprovals == b.RequiredApprovals &&
		p.EnableStatusCheck == b.EnableStatusCheck &&
		sameSet(p.StatusCheckContexts, b.StatusCheckContexts) &&
		p.DismissStaleApprovals == b.DismissStaleApprovals &&
		p.BlockOnRejectedReviews == b.BlockOnRejectedReviews &&
		p.BlockOnOutdatedBranch == b.BlockOnOutdatedBranch &&
		p.RequireSignedCommits == b.RequireSignedCommits &&
		p.ProtectedFilePatterns == b.ProtectedFilePatterns
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func (s *repoSettings) protectionEdit(b *hyperv1.BranchProtection) g.EditBranchProtectionOption {
	users, teams, allowlist := s.pushAllowlist(b)
	return g.EditBranchProtectionOption{
		EnablePush:             new(b.EnablePush),
		EnablePushWhitelist:    new(allowlist),
		PushWhitelistUsernames: nonNil(users),
		PushWhitelistTeams:     nonNil(teams),
		RequiredApprovals:      new(b.RequiredApprovals),
		EnableStatusCheck:      new(b.EnableStatusCheck),
		StatusCheckContexts:    nonNil(b.StatusCheckContexts),
		DismissStaleApprovals:  new(b.DismissStaleApprovals),
		BlockOnRejectedReviews: new(b.BlockOnRejectedReviews),
		BlockOnOutdatedBranch:  new(b.BlockOnOutdatedBranch),
		RequireSignedCommits:   new(b.RequireSignedCommits),
		ProtectedFilePatterns:  new(b.ProtectedFilePatterns),
	}
}

// syncBranchProtections creates and edits the spec's rules, and deletes the
// rules the operator created that the spec drops. A rule that was already
// there is edited to match but not recorded, so it is left in place once
// the spec drops it.
func (s *repoSettings) syncBranchProtections(m *hyperv1.RepoManagedStatus) error {
	spec := s.repo.Spec.BranchProtections
	if len(spec) == 0 && len(m.BranchProtections) == 0 {
		return nil
	}
	existing := map[string]*g.BranchProtection{}
	for page := 1; ; page++ {
		batch, _, err := s.h.ListBranchProtections(s.owner, s.name, g.ListBranchProtectionsOptions{
			ListOptions: g.ListOptions{Page: page, PageSize: giteaPageSize},
		})
		if err != nil {
			return fmt.Errorf("listing branch protections: %w", err)
		}
		for _, p := range batch {
			existing[protectionRule(p)] = p
		}
		if len(batch) < giteaPageSize {
			break
		}
	}

	var errs []error
	rules := make([]string, 0, len(spec))
	for i := range spec {
		b := &spec[i]
		if slices.Contains(m.BranchProtections, b.Rule) {
			rules = append(rules, b.Rule)
		}
		p, ok := existing[b.Rule]
		switch {
		case !ok:
			users, teams, allowlist := s.pushAllowlist(b)
			if _, _, err := s.h.CreateBranchProtection(s.owner, s.name, g.CreateBranchProtectionOption{
				RuleName:               b.Rule,
				EnablePush:             b.EnablePush,
				EnablePushWhitelist:    allowlist,
				PushWhitelistUsernames: users,
				PushWhitelistTeams:     teams,
				RequiredApprovals:      b.RequiredApprovals,
				EnableStatusCheck:      b.EnableStatusCheck,
				StatusCheckContexts:    b.StatusCheckContexts,
				DismissStaleApprovals:  b.DismissStaleApprovals,
				BlockOnRejectedReviews: b.BlockOnRejectedReviews,
				BlockOnOutdatedBranch:  b.BlockOnOutdatedBranch,
				RequireSignedCommits:   b.RequireSignedCommits,
				ProtectedFilePatterns:  b.ProtectedFilePatterns,
			}); err != nil {
				errs = append(errs, fmt.Errorf("creating branch protection %s: %w", b.Rule, err))
			} else if !slices.Contains(rules, b.Rule) {
				rules = append(rules, b.Rule)
			}
		case !s.protectionMatches(p, b):
			if _, _, err := s.h.EditBranchProtection(s.owner, s.name, b.Rule, s.protectionEdit(b)); err != nil {
				errs = append(errs, fmt.Errorf("editing branch protection %s: %w", b.Rule, err))
			}
		}
	}
	for _, rule := range m.BranchProtections {
		if slices.ContainsFunc(spec, func(b hyperv1.BranchProtection) bool { return b.Rule == rule }) {
			continue
		}
		if _, ok := existing[rule]; !ok {
			continue
		}
		if resp, err := s.h.DeleteBranchProtection(s.owner, s.name, rule); err != nil && !isNotFound(resp) {
			errs = append(errs, fmt.Errorf("deleting branch protection %s: %w", rule, err))
			rules = append(rules, rule)
		}
	}
	m.BranchProtections = rules
	return errors.Join(errs...)
}

// sshKeyBody is an authorized_keys line's type and key, without options or
// comment, which the forge may not keep as given.
func sshKeyBody(key string) string {
	fields := strings.Fields(key)
	for i, f := range fields {
		if strings.HasPrefix(f, "ssh-") || strings.HasPrefix(f, "ecdsa-") || strings.HasPrefix(f, "sk-") {
			if i+1 < len(fields) {
				return f + " " + fields[i+1]
			}
		}
	}
	return strings.TrimSpace(key)
}

func deployKeyReadOnly(k *hyperv1.DeployKey) bool {
	return k.ReadOnly == nil || *k.ReadOnly
}

// syncDeployKeys adds the spec's keys, replaces a key whose content or
// access changed, since the forge can't edit one, and deletes the keys the
// operator created that the spec drops. Keys are matched by title; one that
// was already there and matches is not recorded, so it is left in place
// once the spec drops it.
func (s *repoSettings) syncDeployKeys(ctx context.Context, m *hyperv1.RepoManagedStatus) error {
	spec := s.repo.Spec.DeployKeys
	if len(spec) == 0 && len(m.DeployKeys) == 0 {
		return nil
	}
	var existing []*g.DeployKey
	for page := 1; ; page++ {
		batch, _, err := s.h.ListDeployKeys(s.owner, s.name, g.ListDeployKeysOptions{
			ListOptions: g.ListOptions{Page: page, PageSize: giteaPageSize},
		})
		if err != nil {
			return fmt.Errorf("listing deploy keys: %w", err)
		}
		existing = append(existing, batch...)
		if len(batch) < giteaPageSize {
			break
		}
	}
	deleteTitled := func(title string, keep func(*g.DeployKey) bool) error {
		for _, k := range existing {
			if k.Title != title || keep(k) {
				continue
			}
			if resp, err := s.h.DeleteDeployKey(s.owner, s.name, k.ID); err != nil && !isNotFound(resp) {
				return fmt.Errorf("deleting deploy key %s: %w", title, err)
			}
		}
		return nil
	}

	var errs []error
	titles := make([]string, 0, len(spec))
	for i := range spec {
		k := &spec[i]
		if slices.Contains(m.DeployKeys, k.Title) {
			titles = append(titles, k.Title)
		}
		key := k.PublicKey
		if k.PublicKeySecretRef != nil {
			v, _, err := secretValue(ctx, s.c, s.repo.Namespace, *k.PublicKeySecretRef)
			if err != nil {
				errs = append(errs, fmt.Errorf("deploy key %s: %w", k.Title, err))
				continue
			}
			key = v
		}
		matches := func(d *g.DeployKey) bool {
			return sshKeyBody(d.Key) == sshKeyBody(key) && d.ReadOnly == deployKeyReadOnly(k)
		}
		if err := deleteTitled(k.Title, matches); err != nil {
			errs = append(errs, err)
			continue
		}
		if slices.ContainsFunc(existing, func(d *g.DeployKey) bool { return d.Title == k.Title && matches(d) }) {
			continue
		}
		if _, _, err := s.h.CreateDeployKey(s.owner, s.name, g.CreateKeyOption{
			Title: k.Title, Key: strings.TrimSpace(key), ReadOnly: deployKeyReadOnly(k),
		}); err != nil {
			errs = append(errs, fmt.Errorf("creating deploy key %s: %w", k.Title, err))
		} else if !slices.Contains(titles, k.Title) {
			titles = append(titles, k.Title)
		}
	}
	for _, title := range m.DeployKeys {
		if slices.ContainsFunc(spec, func(k hyperv1.DeployKey) bool { return k.Title == title }) {
			continue
		}
		if err := deleteTitled(title, func(*g.DeployKey) bool { return false }); err != nil {
			errs = append(errs, err)
			titles = append(titles, title)
		}
	}
	m.DeployKeys = titles
	return errors.Join(errs...)
}

// labelColor is a color as the forge returns it: six lower-case hex digits,
// no #.
func labelColor(c string) string {
	return strings.ToLower(strings.TrimPrefix(c, "#"))
}

// syncLabels creates and edits the spec's labels, matched by name, and
// deletes the labels the operator created that the spec drops. A label that
// was already there, such as one from issue_labels, is edited to match but
// not recorded, so it is left in place once the spec drops it.
func (s *repoSettings) syncLabels(m *hyperv1.RepoManagedStatus) error {
	spec := s.repo.Spec.Labels
	if len(spec) == 0 && len(m.Labels) == 0 {
		return nil
	}
	existing := map[string]*g.Label{}
	for page := 1; ; page++ {
		batch, _, err := s.h.ListRepoLabels(s.owner, s.name, g.ListLabelsOptions{
			ListOptions: g.ListOptions{Page: page, PageSize: giteaPageSize},
		})
		if err != nil {
			return fmt.Errorf("listing labels: %w", err)
		}
		for _, l := range batch {
			existing[l.Name] = l
		}
		if len(batch) < giteaPageSize {
			break
		}
	}

	var errs []error
	names := make([]string, 0, len(spec))
	for _, l := range spec {
		if slices.Contains(m.Labels, l.Name) {
			names = append(names, l.Name)
		}
		color := "#" + labelColor(l.Color)
		got, ok := existing[l.Name]
		switch {
		case !ok:
			if _, _, err := s.h.CreateLabel(s.owner, s.name, g.CreateLabelOption{
				Name: l.Name, Color: color, Description: l.Description, Exclusive: l.Exclusive,
			}); err != nil {
				errs = append(errs, fmt.Errorf("creating label %s: %w", l.Name, err))
			} else if !slices.Contains(names, l.Name) {
				names = append(names, l.Name)
			}
		case labelColor(got.Color) != labelColor(l.Color) || got.Description != l.Description || got.Exclusive != l.Exclusive:
			if _, _, err := s.h.EditLabel(s.owner, s.name, got.ID, g.EditLabelOption{
				Color: &color, Description: new(l.Description), Exclusive: new(l.Exclusive),
			}); err != nil {
				errs = append(errs, fmt.Errorf("editing label %s: %w", l.Name, err))
			}
		}
	}
	for _, name := range m.Labels {
		got, ok := existing[name]
		inSpec := slices.ContainsFunc(spec, func(l hyperv1.Label) bool { return l.Name == name })
		if inSpec || !ok {
			continue
		}
		if resp, err := s.h.DeleteLabel(s.owner, s.name, got.ID); err != nil && !isNotFound(resp) {
			errs = append(errs, fmt.Errorf("deleting label %s: %w", name, err))
			names = append(names, name)
		}
	}
	m.Labels = names
	return errors.Join(errs...)
}

// repoSecretRefs lists the Secrets a Repo's webhooks, deploy keys and
// Actions secrets read.
func repoSecretRefs(obj client.Object) []string {
	repo, ok := obj.(*hyperv1.Repo)
	if !ok {
		return nil
	}
	refs := webhookSecretRefs(repo.Spec.Webhooks)
	refs = append(refs, actionsSecretRefs(repo.Spec.Actions)...)
	for i := range repo.Spec.DeployKeys {
		refs = append(refs, repo.Spec.DeployKeys[i].PublicKeySecretRef)
	}
	return secretNames(refs...)
}

// orgSecretRefs lists the Secrets an Org's webhooks, Actions secrets and
// instance connection read.
func orgSecretRefs(obj client.Object) []string {
	org, ok := obj.(*hyperv1.Org)
	if !ok {
		return nil
	}
	refs := append(webhookSecretRefs(org.Spec.Webhooks), actionsSecretRefs(org.Spec.Actions)...)
	return secretNames(append(refs, connectionSecretRefs(org.Spec.Instance)...)...)
}

// userSecretRefs lists the Secrets a User's Actions secrets and instance
// connection read.
func userSecretRefs(obj client.Object) []string {
	user, ok := obj.(*hyperv1.User)
	if !ok {
		return nil
	}
	return secretNames(append(actionsSecretRefs(user.Spec.Actions), connectionSecretRefs(user.Spec.Instance)...)...)
}

// connectionSecretRefs lists the Secrets an instance's connection reads
// its token and CA from, so a rotated token or a Secret created after the
// resource applies straight away.
func connectionSecretRefs(instance hyperv1.InstanceType) []*corev1.SecretKeySelector {
	if c := instance.Connection; c != nil {
		return []*corev1.SecretKeySelector{&c.TokenSecretRef, c.CASecretRef}
	}
	return nil
}
