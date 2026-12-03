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
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/events"

	hyperspikeiov1 "hyperspike.io/gitea-operator/api/v1"
	hclient "hyperspike.io/gitea-operator/internal/client"
)

var _ = Describe("Team member policy and units", func() {
	ctx := context.Background()
	const (
		search    = "GET /api/v1/orgs/acme/teams/search"
		listMem   = "GET /api/v1/teams/7/members"
		addAlice  = "PUT /api/v1/teams/7/members/alice"
		dropBob   = "DELETE /api/v1/teams/7/members/bob"
		editTeam  = "PATCH /api/v1/teams/7"
		createTm  = "POST /api/v1/orgs/acme/teams"
		teamWrite = "write"
		teamRead  = "read"
		devs      = "devs"
		alice     = "alice"
		unitCode  = string(g.RepoUnitCode)
		unitWiki  = string(g.RepoUnitWiki)
	)
	reconciler := func(f *fakeGitea) *orgSync {
		return &orgSync{OrgReconciler: &OrgReconciler{Recorder: events.NewFakeRecorder(20)}, h: &hclient.Client{Client: f.client()}}
	}
	org := func(team hyperspikeiov1.Team) *hyperspikeiov1.Org {
		return &hyperspikeiov1.Org{ObjectMeta: metav1.ObjectMeta{Name: testOrgName}, Spec: hyperspikeiov1.OrgSpec{Teams: []hyperspikeiov1.Team{team}}}
	}
	teams := func(t *g.Team) fakeResponse {
		return fakeResponse{http.StatusOK, g.TeamSearchResults{OK: true, Data: []*g.Team{t}}}
	}
	users := func(names ...string) fakeResponse {
		out := make([]*g.User, 0, len(names))
		for _, n := range names {
			out = append(out, &g.User{UserName: n})
		}
		return fakeResponse{http.StatusOK, out}
	}
	routes := func(f *fakeGitea) []string {
		w := f.writes()
		out := make([]string, 0, len(w))
		for _, r := range w {
			out = append(out, r.route)
		}
		return out
	}
	inGitea := &g.Team{ID: 7, Name: devs, Permission: g.AccessModeWrite}

	It("Additive adds listed members and keeps the rest", func() {
		f := newFakeGitea(map[string]fakeResponse{
			search: teams(inGitea), listMem: users("bob"), addAlice: {http.StatusNoContent, nil},
		})
		defer f.Close()
		team := hyperspikeiov1.Team{Name: devs, Permission: teamWrite, Members: []string{alice}, MemberPolicy: hyperspikeiov1.TeamMembersAdditive}

		_, err := reconciler(f).reconcileTeams(ctx, org(team), nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(routes(f)).To(Equal([]string{addAlice}))
	})

	It("Ignore leaves membership alone", func() {
		f := newFakeGitea(map[string]fakeResponse{search: teams(inGitea), listMem: users("bob")})
		defer f.Close()
		team := hyperspikeiov1.Team{Name: devs, Permission: teamWrite, Members: []string{alice}, MemberPolicy: hyperspikeiov1.TeamMembersIgnore}

		_, err := reconciler(f).reconcileTeams(ctx, org(team), nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(f.writes()).To(BeEmpty())
	})

	It("Exact, the default, removes members not listed", func() {
		f := newFakeGitea(map[string]fakeResponse{
			search: teams(inGitea), listMem: users("bob"), addAlice: {http.StatusNoContent, nil}, dropBob: {http.StatusNoContent, nil},
		})
		defer f.Close()
		team := hyperspikeiov1.Team{Name: devs, Permission: teamWrite, Members: []string{alice}}

		_, err := reconciler(f).reconcileTeams(ctx, org(team), nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(routes(f)).To(ConsistOf(addAlice, dropBob))
	})

	It("sends unitsMap when creating a team", func() {
		f := newFakeGitea(map[string]fakeResponse{
			search: {http.StatusOK, g.TeamSearchResults{OK: true}}, createTm: {http.StatusCreated, inGitea}, listMem: users(),
		})
		defer f.Close()
		units := map[string]hyperspikeiov1.TeamUnitAccess{unitCode: teamWrite, unitWiki: teamRead}
		team := hyperspikeiov1.Team{Name: devs, Permission: teamWrite, UnitsMap: units}

		_, err := reconciler(f).reconcileTeams(ctx, org(team), nil)
		Expect(err).NotTo(HaveOccurred())
		w := f.writes()
		Expect(w[0].route).To(Equal(createTm))
		Expect(w[0].body).To(HaveKeyWithValue("units_map", map[string]any{unitCode: teamWrite, unitWiki: teamRead}))
	})

	It("edits a team whose per-unit access drifted, and leaves a matching one alone", func() {
		team := hyperspikeiov1.Team{Name: devs, Permission: teamWrite,
			UnitsMap: map[string]hyperspikeiov1.TeamUnitAccess{unitCode: teamWrite, unitWiki: teamRead}}
		units := map[string]string{unitCode: teamWrite, unitWiki: teamRead}

		drifted := &g.Team{ID: 7, Name: devs, Permission: g.AccessModeWrite, UnitsMap: map[string]string{unitCode: teamWrite, unitWiki: teamWrite}}
		f := newFakeGitea(map[string]fakeResponse{search: teams(drifted), editTeam: {http.StatusOK, inGitea}, listMem: users()})
		defer f.Close()
		_, err := reconciler(f).reconcileTeams(ctx, org(team), nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(routes(f)).To(Equal([]string{editTeam}))
		Expect(f.writes()[0].body).To(HaveKeyWithValue("units_map", map[string]any{unitCode: teamWrite, unitWiki: teamRead}))

		matching := &g.Team{ID: 7, Name: devs, Permission: g.AccessModeWrite, UnitsMap: units}
		f2 := newFakeGitea(map[string]fakeResponse{search: teams(matching), listMem: users()})
		defer f2.Close()
		_, err = reconciler(f2).reconcileTeams(ctx, org(team), nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(f2.writes()).To(BeEmpty())
	})

	It("resets a team without unitsMap whose units aren't all at its permission", func() {
		team := hyperspikeiov1.Team{Name: devs, Permission: teamWrite}
		uniform := &g.Team{ID: 7, Name: devs, Permission: g.AccessModeWrite, UnitsMap: map[string]string{unitCode: teamWrite, "repo.issues": teamWrite}}
		f := newFakeGitea(map[string]fakeResponse{search: teams(uniform), listMem: users()})
		defer f.Close()
		_, err := reconciler(f).reconcileTeams(ctx, org(team), nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(f.writes()).To(BeEmpty())

		mixed := &g.Team{ID: 7, Name: devs, Permission: g.AccessModeWrite, UnitsMap: map[string]string{unitCode: teamWrite, unitWiki: teamRead}}
		f2 := newFakeGitea(map[string]fakeResponse{search: teams(mixed), editTeam: {http.StatusOK, inGitea}, listMem: users()})
		defer f2.Close()
		_, err = reconciler(f2).reconcileTeams(ctx, org(team), nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(routes(f2)).To(Equal([]string{editTeam}))
	})

	// Gitea reports "none" as the permission of a team whose access is set
	// per unit; Forgejo reports the permission.
	It("compares Gitea's per-unit teams by their units, not their reported permission", func() {
		team := hyperspikeiov1.Team{Name: devs, Permission: teamWrite}
		matching := &g.Team{ID: 7, Name: devs, Permission: g.AccessModeNone,
			UnitsMap: map[string]string{unitCode: teamWrite, unitWiki: teamWrite}}
		f := newFakeGitea(map[string]fakeResponse{search: teams(matching), listMem: users()})
		defer f.Close()
		_, err := reconciler(f).reconcileTeams(ctx, org(team), nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(f.writes()).To(BeEmpty())

		drifted := &g.Team{ID: 7, Name: devs, Permission: g.AccessModeNone,
			UnitsMap: map[string]string{unitCode: teamRead, unitWiki: teamWrite}}
		f2 := newFakeGitea(map[string]fakeResponse{search: teams(drifted), editTeam: {http.StatusOK, inGitea}, listMem: users()})
		defer f2.Close()
		_, err = reconciler(f2).reconcileTeams(ctx, org(team), nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(routes(f2)).To(Equal([]string{editTeam}))

		// "none" with no units, or for an admin team, is still a drift.
		noUnits := &g.Team{ID: 7, Name: devs, Permission: g.AccessModeNone}
		f3 := newFakeGitea(map[string]fakeResponse{search: teams(noUnits), editTeam: {http.StatusOK, inGitea}, listMem: users()})
		defer f3.Close()
		_, err = reconciler(f3).reconcileTeams(ctx, org(team), nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(routes(f3)).To(Equal([]string{editTeam}))

		admin := hyperspikeiov1.Team{Name: devs, Permission: "admin"}
		f4 := newFakeGitea(map[string]fakeResponse{search: teams(matching), editTeam: {http.StatusOK, inGitea}, listMem: users()})
		defer f4.Close()
		_, err = reconciler(f4).reconcileTeams(ctx, org(admin), nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(routes(f4)).To(Equal([]string{editTeam}))
	})

	It("skips and reports a team with an unknown unit", func() {
		f := newFakeGitea(map[string]fakeResponse{search: teams(inGitea)})
		defer f.Close()
		o := org(hyperspikeiov1.Team{Name: devs, Permission: teamWrite,
			UnitsMap: map[string]hyperspikeiov1.TeamUnitAccess{"repo.nope": teamRead}})

		Expect(unknownUnits(o)).To(ConsistOf(`team "devs": unknown unit "repo.nope"`))
		_, err := reconciler(f).reconcileTeams(ctx, o, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(f.writes()).To(BeEmpty()) // not edited, and not deleted
	})

	DescribeTable("validates the API",
		func(team hyperspikeiov1.Team, message string) {
			o := &hyperspikeiov1.Org{
				ObjectMeta: metav1.ObjectMeta{Name: "units-validation", Namespace: DEFAULT},
				Spec:       hyperspikeiov1.OrgSpec{Instance: hyperspikeiov1.InstanceType{Name: "nowhere"}, Teams: []hyperspikeiov1.Team{team}},
			}
			err := k8sClient.Create(ctx, o)
			if message == "" {
				Expect(err).NotTo(HaveOccurred())
				cleanup(ctx, o)
				return
			}
			Expect(apierrors.IsInvalid(err)).To(BeTrue(), "%v", err)
			Expect(err.Error()).To(ContainSubstring(message))
		},
		Entry("valid", hyperspikeiov1.Team{Name: "t", Permission: teamRead,
			UnitsMap: map[string]hyperspikeiov1.TeamUnitAccess{unitCode: teamWrite}}, ""),
		Entry("bad access", hyperspikeiov1.Team{Name: "t",
			UnitsMap: map[string]hyperspikeiov1.TeamUnitAccess{unitCode: "admin"}}, "Unsupported value"),
		Entry("admin team", hyperspikeiov1.Team{Name: "t", Permission: "admin",
			UnitsMap: map[string]hyperspikeiov1.TeamUnitAccess{unitCode: teamRead}}, "admin and owner teams get every unit"),
		Entry("bad member policy", hyperspikeiov1.Team{Name: "t", MemberPolicy: "Sometimes"}, "Unsupported value"),
	)
})
