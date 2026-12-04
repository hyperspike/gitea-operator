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
	"net/http"

	g "code.gitea.io/sdk/gitea"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	hyperspikeiov1 "hyperspike.io/forge-operator/api/v1"
)

// caller sends the forge API calls the SDK lacks to the fake.
func (f *fakeGitea) caller() forgeCaller {
	return func(ctx context.Context, method, path string, in, out any) (int, error) {
		return doJSON(ctx, http.DefaultClient.Do, f.URL, method, path, in, out)
	}
}

// settingsFor returns repoSettings for acme/widgets, backed by f.
func settingsFor(f *fakeGitea, spec hyperspikeiov1.RepoSpec) *repoSettings {
	return &repoSettings{h: f.client(), api: f.caller(), owner: testOrgName, name: testRepoName,
		repo: &hyperspikeiov1.Repo{ObjectMeta: metav1.ObjectMeta{Name: testRepoName}, Spec: spec}}
}

const (
	getAcmeWidgets   = "GET /api/v1/repos/acme/widgets"
	patchAcmeWidgets = "PATCH /api/v1/repos/acme/widgets"
	acmeProtections  = "/api/v1/repos/acme/widgets/branch_protections"
	acmeTeams        = "/api/v1/repos/acme/widgets/teams"
	testTeam         = "deploy"
	testRule         = "main"
	testBob          = "bob"
)

// giteaRepo is a repository's settings as Gitea reports them.
func giteaRepo() map[string]any {
	return map[string]any{
		"has_issues": true, "has_wiki": true, "has_pull_requests": true, "has_projects": true,
		"projects_mode": "all", "has_releases": true, "has_packages": true, "has_actions": true,
		"allow_merge_commits": true, "allow_rebase": true, "allow_rebase_explicit": true,
		"allow_squash_merge": true, "allow_fast_forward_only_merge": true, "allow_manual_merge": false,
		"autodetect_manual_merge": false, "allow_rebase_update": true, "default_merge_style": "merge",
		"default_update_style": "merge", "default_delete_branch_after_merge": false,
		"default_allow_maintainer_edit": false, "ignore_whitespace_conflicts": false,
	}
}

// forgejoRepo is a repository's settings as Forgejo reports them: no
// projects mode, and no manual merge settings.
func forgejoRepo() map[string]any {
	r := giteaRepo()
	delete(r, "projects_mode")
	delete(r, "allow_manual_merge")
	delete(r, "autodetect_manual_merge")
	return r
}

