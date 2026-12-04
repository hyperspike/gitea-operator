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
	"net/url"
	"slices"
	"strings"

	hyperv1 "hyperspike.io/forge-operator/api/v1"
)

// The SDK's branch protection options lack the force-push and bypass
// allowlists and the rule priority, so branch protections go through the
// API directly. Those are Gitea's alone: Forgejo neither reports nor
// accepts them, and it ignores them in a request.

// forgeProtection is a branch protection rule as the forge reports it, and
// as a create or edit sends it. The Gitea-only fields are pointers, nil
// when the forge doesn't report them or the request leaves them out; their
// lists are sent as null then, which the forge ignores.
type forgeProtection struct {
	RuleName string `json:"rule_name,omitempty"`
	// BranchName is the rule's name on releases that predate rule_name.
	BranchName string `json:"branch_name,omitempty"`
	Priority   *int64 `json:"priority,omitempty"`

	EnablePush              bool     `json:"enable_push"`
	EnablePushWhitelist     bool     `json:"enable_push_whitelist"`
	PushWhitelistUsernames  []string `json:"push_whitelist_usernames"`
	PushWhitelistTeams      []string `json:"push_whitelist_teams"`
	PushWhitelistDeployKeys bool     `json:"push_whitelist_deploy_keys"`

	EnableForcePush              *bool    `json:"enable_force_push,omitempty"`
	EnableForcePushAllowlist     *bool    `json:"enable_force_push_allowlist,omitempty"`
	ForcePushAllowlistUsernames  []string `json:"force_push_allowlist_usernames"`
	ForcePushAllowlistTeams      []string `json:"force_push_allowlist_teams"`
	ForcePushAllowlistDeployKeys *bool    `json:"force_push_allowlist_deploy_keys,omitempty"`

	EnableMergeWhitelist    bool     `json:"enable_merge_whitelist"`
	MergeWhitelistUsernames []string `json:"merge_whitelist_usernames"`
	MergeWhitelistTeams     []string `json:"merge_whitelist_teams"`

	EnableBypassAllowlist    *bool    `json:"enable_bypass_allowlist,omitempty"`
	BypassAllowlistUsernames []string `json:"bypass_allowlist_usernames"`
	BypassAllowlistTeams     []string `json:"bypass_allowlist_teams"`

	EnableStatusCheck           bool     `json:"enable_status_check"`
	StatusCheckContexts         []string `json:"status_check_contexts"`
	RequiredApprovals           int64    `json:"required_approvals"`
	EnableApprovalsWhitelist    bool     `json:"enable_approvals_whitelist"`
	ApprovalsWhitelistUsernames []string `json:"approvals_whitelist_username"`
	ApprovalsWhitelistTeams     []string `json:"approvals_whitelist_teams"`

	BlockOnRejectedReviews        bool   `json:"block_on_rejected_reviews"`
	BlockOnOfficialReviewRequests bool   `json:"block_on_official_review_requests"`
	BlockOnOutdatedBranch         bool   `json:"block_on_outdated_branch"`
	DismissStaleApprovals         bool   `json:"dismiss_stale_approvals"`
	RequireSignedCommits          bool   `json:"require_signed_commits"`
	ProtectedFilePatterns         string `json:"protected_file_patterns"`
	UnprotectedFilePatterns       string `json:"unprotected_file_patterns"`
}

// rule is the rule's name: rule_name, or branch_name on releases that
// predate it.
func (p *forgeProtection) rule() string {
	if p.RuleName != "" {
		return p.RuleName
	}
	return p.BranchName
}

// giteaProtection lists the Gitea-only settings of a rule.
type giteaProtection struct {
	forcePush, bypass, priority bool
}

func protectionNeeds(b *hyperv1.BranchProtection) giteaProtection {
	return giteaProtection{
		forcePush: b.EnableForcePush || len(b.ForcePushAllowlistUsers)+len(b.ForcePushAllowlistTeams) > 0 ||
			b.ForcePushAllowlistDeployKeys,
		bypass:   len(b.BypassAllowlistUsers)+len(b.BypassAllowlistTeams) > 0,
		priority: b.Priority != nil,
	}
}

