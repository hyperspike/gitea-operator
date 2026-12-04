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
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"

	g "code.gitea.io/sdk/gitea"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	hyperspikeiov1 "hyperspike.io/forge-operator/api/v1"
)

// ensureRepoErr runs ensureRepo and joins its two errors.
func ensureRepoErr(ctx context.Context, h *g.Client, owner repoOwner, repo *hyperspikeiov1.Repo, settings func() error) error {
	extrasErr, err := ensureRepo(ctx, h, owner, repo, settings)
	return errors.Join(err, extrasErr)
}

const (
	testRepoName = "widgets"
	testOrgName  = "acme"
)

type fakeResponse struct {
	status int
	body   any
}

type fakeRequest struct {
	route string
	body  map[string]any
}

// fakeGitea serves canned responses keyed by "METHOD /path" and records every
// request it receives. Unknown routes return 404, like a missing repo.
type fakeGitea struct {
	*httptest.Server
	mu        sync.Mutex
	responses map[string]fakeResponse
	requests  []fakeRequest
}

// echoRequest, as a response body, answers with the request's body, as the
// forge answers a create or edit with what it saved.
type echoRequest struct{}

func newFakeGitea(responses map[string]fakeResponse) *fakeGitea {
	f := &fakeGitea{responses: responses}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		route := r.Method + " " + r.URL.Path
		req := fakeRequest{route: route}
		if b, _ := io.ReadAll(r.Body); len(b) > 0 {
			_ = json.Unmarshal(b, &req.body)
		}
		f.mu.Lock()
		f.requests = append(f.requests, req)
		f.mu.Unlock()

		resp, ok := f.responses[route]
		if !ok {
			resp = fakeResponse{status: http.StatusNotFound, body: map[string]string{"message": "not found"}}
		}
		if _, echo := resp.body.(echoRequest); echo {
			resp.body = req.body
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(resp.status)
		_ = json.NewEncoder(w).Encode(resp.body)
	}))
	return f
}

func (f *fakeGitea) client() *g.Client {
	c, err := g.NewClient(f.URL, g.SetGiteaVersion(""))
	Expect(err).NotTo(HaveOccurred())
	return c
}

// writes returns the non-GET requests the fake received.
func (f *fakeGitea) writes() []fakeRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []fakeRequest
	for _, r := range f.requests {
		if r.route[:4] != "GET " {
			out = append(out, r)
		}
	}
	return out
}

const (
	getWidgets   = "GET /api/v1/repos/alice/widgets"
	patchWidgets = "PATCH /api/v1/repos/alice/widgets"
)