var _ = Describe("Repo units and merge settings", func() {
	ctx := context.Background()

	sync := func(f *fakeGitea, settings *hyperspikeiov1.RepoSettings, m *hyperspikeiov1.RepoManagedStatus) error {
		return settingsFor(f, hyperspikeiov1.RepoSpec{Settings: settings}).syncUnits(ctx, m)
	}

	It("leaves settings that match alone", func() {
		f := newFakeGitea(map[string]fakeResponse{getAcmeWidgets: {http.StatusOK, giteaRepo()}})
		defer f.Close()
		m := &hyperspikeiov1.RepoManagedStatus{}
		Expect(sync(f, &hyperspikeiov1.RepoSettings{HasWiki: new(true), DefaultMergeStyle: "merge",
			AllowManualMerge: new(false)}, m)).To(Succeed())
		Expect(f.writes()).To(BeEmpty())
		Expect(m.UnreportedSettings).To(BeEmpty())
	})

	It("sends only the settings that drifted, with has_pull_requests for the merge settings", func() {
		f := newFakeGitea(map[string]fakeResponse{
			getAcmeWidgets:   {http.StatusOK, giteaRepo()},
			patchAcmeWidgets: {http.StatusOK, giteaRepo()},
		})
		defer f.Close()
		Expect(sync(f, &hyperspikeiov1.RepoSettings{HasWiki: new(false), HasIssues: new(true),
			AllowMergeCommits: new(false), DefaultMergeStyle: "squash"}, &hyperspikeiov1.RepoManagedStatus{})).To(Succeed())
		w := f.writes()
		Expect(w).To(HaveLen(1))
		Expect(w[0].route).To(Equal(patchAcmeWidgets))
		Expect(w[0].body).To(Equal(map[string]any{"has_wiki": false, "allow_merge_commits": false,
			"default_merge_style": "squash", "has_pull_requests": true}))
	})

	It("leaves the merge settings alone while pull requests are off", func() {
		r := giteaRepo()
		r["has_pull_requests"] = false
		f := newFakeGitea(map[string]fakeResponse{getAcmeWidgets: {http.StatusOK, r}})
		defer f.Close()
		Expect(sync(f, &hyperspikeiov1.RepoSettings{AllowMergeCommits: new(false)},
			&hyperspikeiov1.RepoManagedStatus{})).To(Succeed())
		Expect(f.writes()).To(BeEmpty())
	})

	It("sets the projects mode alongside has_projects", func() {
		f := newFakeGitea(map[string]fakeResponse{
			getAcmeWidgets:   {http.StatusOK, giteaRepo()},
			patchAcmeWidgets: {http.StatusOK, giteaRepo()},
		})
		defer f.Close()
		Expect(sync(f, &hyperspikeiov1.RepoSettings{ProjectsMode: "repo"}, &hyperspikeiov1.RepoManagedStatus{})).To(Succeed())
		Expect(f.writes()[0].body).To(Equal(map[string]any{"projects_mode": "repo", "has_projects": true}))
	})

	It("reports a projects mode the forge doesn't have", func() {
		f := newFakeGitea(map[string]fakeResponse{getAcmeWidgets: {http.StatusOK, forgejoRepo()}})
		defer f.Close()
		Expect(sync(f, &hyperspikeiov1.RepoSettings{ProjectsMode: "repo"}, &hyperspikeiov1.RepoManagedStatus{})).
			To(MatchError(ContainSubstring("projectsMode")))
		Expect(f.writes()).To(BeEmpty())
	})

	It("sends settings the forge doesn't report only when the spec changes them", func() {
		f := newFakeGitea(map[string]fakeResponse{
			getAcmeWidgets:   {http.StatusOK, forgejoRepo()},
			patchAcmeWidgets: {http.StatusOK, forgejoRepo()},
		})
		defer f.Close()
		m := &hyperspikeiov1.RepoManagedStatus{}
		settings := &hyperspikeiov1.RepoSettings{AllowManualMerge: new(true)}

		Expect(sync(f, settings, m)).To(Succeed())
		Expect(f.writes()).To(HaveLen(1))
		Expect(f.writes()[0].body).To(Equal(map[string]any{"allow_manual_merge": true}))
		Expect(m.UnreportedSettings).NotTo(BeEmpty())

		Expect(sync(f, settings, m)).To(Succeed())
		Expect(f.writes()).To(HaveLen(1))

		settings.AllowManualMerge = new(false)
		Expect(sync(f, settings, m)).To(Succeed())
		Expect(f.writes()).To(HaveLen(2))
		Expect(f.writes()[1].body).To(Equal(map[string]any{"allow_manual_merge": false}))
	})

	It("forgets the unreported settings once the spec drops spec.settings", func() {
		f := newFakeGitea(nil)
		defer f.Close()
		m := &hyperspikeiov1.RepoManagedStatus{UnreportedSettings: "abc"}
		Expect(sync(f, nil, m)).To(Succeed())
		Expect(m.UnreportedSettings).To(BeEmpty())
		Expect(f.requests).To(BeEmpty())
	})
})

