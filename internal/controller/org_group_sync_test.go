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
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/events"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	hyperspikeiov1 "hyperspike.io/forge-operator/api/v1"
	hclient "hyperspike.io/forge-operator/internal/client"
)

var _ = Describe("Group-synced teams", func() {
	ctx := context.Background()
	const (
		platform = "platform"
		instance = "git"
	)
	authFor := func(name, inst string, m map[string]map[string][]string) hyperspikeiov1.Auth {
		return hyperspikeiov1.Auth{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: DEFAULT},
			Spec: hyperspikeiov1.AuthSpec{
				Instance:       hyperspikeiov1.InstanceType{Name: inst},
				GroupClaimName: "groups",
				GroupTeamMap:   m,
			},
		}
	}
	orgOn := func(name, gitea string) *hyperspikeiov1.Org {
		return &hyperspikeiov1.Org{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: DEFAULT},
			Spec:       hyperspikeiov1.OrgSpec{Instance: hyperspikeiov1.InstanceType{Name: gitea}},
		}
	}

	Describe("teamsMappedFromAuths", func() {
		It("collects the org's teams from Auths on the same instance, ignoring case", func() {
			org := orgOn("acme-k8s", instance)
			org.Spec.Name = "ACME"
			deleting := authFor("going", instance, map[string]map[string][]string{"eng": {"ACME": {"retired"}}})
			now := metav1.Now()
			deleting.DeletionTimestamp = &now
			auths := []hyperspikeiov1.Auth{
				authFor("idp", instance, map[string]map[string][]string{
					"eng": {"acme": {"Platform"}, "other": {"ops"}},
				}),
				authFor("elsewhere", "other-gitea", map[string]map[string][]string{"eng": {"ACME": {"sre"}}}),
				deleting,
			}

			Expect(teamsMappedFromAuths(org, auths)).To(Equal(groupMappedTeams{platform: true}))
		})
	})

	DescribeTable("effectiveMemberPolicy",
		func(policy hyperspikeiov1.TeamMemberPolicy, mapped bool, want hyperspikeiov1.TeamMemberPolicy) {
			team := &hyperspikeiov1.Team{Name: "Platform", MemberPolicy: policy}
			m := groupMappedTeams{}
			if mapped {
				m[platform] = true
			}
			Expect(effectiveMemberPolicy(team, m)).To(Equal(want))
		},
		Entry("unset, group-mapped: Ignore", hyperspikeiov1.TeamMemberPolicy(""), true, hyperspikeiov1.TeamMembersIgnore),
		Entry("unset, not mapped: Exact", hyperspikeiov1.TeamMemberPolicy(""), false, hyperspikeiov1.TeamMembersExact),
		Entry("explicit wins over the mapping", hyperspikeiov1.TeamMembersAdditive, true, hyperspikeiov1.TeamMembersAdditive),
		Entry("explicit Exact on a mapped team", hyperspikeiov1.TeamMembersExact, true, hyperspikeiov1.TeamMembersExact),
	)

	It("leaves a group-mapped team's members alone and keeps managing its settings", func() {
		f := newFakeGitea(map[string]fakeResponse{
			"GET /api/v1/orgs/acme/teams/search": {http.StatusOK, g.TeamSearchResults{OK: true, Data: []*g.Team{
				{ID: 7, Name: platform, Permission: g.AccessModeRead},
			}}},
			"PATCH /api/v1/teams/7": {http.StatusOK, g.Team{ID: 7, Name: platform}},
			// No members route: listing members would 404 and fail the test.
		})
		defer f.Close()
		r := &orgSync{OrgReconciler: &OrgReconciler{Recorder: events.NewFakeRecorder(10)}, h: &hclient.Client{Client: f.client()}}
		org := &hyperspikeiov1.Org{ObjectMeta: metav1.ObjectMeta{Name: testOrgName}, Spec: hyperspikeiov1.OrgSpec{
			Teams: []hyperspikeiov1.Team{{Name: platform, Permission: "write", Members: []string{"alice"}}},
		}}

		_, err := r.reconcileTeams(ctx, org, groupMappedTeams{platform: true})
		Expect(err).NotTo(HaveOccurred())
		w := f.writes()
		Expect(w).To(HaveLen(1))
		Expect(w[0].route).To(Equal("PATCH /api/v1/teams/7"))
	})

	It("requeues the Orgs on an Auth's instance", func() {
		same := orgOn("gs-same", instance)
		other := orgOn("gs-other", "other-gitea")
		for _, o := range []*hyperspikeiov1.Org{same, other} {
			Expect(k8sClient.Create(ctx, o)).To(Succeed())
			DeferCleanup(func() { cleanup(ctx, o) })
		}
		r := &OrgReconciler{Client: k8sClient}
		auth := authFor("idp", instance, nil)

		Expect(r.orgsForAuth(ctx, &auth)).To(ConsistOf(reconcile.Request{NamespacedName: client.ObjectKeyFromObject(same)}))
	})

	It("lists Auths to work out group-mapped teams", func() {
		auth := authFor("gs-idp", instance, map[string]map[string][]string{"eng": {"gs-org": {platform}}})
		auth.Spec.Provider = "openidConnect"
		auth.Spec.AutoDiscoveryURL = "https://oidc.example.com/.well-known/openid-configuration"
		auth.Spec.Scopes = []string{"openid"}
		auth.Spec.ClientID = corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: "s"}, Key: "id"}
		auth.Spec.ClientSecret = corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: "s"}, Key: "secret"}
		Expect(k8sClient.Create(ctx, &auth)).To(Succeed())
		DeferCleanup(func() { cleanup(ctx, &auth) })

		r := &OrgReconciler{Client: k8sClient}
		mapped, err := r.groupMappedTeams(ctx, orgOn("gs-org", instance))
		Expect(err).NotTo(HaveOccurred())
		Expect(mapped).To(HaveKey(platform))
	})
})
