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
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"

	hyperv1 "hyperspike.io/forge-operator/api/v1"
)

// The SDK's EditRepoOption lacks allow_rebase_update, default_update_style
// and default_allow_maintainer_edit, and its Repository can't tell a
// setting the forge reports as false from one it doesn't report at all:
// Forgejo accepts allow_manual_merge and autodetect_manual_merge but
// doesn't report them, and has no projects_mode. So the units and merge
// settings go through the API directly, keyed by the forge's JSON names.

func repoPath(owner, name string) string {
	return "/api/v1/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(name)
}

// repoSetting is one of spec.settings: its name in the spec and the forge,
// and the spec's value, nil when unset.
type repoSetting struct {
	name, key string
	want      any
}

func boolSetting(name, key string, v *bool) repoSetting {
	if v == nil {
		return repoSetting{name: name, key: key}
	}
	return repoSetting{name, key, *v}
}

func stringSetting(name, key, v string) repoSetting {
	if v == "" {
		return repoSetting{name: name, key: key}
	}
	return repoSetting{name, key, v}
}

// unitSettings are the repository's units.
func unitSettings(s *hyperv1.RepoSettings) []repoSetting {
	return []repoSetting{
		boolSetting("hasIssues", "has_issues", s.HasIssues),
		boolSetting("hasWiki", "has_wiki", s.HasWiki),
		boolSetting("hasPullRequests", "has_pull_requests", s.HasPullRequests),
		boolSetting("hasProjects", "has_projects", s.HasProjects),
		boolSetting("hasReleases", "has_releases", s.HasReleases),
		boolSetting("hasPackages", "has_packages", s.HasPackages),
		boolSetting("hasActions", "has_actions", s.HasActions),
	}
}

// pullRequestSettings live in the pull requests unit's config: while the
// unit is off the forge neither keeps nor reports them.
func pullRequestSettings(s *hyperv1.RepoSettings) []repoSetting {
	return []repoSetting{
		boolSetting("allowMergeCommits", "allow_merge_commits", s.AllowMergeCommits),
		boolSetting("allowRebase", "allow_rebase", s.AllowRebase),
		boolSetting("allowRebaseExplicit", "allow_rebase_explicit", s.AllowRebaseExplicit),
		boolSetting("allowSquashMerge", "allow_squash_merge", s.AllowSquashMerge),
		boolSetting("allowFastForwardOnlyMerge", "allow_fast_forward_only_merge", s.AllowFastForwardOnlyMerge),
		boolSetting("allowManualMerge", "allow_manual_merge", s.AllowManualMerge),
		boolSetting("autodetectManualMerge", "autodetect_manual_merge", s.AutodetectManualMerge),
		boolSetting("allowRebaseUpdate", "allow_rebase_update", s.AllowRebaseUpdate),
		stringSetting("defaultMergeStyle", "default_merge_style", s.DefaultMergeStyle),
		stringSetting("defaultUpdateStyle", "default_update_style", s.DefaultUpdateStyle),
		boolSetting("defaultDeleteBranchAfterMerge", "default_delete_branch_after_merge", s.DefaultDeleteBranchAfterMerge),
		boolSetting("defaultAllowMaintainerEdit", "default_allow_maintainer_edit", s.DefaultAllowMaintainerEdit),
		boolSetting("ignoreWhitespaceConflicts", "ignore_whitespace_conflicts", s.IgnoreWhitespaceConflicts),
	}
}

// unitOn reports whether the unit at key is on once the spec is applied.
func unitOn(want *bool, got map[string]any, key string) bool {
	if want != nil {
		return *want
	}
	on, _ := got[key].(bool)
	return on
}

// settingsDiff is what it takes to bring the forge's settings to the
// spec's.
type settingsDiff struct {
	// edit holds the settings that differ from what the forge reports.
	edit map[string]any
	// unreported holds the settings the forge doesn't report, which can't
	// be compared.
	unreported map[string]any
	errs       []error
}

func (d *settingsDiff) compare(got map[string]any, settings []repoSetting) bool {
	changed := false
	for _, s := range settings {
		if s.want == nil {
			continue
		}
		v, ok := got[s.key]
		switch {
		case !ok || v == nil:
			d.unreported[s.key] = s.want
		case v != s.want:
			d.edit[s.key] = s.want
			changed = true
		}
	}
	return changed
}

// repoSettingsDiff compares spec.settings with the repository as the forge
// reports it.
func repoSettingsDiff(want *hyperv1.RepoSettings, got map[string]any) *settingsDiff {
	d := &settingsDiff{edit: map[string]any{}, unreported: map[string]any{}}
	d.compare(got, unitSettings(want))

	if want.ProjectsMode != "" && unitOn(want.HasProjects, got, "has_projects") {
		mode, ok := got["projects_mode"].(string)
		switch {
		case !ok:
			d.errs = append(d.errs, errors.New("projectsMode: the forge has no such setting"))
		case mode != want.ProjectsMode:
			// The forge writes the mode only alongside has_projects.
			d.edit["projects_mode"] = want.ProjectsMode
			d.edit["has_projects"] = true
		}
	}

	if unitOn(want.HasPullRequests, got, "has_pull_requests") &&
		d.compare(got, pullRequestSettings(want)) {
		// Older forges read the merge settings only alongside
		// has_pull_requests.
		d.edit["has_pull_requests"] = true
	}
	return d
}

// hash identifies the unreported settings, to tell when the spec changes
// them.
func (d *settingsDiff) hash() string {
	if len(d.unreported) == 0 {
		return ""
	}
	var b strings.Builder
	for _, k := range slices.Sorted(maps.Keys(d.unreported)) {
		fmt.Fprintf(&b, "%s=%v;", k, d.unreported[k])
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:])
}

// syncUnits brings the repository's units and merge settings in line with
// spec.settings, editing only the ones that differ. Settings the forge
// doesn't report back are sent whenever the spec changes them, which the
// status records by their hash.
func (s *repoSettings) syncUnits(ctx context.Context, m *hyperv1.RepoManagedStatus) error {
	want := s.repo.Spec.Settings
	if want == nil {
		m.UnreportedSettings = ""
		return nil
	}
	got := map[string]any{}
	path := repoPath(s.owner, s.name)
	if _, err := s.api(ctx, http.MethodGet, path, nil, &got); err != nil {
		return fmt.Errorf("reading repository settings: %w", err)
	}
	d := repoSettingsDiff(want, got)
	hash := d.hash()
	if hash != m.UnreportedSettings {
		maps.Copy(d.edit, d.unreported)
	}
	if len(d.edit) > 0 {
		if _, err := s.api(ctx, http.MethodPatch, path, d.edit, nil); err != nil {
			return errors.Join(append(d.errs, fmt.Errorf("editing repository settings: %w", err))...)
		}
	}
	m.UnreportedSettings = hash
	return errors.Join(d.errs...)
}