var _ = Describe("Repo branch protections", func() {
	ctx := context.Background()

	// giteaRule is a rule as Gitea reports it, with the Gitea-only
	// settings off.
	giteaRule := func(rule string) *forgeProtection {
		return &forgeProtection{RuleName: rule, Priority: new(int64(1)), EnableForcePush: new(false),
			EnableForcePushAllowlist: new(false), ForcePushAllowlistDeployKeys: new(false),
			EnableBypassAllowlist: new(false)}
	}

	It("creates a rule, turning on the allowlists that list anyone", func() {
		f := newFakeGitea(map[string]fakeResponse{
			"GET " + acmeProtections:  {http.StatusOK, []any{}},
			"POST " + acmeProtections: {http.StatusCreated, echoRequest{}},
		})
		defer f.Close()
		m := &hyperspikeiov1.RepoManagedStatus{}
		s := settingsFor(f, hyperspikeiov1.RepoSpec{BranchProtections: []hyperspikeiov1.BranchProtection{{
			Rule: testRule, MergeAllowlistTeams: []string{"release"}, ApprovalsAllowlistUsers: []string{testBob},
			BlockOnOfficialReviewRequests: true, UnprotectedFilePatterns: "docs/**",
		}}})
		Expect(s.syncBranchProtections(ctx, m)).To(Succeed())
		Expect(m.BranchProtections).To(ConsistOf(testRule))

		w := f.writes()
		Expect(w).To(HaveLen(1))
		Expect(w[0].body).To(HaveKeyWithValue("rule_name", testRule))
		Expect(w[0].body).To(HaveKeyWithValue("enable_merge_whitelist", true))
		Expect(w[0].body).To(HaveKeyWithValue("merge_whitelist_teams", []any{"release"}))
		Expect(w[0].body).To(HaveKeyWithValue("enable_approvals_whitelist", true))
		Expect(w[0].body).To(HaveKeyWithValue("approvals_whitelist_username", []any{testBob}))
		Expect(w[0].body).To(HaveKeyWithValue("block_on_official_review_requests", true))
		Expect(w[0].body).To(HaveKeyWithValue("unprotected_file_patterns", "docs/**"))
		// Gitea-only settings the rule doesn't use are left out, for
		// Forgejo's sake.
		Expect(w[0].body).NotTo(HaveKey("enable_force_push"))
		Expect(w[0].body).NotTo(HaveKey("enable_bypass_allowlist"))
		Expect(w[0].body).NotTo(HaveKey("priority"))
	})

	It("escapes a rule's name in its path", func() {
		f := newFakeGitea(map[string]fakeResponse{
			"GET " + acmeProtections:                  {http.StatusOK, []*forgeProtection{{RuleName: "release/*", RequiredApprovals: 1}}},
			"PATCH " + acmeProtections + "/release/*": {http.StatusOK, echoRequest{}},
		})
		defer f.Close()
		s := settingsFor(f, hyperspikeiov1.RepoSpec{BranchProtections: []hyperspikeiov1.BranchProtection{{
			Rule: "release/*", RequiredApprovals: 2,
		}}})
		Expect(s.syncBranchProtections(ctx, &hyperspikeiov1.RepoManagedStatus{})).To(Succeed())
		Expect(f.writes()).To(HaveLen(1))
		Expect(f.writes()[0].body).To(HaveKeyWithValue("required_approvals", float64(2)))
	})

	It("reports allowlisted users the forge drops", func() {
		// The forge drops users without write access from a merge
		// allowlist, without an error.
		f := newFakeGitea(map[string]fakeResponse{
			"GET " + acmeProtections: {http.StatusOK, []*forgeProtection{{RuleName: testRule}}},
			"PATCH " + acmeProtections + "/" + testRule: {http.StatusOK,
				&forgeProtection{RuleName: testRule, EnableMergeWhitelist: true}},
		})
		defer f.Close()
		s := settingsFor(f, hyperspikeiov1.RepoSpec{BranchProtections: []hyperspikeiov1.BranchProtection{{
			Rule: testRule, MergeAllowlistUsers: []string{testBob},
		}}})
		Expect(s.syncBranchProtections(ctx, &hyperspikeiov1.RepoManagedStatus{})).
			To(MatchError(ContainSubstring("didn't keep every setting")))
	})

	It("reports Gitea-only settings on a forge without them, leaving the rule alone", func() {
		f := newFakeGitea(map[string]fakeResponse{
			"GET " + acmeProtections: {http.StatusOK, []*forgeProtection{{RuleName: testRule, EnablePush: true}}},
		})
		defer f.Close()
		s := settingsFor(f, hyperspikeiov1.RepoSpec{BranchProtections: []hyperspikeiov1.BranchProtection{{
			Rule: testRule, EnablePush: true, EnableForcePush: true, BypassAllowlistUsers: []string{testBob},
		}}})
		Expect(s.syncBranchProtections(ctx, &hyperspikeiov1.RepoManagedStatus{})).
			To(MatchError(ContainSubstring("no force push, bypass allowlist setting")))
		Expect(f.writes()).To(BeEmpty())
	})

	It("reports Gitea-only settings a newly created rule lacks", func() {
		f := newFakeGitea(map[string]fakeResponse{
			"GET " + acmeProtections:  {http.StatusOK, []any{}},
			"POST " + acmeProtections: {http.StatusCreated, &forgeProtection{RuleName: testRule}},
		})
		defer f.Close()
		m := &hyperspikeiov1.RepoManagedStatus{}
		s := settingsFor(f, hyperspikeiov1.RepoSpec{BranchProtections: []hyperspikeiov1.BranchProtection{{
			Rule: testRule, Priority: new(int64(3)),
		}}})
		Expect(s.syncBranchProtections(ctx, m)).To(MatchError(ContainSubstring("no priority setting")))
		Expect(f.writes()[0].body).To(HaveKeyWithValue("priority", float64(3)))
		Expect(m.BranchProtections).To(ConsistOf(testRule))
	})

	It("turns off Gitea's force push once the spec drops it", func() {
		rule := giteaRule(testRule)
		rule.EnablePush, rule.EnableForcePush = true, new(true)
		f := newFakeGitea(map[string]fakeResponse{
			"GET " + acmeProtections:                    {http.StatusOK, []*forgeProtection{rule}},
			"PATCH " + acmeProtections + "/" + testRule: {http.StatusOK, echoRequest{}},
		})
		defer f.Close()
		s := settingsFor(f, hyperspikeiov1.RepoSpec{BranchProtections: []hyperspikeiov1.BranchProtection{{
			Rule: testRule, EnablePush: true,
		}}})
		Expect(s.syncBranchProtections(ctx, &hyperspikeiov1.RepoManagedStatus{})).To(Succeed())
		w := f.writes()
		Expect(w).To(HaveLen(1))
		Expect(w[0].body).To(HaveKeyWithValue("enable_force_push", false))
		Expect(w[0].body).To(HaveKeyWithValue("enable_bypass_allowlist", false))
		Expect(w[0].body).NotTo(HaveKey("priority"))
		Expect(w[0].body).NotTo(HaveKey("rule_name"))
	})

	It("sends a force-push allowlist of deploy keys alone with empty lists", func() {
		f := newFakeGitea(map[string]fakeResponse{
			"GET " + acmeProtections:                    {http.StatusOK, []*forgeProtection{giteaRule(testRule)}},
			"PATCH " + acmeProtections + "/" + testRule: {http.StatusOK, echoRequest{}},
		})
		defer f.Close()
		s := settingsFor(f, hyperspikeiov1.RepoSpec{BranchProtections: []hyperspikeiov1.BranchProtection{{
			Rule: testRule, EnablePush: true, EnableForcePush: true, ForcePushAllowlistDeployKeys: true,
		}}})
		Expect(s.syncBranchProtections(ctx, &hyperspikeiov1.RepoManagedStatus{})).To(Succeed())
		body := f.writes()[0].body
		Expect(body).To(HaveKeyWithValue("enable_force_push_allowlist", true))
		Expect(body).To(HaveKeyWithValue("force_push_allowlist_deploy_keys", true))
		Expect(body).To(HaveKeyWithValue("force_push_allowlist_usernames", []any{}))
	})

	It("matches a rule as the forge stores it", func() {
		org := &repoSettings{}
		user := &repoSettings{ownerIsUser: true}
		match := func(s *repoSettings, got *forgeProtection, b *hyperspikeiov1.BranchProtection) bool {
			return protectionMatches(got, s.protection(b, protectionHas(got)))
		}

		// The forge returns empty lists as null.
		spec := &hyperspikeiov1.BranchProtection{Rule: testRule, RequiredApprovals: 1, EnableStatusCheck: true,
			StatusCheckContexts: []string{"ci/build"}}
		got := &forgeProtection{RuleName: testRule, RequiredApprovals: 1, EnableStatusCheck: true,
			StatusCheckContexts: []string{"ci/build"}}
		Expect(match(org, got, spec)).To(BeTrue())
		got.RequiredApprovals = 2
		Expect(match(org, got, spec)).To(BeFalse())

		// Without enablePush the forge keeps no push allowlist.
		spec = &hyperspikeiov1.BranchProtection{Rule: testRule, PushAllowlistUsers: []string{testBob}}
		Expect(match(org, &forgeProtection{RuleName: testRule}, spec)).To(BeTrue())

		// Usernames come back in the forge's case.
		spec = &hyperspikeiov1.BranchProtection{Rule: testRule, MergeAllowlistUsers: []string{"Carol"}}
		got = &forgeProtection{RuleName: testRule, EnableMergeWhitelist: true, MergeWhitelistUsernames: []string{"carol"}}
		Expect(match(org, got, spec)).To(BeTrue())

		// A user's repository has no teams to allow.
		spec = &hyperspikeiov1.BranchProtection{Rule: testRule, EnablePush: true,
			PushAllowlistUsers: []string{testBob}, PushAllowlistTeams: []string{"ops"}}
		got = &forgeProtection{RuleName: testRule, EnablePush: true, EnablePushWhitelist: true,
			PushWhitelistUsernames: []string{testBob}}
		Expect(match(user, got, spec)).To(BeTrue())
		Expect(match(org, got, spec)).To(BeFalse())

		// Deploy keys alone turn the push allowlist on.
		spec = &hyperspikeiov1.BranchProtection{Rule: testRule, EnablePush: true, PushAllowlistDeployKeys: true}
		got = &forgeProtection{RuleName: testRule, EnablePush: true}
		Expect(match(org, got, spec)).To(BeFalse())
		got.EnablePushWhitelist, got.PushWhitelistDeployKeys = true, true
		Expect(match(org, got, spec)).To(BeTrue())

		// An unset priority leaves the forge's alone.
		got = giteaRule(testRule)
		Expect(match(org, got, &hyperspikeiov1.BranchProtection{Rule: testRule})).To(BeTrue())
		Expect(protectionMatches(got, org.protection(&hyperspikeiov1.BranchProtection{Rule: testRule,
			Priority: new(int64(2))}, protectionHas(got)))).To(BeFalse())
	})
})

