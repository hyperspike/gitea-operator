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
	"errors"
	"net/http"

	g "code.gitea.io/sdk/gitea"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	hyperspikeiov1 "hyperspike.io/forge-operator/api/v1"
)

func token(t string) func() (string, error) { return func() (string, error) { return t, nil } }

func noToken() (string, error) { return "", nil }

var _ = Describe("migrateRepo", func() {
	ctx := context.Background()
	alice := repoOwner{name: "alice", isUser: true}
	const src = "https://github.com/example/widgets.git"
	const repoPath = "/api/v1/repos/alice/" + testRepoName

	mrepo := func(spec hyperspikeiov1.MigrateRepoSpec) *hyperspikeiov1.MigrateRepo {
		if spec.URL == "" {
			spec.URL = src
		}
		return &hyperspikeiov1.MigrateRepo{ObjectMeta: metav1.ObjectMeta{Name: testRepoName}, Spec: spec}
	}

	It("migrates into a user account", func() {
		f := newFakeGitea(map[string]fakeResponse{
			"POST /api/v1/repos/migrate": {http.StatusCreated, g.Repository{Name: testRepoName}},
		})
		defer f.Close()

		res, err := migrateRepo(ctx, f.client(), alice, mrepo(hyperspikeiov1.MigrateRepoSpec{Service: "github", Mirror: true}), token("s3cret"))
		Expect(err).NotTo(HaveOccurred())
		Expect(res.migrated).To(BeTrue())

		w := f.writes()
		Expect(w).To(HaveLen(1))
		Expect(w[0].body).To(HaveKeyWithValue("repo_owner", "alice"))
		Expect(w[0].body).To(HaveKeyWithValue("repo_name", testRepoName))
		Expect(w[0].body).To(HaveKeyWithValue("clone_addr", src))
		Expect(w[0].body).To(HaveKeyWithValue("service", "github"))
		Expect(w[0].body).To(HaveKeyWithValue("mirror", true))
		Expect(w[0].body).To(HaveKeyWithValue("auth_token", "s3cret"))
	})

	It("does not migrate when the auth token can't be read", func() {
		f := newFakeGitea(nil)
		defer f.Close()

		failing := func() (string, error) { return "", errors.New(`authToken secret "gh" not found`) }
		res, err := migrateRepo(ctx, f.client(), alice, mrepo(hyperspikeiov1.MigrateRepoSpec{}), failing)
		Expect(err).To(MatchError(ContainSubstring(`authToken secret "gh"`)))
		Expect(res.missing).To(BeTrue())
		Expect(f.writes()).To(BeEmpty())
	})

	It("only reads the auth token when it has to migrate", func() {
		f := newFakeGitea(map[string]fakeResponse{
			"GET " + repoPath: {http.StatusOK, g.Repository{Name: testRepoName, OriginalURL: src}},
		})
		defer f.Close()

		called := false
		_, err := migrateRepo(ctx, f.client(), alice, mrepo(hyperspikeiov1.MigrateRepoSpec{}), func() (string, error) {
			called = true
			return "", nil
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(called).To(BeFalse())
	})

	It("reports a failed migration", func() {
		f := newFakeGitea(map[string]fakeResponse{
			"POST /api/v1/repos/migrate": {http.StatusUnprocessableEntity, map[string]string{"message": "clone failed"}},
		})
		defer f.Close()

		res, err := migrateRepo(ctx, f.client(), alice, mrepo(hyperspikeiov1.MigrateRepoSpec{}), noToken)
		Expect(err).To(MatchError(ContainSubstring("clone failed")))
		Expect(res.missing).To(BeTrue())
		Expect(res.migrated).To(BeFalse())
	})

	It("leaves an in-sync repo alone", func() {
		f := newFakeGitea(map[string]fakeResponse{
			"GET " + repoPath: {http.StatusOK, g.Repository{Name: testRepoName, OriginalURL: src}},
		})
		defer f.Close()

		res, err := migrateRepo(ctx, f.client(), alice, mrepo(hyperspikeiov1.MigrateRepoSpec{}), noToken)
		Expect(err).NotTo(HaveOccurred())
		Expect(res).To(Equal(migrateResult{}))
		Expect(f.writes()).To(BeEmpty())
	})

	It("syncs description and visibility changes to the existing repo", func() {
		f := newFakeGitea(map[string]fakeResponse{
			"GET " + repoPath:   {http.StatusOK, g.Repository{Name: testRepoName, Description: "old", OriginalURL: src}},
			"PATCH " + repoPath: {http.StatusOK, g.Repository{Name: testRepoName}},
		})
		defer f.Close()

		res, err := migrateRepo(ctx, f.client(), alice, mrepo(hyperspikeiov1.MigrateRepoSpec{Description: "new", Private: true}), noToken)
		Expect(err).NotTo(HaveOccurred())
		Expect(res.updated).To(BeTrue())

		w := f.writes()
		Expect(w).To(HaveLen(1))
		Expect(w[0].route).To(Equal("PATCH " + repoPath))
		Expect(w[0].body).To(HaveKeyWithValue("description", "new"))
		Expect(w[0].body).To(HaveKeyWithValue("private", true))
	})

	It("keeps the source description when the spec leaves it empty", func() {
		f := newFakeGitea(map[string]fakeResponse{
			"GET " + repoPath:   {http.StatusOK, g.Repository{Name: testRepoName, Description: "from github", OriginalURL: src}},
			"PATCH " + repoPath: {http.StatusOK, g.Repository{Name: testRepoName}},
		})
		defer f.Close()

		res, err := migrateRepo(ctx, f.client(), alice, mrepo(hyperspikeiov1.MigrateRepoSpec{Private: true}), noToken)
		Expect(err).NotTo(HaveOccurred())
		Expect(res.updated).To(BeTrue())

		w := f.writes()
		Expect(w).To(HaveLen(1))
		Expect(w[0].body).NotTo(HaveKey("description"))
		Expect(w[0].body).To(HaveKeyWithValue("private", true))
	})

	It("reports url and mirror changes it cannot apply", func() {
		f := newFakeGitea(map[string]fakeResponse{
			"GET " + repoPath: {http.StatusOK, g.Repository{Name: testRepoName, OriginalURL: "https://github.com/example/old.git"}},
		})
		defer f.Close()

		res, err := migrateRepo(ctx, f.client(), alice, mrepo(hyperspikeiov1.MigrateRepoSpec{Mirror: true}), noToken)
		Expect(err).NotTo(HaveOccurred())
		Expect(res.drift).To(ConsistOf("mirror", "url"))
		Expect(f.writes()).To(BeEmpty())
	})

	DescribeTable("treats equivalent clone URLs as the same remote",
		func(stored string) {
			Expect(sameRemote(stored, src)).To(BeTrue())
		},
		Entry("without .git", "https://github.com/example/widgets"),
		Entry("with a trailing slash", "https://github.com/example/widgets/"),
		Entry("with credentials", "https://token@github.com/example/widgets.git"),
		Entry("with an upper-case host", "https://GitHub.com/example/widgets.git"),
	)

	It("distinguishes different repositories", func() {
		Expect(sameRemote("https://github.com/example/gadgets.git", src)).To(BeFalse())
		Expect(sameRemote("https://gitlab.com/example/widgets.git", src)).To(BeFalse())
	})
})
