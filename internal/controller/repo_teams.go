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
	"errors"
	"fmt"

	hyperv1 "hyperspike.io/forge-operator/api/v1"
)

// syncTeams gives the spec's teams access to the repository and takes it
// from the teams the operator added once the spec drops them. A team that
// already had access, through includeAllRepos or a grant made in the
// forge, isn't recorded, so it keeps its access. A team that doesn't exist
// is recorded in missingTeams rather than reported as an error: the Org
// that creates it is watched.
func (s *repoSettings) syncTeams(m *hyperv1.RepoManagedStatus) error {
	spec := s.repo.Spec.Teams
	if s.ownerIsUser || len(spec) == 0 && len(m.Teams) == 0 {
		return nil
	}
	teams, _, err := s.h.GetRepoTeams(s.owner, s.name)
	if err != nil {
		return fmt.Errorf("listing teams: %w", err)
	}
	current := make([]string, 0, len(teams))
	for _, t := range teams {
		current = append(current, t.Name)
	}

	var errs []error
	managed := make([]string, 0, len(spec))
	for _, team := range spec {
		recorded := containsFold(m.Teams, team)
		if recorded {
			managed = append(managed, team)
		}
		if containsFold(current, team) {
			continue
		}
		resp, err := s.h.AddRepoTeam(s.owner, s.name, team)
		switch {
		case isNotFound(resp):
			s.missingTeams = append(s.missingTeams, team)
		case err != nil:
			errs = append(errs, fmt.Errorf("adding team %s: %w", team, err))
		case !recorded:
			managed = append(managed, team)
		}
	}
	for _, team := range m.Teams {
		if containsFold(spec, team) || !containsFold(current, team) {
			continue
		}
		if resp, err := s.h.RemoveRepoTeam(s.owner, s.name, team); err != nil && !isNotFound(resp) {
			errs = append(errs, fmt.Errorf("removing team %s: %w", team, err))
			// Keep it recorded, so the removal is retried.
			managed = append(managed, team)
		}
	}
	m.Teams = managed
	return errors.Join(errs...)
}