// protectionHas lists the Gitea-only settings the forge reports for p.
func protectionHas(p *forgeProtection) giteaProtection {
	return giteaProtection{
		forcePush: p.EnableForcePush != nil,
		bypass:    p.EnableBypassAllowlist != nil,
		priority:  p.Priority != nil,
	}
}

// missing names the settings in need that the forge lacks.
func (need giteaProtection) missing(has giteaProtection) []string {
	var out []string
	if need.forcePush && !has.forcePush {
		out = append(out, "force push")
	}
	if need.bypass && !has.bypass {
		out = append(out, "bypass allowlist")
	}
	if need.priority && !has.priority {
		out = append(out, "priority")
	}
	return out
}

func (s *repoSettings) unsupported(rule string, missing []string) error {
	return fmt.Errorf("branch protection %s: the forge has no %s setting", rule, strings.Join(missing, ", "))
}

// notKept reports a rule the forge saved differently from the request. The
// forge drops, without an error, the allowlisted users and teams that lack
// the access the allowlist needs: write access to push, force-push or merge,
// and read access to approve.
func notKept(rule string) error {
	return fmt.Errorf("branch protection %s: the forge didn't keep every setting; "+
		"allowlisted users and teams need access to the repository", rule)
}

// orgTeams returns teams on a repository an org owns, and nothing on one a
// user owns, which has no teams to allow.
func (s *repoSettings) orgTeams(teams []string) []string {
	if s.ownerIsUser {
		return nil
	}
	return teams
}

// protection is the rule the forge should hold for b. The Gitea-only
// settings are included where with says, and the lists are never null
// there, so an edit replaces them. An allowlist is on while it lists
// anyone; the push and force-push ones also need pushing, or force-pushing,
// allowed.
func (s *repoSettings) protection(b *hyperv1.BranchProtection, with giteaProtection) *forgeProtection {
	pushUsers, pushTeams := b.PushAllowlistUsers, s.orgTeams(b.PushAllowlistTeams)
	mergeUsers, mergeTeams := b.MergeAllowlistUsers, s.orgTeams(b.MergeAllowlistTeams)
	apprUsers, apprTeams := b.ApprovalsAllowlistUsers, s.orgTeams(b.ApprovalsAllowlistTeams)
	p := &forgeProtection{
		RuleName:   b.Rule,
		EnablePush: b.EnablePush,
		EnablePushWhitelist: b.EnablePush &&
			(len(pushUsers)+len(pushTeams) > 0 || b.PushAllowlistDeployKeys),
		PushWhitelistUsernames:        nonNil(pushUsers),
		PushWhitelistTeams:            nonNil(pushTeams),
		EnableMergeWhitelist:          len(mergeUsers)+len(mergeTeams) > 0,
		MergeWhitelistUsernames:       nonNil(mergeUsers),
		MergeWhitelistTeams:           nonNil(mergeTeams),
		EnableStatusCheck:             b.EnableStatusCheck,
		StatusCheckContexts:           nonNil(b.StatusCheckContexts),
		RequiredApprovals:             b.RequiredApprovals,
		EnableApprovalsWhitelist:      len(apprUsers)+len(apprTeams) > 0,
		ApprovalsWhitelistUsernames:   nonNil(apprUsers),
		ApprovalsWhitelistTeams:       nonNil(apprTeams),
		BlockOnRejectedReviews:        b.BlockOnRejectedReviews,
		BlockOnOfficialReviewRequests: b.BlockOnOfficialReviewRequests,
		BlockOnOutdatedBranch:         b.BlockOnOutdatedBranch,
		DismissStaleApprovals:         b.DismissStaleApprovals,
		RequireSignedCommits:          b.RequireSignedCommits,
		ProtectedFilePatterns:         b.ProtectedFilePatterns,
		UnprotectedFilePatterns:       b.UnprotectedFilePatterns,
	}
	p.PushWhitelistDeployKeys = p.EnablePushWhitelist && b.PushAllowlistDeployKeys
	if with.forcePush {
		users, teams := b.ForcePushAllowlistUsers, s.orgTeams(b.ForcePushAllowlistTeams)
		on := b.EnableForcePush && (len(users)+len(teams) > 0 || b.ForcePushAllowlistDeployKeys)
		p.EnableForcePush = new(b.EnableForcePush)
		p.EnableForcePushAllowlist = new(on)
		p.ForcePushAllowlistUsernames = nonNil(users)
		p.ForcePushAllowlistTeams = nonNil(teams)
		p.ForcePushAllowlistDeployKeys = new(on && b.ForcePushAllowlistDeployKeys)
	}
	if with.bypass {
		users, teams := b.BypassAllowlistUsers, s.orgTeams(b.BypassAllowlistTeams)
		p.EnableBypassAllowlist = new(len(users)+len(teams) > 0)
		p.BypassAllowlistUsernames = nonNil(users)
		p.BypassAllowlistTeams = nonNil(teams)
	}
	if with.priority {
		p.Priority = b.Priority
	}
	return p
}