var _ = Describe("Repo owner Gitea calls", func() {
	ctx := context.Background()
	alice := repoOwner{name: "alice", isUser: true}
	acme := repoOwner{name: testOrgName}

	repo := func(desc string, private bool) *hyperspikeiov1.Repo {
		return &hyperspikeiov1.Repo{
			ObjectMeta: metav1.ObjectMeta{Name: testRepoName},
			Spec:       hyperspikeiov1.RepoSpec{Description: desc, Private: private, AutoInit: true},
		}
	}

	Describe("ensureRepo", func() {
		It("creates a user repo through the admin API", func() {
			f := newFakeGitea(map[string]fakeResponse{
				"POST /api/v1/admin/users/alice/repos": {http.StatusCreated, g.Repository{Name: testRepoName}},
			})
			defer f.Close()

			Expect(ensureRepoErr(ctx, f.client(), alice, repo("things", true), nil)).To(Succeed())

			w := f.writes()
			Expect(w).To(HaveLen(1))
			Expect(w[0].route).To(Equal("POST /api/v1/admin/users/alice/repos"))
			Expect(w[0].body).To(HaveKeyWithValue("name", testRepoName))
			Expect(w[0].body).To(HaveKeyWithValue("description", "things"))
			Expect(w[0].body).To(HaveKeyWithValue("private", true))
			Expect(w[0].body).To(HaveKeyWithValue("auto_init", true))
		})

		It("creates an org repo through the org API", func() {
			f := newFakeGitea(map[string]fakeResponse{
				"POST /api/v1/orgs/acme/repos": {http.StatusCreated, g.Repository{Name: testRepoName}},
			})
			defer f.Close()

			Expect(ensureRepoErr(ctx, f.client(), acme, repo("", false), nil)).To(Succeed())

			w := f.writes()
			Expect(w).To(HaveLen(1))
			Expect(w[0].route).To(Equal("POST /api/v1/orgs/acme/repos"))
		})

		It("adds a push mirror to a new repo", func() {
			f := newFakeGitea(map[string]fakeResponse{
				"POST /api/v1/admin/users/alice/repos":          {http.StatusCreated, g.Repository{Name: testRepoName}},
				"GET /api/v1/repos/alice/widgets/push_mirrors":  {http.StatusOK, []g.PushMirrorResponse{}},
				"POST /api/v1/repos/alice/widgets/push_mirrors": {http.StatusOK, g.PushMirrorResponse{}},
			})
			defer f.Close()
			r := repo("", false)
			r.Spec.Mirror = &hyperspikeiov1.MirrorSpec{RemoteURL: "https://example.com/widgets.git"}

			Expect(ensureRepoErr(ctx, f.client(), alice, r, nil)).To(Succeed())

			w := f.writes()
			Expect(w).To(HaveLen(2))
			Expect(w[1].route).To(Equal("POST /api/v1/repos/alice/widgets/push_mirrors"))
			Expect(w[1].body).To(HaveKeyWithValue("remote_address", "https://example.com/widgets.git"))
		})

		Describe("push mirror on an existing repo", func() {
			const (
				mirrors = "/api/v1/repos/alice/widgets/push_mirrors"
				desc    = "things"
			)
			// inSync is the repo as the spec describes it, apart from mirrors.
			inSync := fakeResponse{http.StatusOK, g.Repository{Name: testRepoName, Description: desc, Private: true}}
			mirrored := func() *hyperspikeiov1.Repo {
				r := repo(desc, true)
				r.Spec.Mirror = &hyperspikeiov1.MirrorSpec{RemoteURL: "https://bot:secret@example.com/widgets.git"}
				return r
			}

			It("adds the mirror when the repo doesn't push there yet", func() {
				f := newFakeGitea(map[string]fakeResponse{
					getWidgets:        inSync,
					"GET " + mirrors:  {http.StatusOK, []g.PushMirrorResponse{{RemoteAddress: "https://example.com/other.git"}}},
					"POST " + mirrors: {http.StatusOK, g.PushMirrorResponse{}},
				})
				defer f.Close()

				Expect(ensureRepoErr(ctx, f.client(), alice, mirrored(), nil)).To(Succeed())
				w := f.writes()
				Expect(w).To(HaveLen(1))
				Expect(w[0].route).To(Equal("POST " + mirrors))
			})

			It("leaves a mirror that exists alone, matching it without credentials", func() {
				f := newFakeGitea(map[string]fakeResponse{
					getWidgets:       inSync,
					"GET " + mirrors: {http.StatusOK, []g.PushMirrorResponse{{RemoteAddress: "https://example.com/widgets"}}},
				})
				defer f.Close()

				Expect(ensureRepoErr(ctx, f.client(), alice, mirrored(), nil)).To(Succeed())
				Expect(f.writes()).To(BeEmpty())
			})

			It("returns the error when the mirror can't be created, so it is retried", func() {
				f := newFakeGitea(map[string]fakeResponse{
					getWidgets:       inSync,
					"GET " + mirrors: {http.StatusOK, []g.PushMirrorResponse{}},
					"POST " + mirrors: {http.StatusBadRequest, struct {
						Message string `json:"message"`
					}{"mirror refused"}},
				})
				defer f.Close()

				Expect(ensureRepoErr(ctx, f.client(), alice, mirrored(), nil)).To(MatchError(ContainSubstring("mirror refused")))
			})
		})

		It("leaves an up-to-date repo alone", func() {
			f := newFakeGitea(map[string]fakeResponse{
				getWidgets: {http.StatusOK, g.Repository{Name: testRepoName, Description: "things", Private: true}},
			})
			defer f.Close()

			Expect(ensureRepoErr(ctx, f.client(), alice, repo("things", true), nil)).To(Succeed())
			Expect(f.writes()).To(BeEmpty())
		})

		It("edits a repo whose description or visibility drifted", func() {
			f := newFakeGitea(map[string]fakeResponse{
				getWidgets:   {http.StatusOK, g.Repository{Name: testRepoName, Description: "old"}},
				patchWidgets: {http.StatusOK, g.Repository{Name: testRepoName}},
			})
			defer f.Close()

			Expect(ensureRepoErr(ctx, f.client(), alice, repo("new", true), nil)).To(Succeed())

			w := f.writes()
			Expect(w).To(HaveLen(1))
			Expect(w[0].route).To(Equal(patchWidgets))
			Expect(w[0].body).To(HaveKeyWithValue("description", "new"))
			Expect(w[0].body).To(HaveKeyWithValue("private", true))
		})

		It("sends only the fields that drifted", func() {
			f := newFakeGitea(map[string]fakeResponse{
				getWidgets:   {http.StatusOK, g.Repository{Name: testRepoName, Description: "stale", Private: true}},
				patchWidgets: {http.StatusOK, g.Repository{Name: testRepoName}},
			})
			defer f.Close()

			Expect(ensureRepoErr(ctx, f.client(), alice, repo("new", true), nil)).To(Succeed())

			w := f.writes()
			Expect(w).To(HaveLen(1))
			Expect(setFields(w[0].body)).To(Equal(map[string]any{"description": "new"}))
		})

		It("archives and unarchives a repo", func() {
			f := newFakeGitea(map[string]fakeResponse{
				getWidgets:   {http.StatusOK, g.Repository{Name: testRepoName, Description: "things"}},
				patchWidgets: {http.StatusOK, g.Repository{Name: testRepoName}},
			})
			defer f.Close()
			r := repo("things", false)
			r.Spec.Archived = true

			Expect(ensureRepoErr(ctx, f.client(), alice, r, nil)).To(Succeed())
			Expect(f.writes()).To(HaveLen(1))
			Expect(setFields(f.writes()[0].body)).To(Equal(map[string]any{"archived": true}))

			f2 := newFakeGitea(map[string]fakeResponse{
				getWidgets:   {http.StatusOK, g.Repository{Name: testRepoName, Description: "things", Archived: true}},
				patchWidgets: {http.StatusOK, g.Repository{Name: testRepoName}},
			})
			defer f2.Close()
			Expect(ensureRepoErr(ctx, f2.client(), alice, repo("things", false), nil)).To(Succeed())
			Expect(setFields(f2.writes()[0].body)).To(Equal(map[string]any{"archived": false}))
		})

		It("archives a repo even when its settings fail, reporting them apart", func() {
			f := newFakeGitea(map[string]fakeResponse{
				getWidgets:   {http.StatusOK, g.Repository{Name: testRepoName}},
				patchWidgets: {http.StatusOK, g.Repository{Name: testRepoName}},
			})
			defer f.Close()
			r := repo("", false)
			r.Spec.Archived = true

			extrasErr, err := ensureRepo(ctx, f.client(), alice, r, func() error { return errors.New("no webhook secret") })
			Expect(err).NotTo(HaveOccurred())
			Expect(extrasErr).To(MatchError("no webhook secret"))
			Expect(f.writes()).To(HaveLen(1))
			Expect(setFields(f.writes()[0].body)).To(Equal(map[string]any{"archived": true}))
		})

		It("leaves the settings of a repo that stays archived alone", func() {
			f := newFakeGitea(map[string]fakeResponse{
				getWidgets: {http.StatusOK, g.Repository{Name: testRepoName, Archived: true}},
			})
			defer f.Close()
			r := repo("", false)
			r.Spec.Archived = true

			called := false
			Expect(ensureRepoErr(ctx, f.client(), alice, r, func() error { called = true; return nil })).To(Succeed())
			Expect(called).To(BeFalse())
			Expect(f.writes()).To(BeEmpty())
		})

		It("still edits a repo whose settings fail", func() {
			f := newFakeGitea(map[string]fakeResponse{
				getWidgets:   {http.StatusOK, g.Repository{Name: testRepoName}},
				patchWidgets: {http.StatusOK, g.Repository{Name: testRepoName}},
			})
			defer f.Close()

			extrasErr, err := ensureRepo(ctx, f.client(), alice, repo("", true), func() error { return errors.New("label refused") })
			Expect(err).NotTo(HaveOccurred())
			Expect(extrasErr).To(MatchError("label refused"))
			Expect(f.writes()).To(HaveLen(1))
		})

		It("creates a repo archived by archiving it after creation", func() {
			f := newFakeGitea(map[string]fakeResponse{
				"POST /api/v1/admin/users/alice/repos": {http.StatusCreated, g.Repository{Name: testRepoName}},
				patchWidgets:                           {http.StatusOK, g.Repository{Name: testRepoName}},
			})
			defer f.Close()
			r := repo("", false)
			r.Spec.Archived = true

			Expect(ensureRepoErr(ctx, f.client(), alice, r, nil)).To(Succeed())
			w := f.writes()
			Expect(w).To(HaveLen(2))
			Expect(w[1].route).To(Equal(patchWidgets))
			Expect(setFields(w[1].body)).To(Equal(map[string]any{"archived": true}))
		})

		It("uses spec.name as the repository's name in Gitea", func() {
			f := newFakeGitea(map[string]fakeResponse{
				"POST /api/v1/orgs/acme/repos": {http.StatusCreated, g.Repository{Name: "docs"}},
			})
			defer f.Close()
			r := repo("", false)
			r.Name = "acme-docs"
			r.Spec.Name = "docs"

			Expect(ensureRepoErr(ctx, f.client(), acme, r, nil)).To(Succeed())
			w := f.writes()
			Expect(w).To(HaveLen(1))
			Expect(w[0].body).To(HaveKeyWithValue("name", "docs"))
			f.mu.Lock()
			defer f.mu.Unlock()
			Expect(f.requests[0].route).To(Equal("GET /api/v1/repos/acme/docs"))
		})

		It("does not create a repo when the lookup fails for another reason", func() {
			f := newFakeGitea(map[string]fakeResponse{
				getWidgets: {http.StatusInternalServerError, map[string]string{"message": "boom"}},
			})
			defer f.Close()

			Expect(ensureRepoErr(ctx, f.client(), alice, repo("", false), nil)).NotTo(Succeed())
			Expect(f.writes()).To(BeEmpty())
		})
	})

	Describe("deleteGiteaRepo", func() {
		It("deletes the repo from the owner's account", func() {
			f := newFakeGitea(map[string]fakeResponse{
				"DELETE /api/v1/repos/alice/widgets": {http.StatusNoContent, nil},
			})
			defer f.Close()

			Expect(deleteGiteaRepo(f.client(), alice, testRepoName)).To(Succeed())
			Expect(f.writes()).To(HaveLen(1))
		})

		It("treats an already-deleted repo as success", func() {
			f := newFakeGitea(nil)
			defer f.Close()

			Expect(deleteGiteaRepo(f.client(), alice, testRepoName)).To(Succeed())
		})
	})
})

// setFields drops the null fields the SDK sends on every edit, leaving the
// ones the request actually sets.
func setFields(body any) map[string]any {
	out := map[string]any{}
	m, _ := body.(map[string]any)
	for k, v := range m {
		if v != nil {
			out[k] = v
		}
	}
	return out
}
