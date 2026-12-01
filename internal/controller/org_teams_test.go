/*
Copyright 2024.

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

	hyperspikeiov1 "hyperspike.io/gitea-operator/api/v1"
	hclient "hyperspike.io/gitea-operator/internal/client"
)

var _ = Describe("Org team reconciliation", func() {
	It("removes undeclared teams but never Gitea's Owners team", func() {
		f := newFakeGitea(map[string]fakeResponse{
			"GET /api/v1/orgs/acme/teams/search": {http.StatusOK, g.TeamSearchResults{OK: true, Data: []*g.Team{
				{ID: 1, Name: giteaOwnersTeam},
				{ID: 2, Name: "stale"},
			}}},
			"DELETE /api/v1/teams/2": {http.StatusNoContent, nil},
		})
		defer f.Close()

		r := &OrgReconciler{h: &hclient.Client{Client: f.client()}}
		org := &hyperspikeiov1.Org{ObjectMeta: metav1.ObjectMeta{Name: "acme"}}
		Expect(r.reconcileTeams(context.Background(), org)).To(Succeed())

		w := f.writes()
		Expect(w).To(HaveLen(1))
		Expect(w[0].route).To(Equal("DELETE /api/v1/teams/2"))
	})
})