// allowlistMatches compares an allowlist the forge reports with the one
// wanted. The forge returns empty lists as null, and usernames and team
// names in their own case; the lists aren't compared while it is off.
func allowlistMatches(gotOn, wantOn bool, gotUsers, wantUsers, gotTeams, wantTeams []string) bool {
	return gotOn == wantOn && (!wantOn || sameSetFold(gotUsers, wantUsers) && sameSetFold(gotTeams, wantTeams))
}

func boolsMatch(got, want *bool) bool {
	return want == nil || got != nil && *got == *want
}

// protectionMatches reports whether the forge's rule p has the settings of
// want, as built by protection. The Gitea-only settings want leaves out
// aren't compared.
func protectionMatches(p, want *forgeProtection) bool {
	return allowlistsMatch(p, want) && giteaSettingsMatch(p, want) &&
		p.RequiredApprovals == want.RequiredApprovals &&
		p.EnableStatusCheck == want.EnableStatusCheck &&
		sameSet(p.StatusCheckContexts, want.StatusCheckContexts) &&
		p.DismissStaleApprovals == want.DismissStaleApprovals &&
		p.BlockOnRejectedReviews == want.BlockOnRejectedReviews &&
		p.BlockOnOfficialReviewRequests == want.BlockOnOfficialReviewRequests &&
		p.BlockOnOutdatedBranch == want.BlockOnOutdatedBranch &&
		p.RequireSignedCommits == want.RequireSignedCommits &&
		p.ProtectedFilePatterns == want.ProtectedFilePatterns &&
		p.UnprotectedFilePatterns == want.UnprotectedFilePatterns
}

// allowlistsMatch compares the push, merge and approvals allowlists.
func allowlistsMatch(p, want *forgeProtection) bool {
	return p.EnablePush == want.EnablePush &&
		allowlistMatches(p.EnablePushWhitelist, want.EnablePushWhitelist,
			p.PushWhitelistUsernames, want.PushWhitelistUsernames, p.PushWhitelistTeams, want.PushWhitelistTeams) &&
		(!want.EnablePushWhitelist || p.PushWhitelistDeployKeys == want.PushWhitelistDeployKeys) &&
		allowlistMatches(p.EnableMergeWhitelist, want.EnableMergeWhitelist,
			p.MergeWhitelistUsernames, want.MergeWhitelistUsernames, p.MergeWhitelistTeams, want.MergeWhitelistTeams) &&
		allowlistMatches(p.EnableApprovalsWhitelist, want.EnableApprovalsWhitelist,
			p.ApprovalsWhitelistUsernames, want.ApprovalsWhitelistUsernames,
			p.ApprovalsWhitelistTeams, want.ApprovalsWhitelistTeams)
}