var _ = Describe("Repo teams", func() {
	team := func(name string) *g.Team { return &g.Team{Name: name} }

	It("adds the spec's teams, recording only the ones it added", func() {
		f := newFakeGitea(map[string]fakeResponse{
			"GET " + acmeTeams:                  {http.StatusOK, []*g.Team{team("Owners"), team("readers")}},
			"PUT " + acmeTeams + "/" + testTeam: {http.StatusNoContent, nil},
		})
		defer f.Close()
		m := &hyperspikeiov1.RepoManagedStatus{}
		s := settingsFor(f, hyperspikeiov1.RepoSpec{Teams: []string{testTeam, "Readers"}})
		Expect(s.syncTeams(m)).To(Succeed())
		Expect(m.Teams).To(ConsistOf(testTeam))
		Expect(s.missingTeams).To(BeEmpty())
		Expect(f.writes()).To(HaveLen(1))
	})

	It("waits for a team that doesn't exist", func() {
		f := newFakeGitea(map[string]fakeResponse{"GET " + acmeTeams: {http.StatusOK, []*g.Team{}}})
		defer f.Close()
		m := &hyperspikeiov1.RepoManagedStatus{}
		s := settingsFor(f, hyperspikeiov1.RepoSpec{Teams: []string{testTeam}})
		Expect(s.syncTeams(m)).To(Succeed())
		Expect(s.missingTeams).To(ConsistOf(testTeam))
		Expect(m.Teams).To(BeEmpty())
	})

	It("removes only the teams it added once the spec drops them", func() {
		f := newFakeGitea(map[string]fakeResponse{
			"GET " + acmeTeams:                     {http.StatusOK, []*g.Team{team(testTeam), team("readers")}},
			"DELETE " + acmeTeams + "/" + testTeam: {http.StatusNoContent, nil},
		})
		defer f.Close()
		m := &hyperspikeiov1.RepoManagedStatus{Teams: []string{testTeam}}
		s := settingsFor(f, hyperspikeiov1.RepoSpec{})
		Expect(s.syncTeams(m)).To(Succeed())
		Expect(m.Teams).To(BeEmpty())
		w := f.writes()
		Expect(w).To(HaveLen(1))
		Expect(w[0].route).To(Equal("DELETE " + acmeTeams + "/" + testTeam))
	})

	It("leaves a user's repository alone", func() {
		f := newFakeGitea(nil)
		defer f.Close()
		s := settingsFor(f, hyperspikeiov1.RepoSpec{Teams: []string{testTeam}})
		s.ownerIsUser = true
		Expect(s.syncTeams(&hyperspikeiov1.RepoManagedStatus{})).To(Succeed())
		Expect(f.requests).To(BeEmpty())
	})
})