// giteaSettingsMatch compares the Gitea-only settings want includes.
func giteaSettingsMatch(p, want *forgeProtection) bool {
	forcePushOn := want.EnableForcePushAllowlist != nil && *want.EnableForcePushAllowlist
	bypassOn := want.EnableBypassAllowlist != nil && *want.EnableBypassAllowlist
	return boolsMatch(p.EnableForcePush, want.EnableForcePush) &&
		boolsMatch(p.EnableForcePushAllowlist, want.EnableForcePushAllowlist) &&
		(!forcePushOn || sameSetFold(p.ForcePushAllowlistUsernames, want.ForcePushAllowlistUsernames) &&
			sameSetFold(p.ForcePushAllowlistTeams, want.ForcePushAllowlistTeams) &&
			boolsMatch(p.ForcePushAllowlistDeployKeys, want.ForcePushAllowlistDeployKeys)) &&
		boolsMatch(p.EnableBypassAllowlist, want.EnableBypassAllowlist) &&
		(!bypassOn || sameSetFold(p.BypassAllowlistUsernames, want.BypassAllowlistUsernames) &&
			sameSetFold(p.BypassAllowlistTeams, want.BypassAllowlistTeams)) &&
		(want.Priority == nil || p.Priority != nil && *p.Priority == *want.Priority)
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func (s *repoSettings) protectionsPath() string {
	return repoPath(s.owner, s.name) + "/branch_protections"
}

func (s *repoSettings) protectionPath(rule string) string {
	return s.protectionsPath() + "/" + url.PathEscape(rule)
}

// syncBranchProtections creates and edits the spec's rules, and deletes the
// rules the operator created that the spec drops. A rule that was already
// there is edited to match but not recorded, so it is left in place once
// the spec drops it. A rule using a setting the forge doesn't have is
// reported and left as it is.
func (s *repoSettings) syncBranchProtections(ctx context.Context, m *hyperv1.RepoManagedStatus) error {
	spec := s.repo.Spec.BranchProtections
	if len(spec) == 0 && len(m.BranchProtections) == 0 {
		return nil
	}
	var list []*forgeProtection
	if _, err := s.api(ctx, http.MethodGet, s.protectionsPath(), nil, &list); err != nil {
		return fmt.Errorf("listing branch protections: %w", err)
	}
	existing := map[string]*forgeProtection{}
	for _, p := range list {
		existing[p.rule()] = p
	}

	var errs []error
	rules := make([]string, 0, len(spec))
	for i := range spec {
		b := &spec[i]
		if slices.Contains(m.BranchProtections, b.Rule) {
			rules = append(rules, b.Rule)
		}
		need := protectionNeeds(b)
		p, ok := existing[b.Rule]
		if !ok {
			want := s.protection(b, need)
			created := &forgeProtection{}
			if _, err := s.api(ctx, http.MethodPost, s.protectionsPath(), want, created); err != nil {
				errs = append(errs, fmt.Errorf("creating branch protection %s: %w", b.Rule, err))
				continue
			}
			if !slices.Contains(rules, b.Rule) {
				rules = append(rules, b.Rule)
			}
			if missing := need.missing(protectionHas(created)); len(missing) > 0 {
				errs = append(errs, s.unsupported(b.Rule, missing))
			} else if !protectionMatches(created, want) {
				errs = append(errs, notKept(b.Rule))
			}
			continue
		}
		has := protectionHas(p)
		if missing := need.missing(has); len(missing) > 0 {
			errs = append(errs, s.unsupported(b.Rule, missing))
			continue
		}
		// Send every Gitea-only setting the forge has, so ones the spec
		// drops are turned off. The priority is left alone while unset.
		want := s.protection(b, giteaProtection{forcePush: has.forcePush, bypass: has.bypass, priority: need.priority})
		if protectionMatches(p, want) {
			continue
		}
		want.RuleName = ""
		edited := &forgeProtection{}
		if _, err := s.api(ctx, http.MethodPatch, s.protectionPath(b.Rule), want, edited); err != nil {
			errs = append(errs, fmt.Errorf("editing branch protection %s: %w", b.Rule, err))
		} else if !protectionMatches(edited, want) {
			errs = append(errs, notKept(b.Rule))
		}
	}
	for _, rule := range m.BranchProtections {
		if slices.ContainsFunc(spec, func(b hyperv1.BranchProtection) bool { return b.Rule == rule }) {
			continue
		}
		if _, ok := existing[rule]; !ok {
			continue
		}
		status, err := s.api(ctx, http.MethodDelete, s.protectionPath(rule), nil, nil)
		if err != nil && status != http.StatusNotFound {
			errs = append(errs, fmt.Errorf("deleting branch protection %s: %w", rule, err))
			rules = append(rules, rule)
		}
	}
	m.BranchProtections = rules
	return errors.Join(errs...)
}
