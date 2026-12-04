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

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	hyperspikeiov1 "hyperspike.io/forge-operator/api/v1"
)

var _ = Describe("Repo Controller", func() {
	ctx := context.Background()
	key := types.NamespacedName{Name: "repo-test", Namespace: DEFAULT}
	const (
		giteaName = "repo-test-gitea"
		orgName   = "repo-test-org"
		userName  = "repo-test-user"
	)

	newRepo := func(user *hyperspikeiov1.UserRef, org *hyperspikeiov1.OrgRef) {
		repo := &hyperspikeiov1.Repo{
			ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace},
			Spec:       hyperspikeiov1.RepoSpec{User: user, Org: org},
		}
		Expect(k8sClient.Create(ctx, repo)).To(Succeed())
	}
	reconcileRepo := func() (reconcile.Result, error) {
		r := &RepoReconciler{Client: k8sClient, Scheme: k8sClient.Scheme()}
		return r.Reconcile(ctx, reconcile.Request{NamespacedName: key})
	}

	AfterEach(func() {
		cleanup(ctx, &hyperspikeiov1.Repo{ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: DEFAULT}})
		cleanup(ctx, &hyperspikeiov1.User{ObjectMeta: metav1.ObjectMeta{Name: userName, Namespace: DEFAULT}})
		cleanup(ctx, &hyperspikeiov1.Org{ObjectMeta: metav1.ObjectMeta{Name: orgName, Namespace: DEFAULT}})
		cleanup(ctx, &hyperspikeiov1.Forge{ObjectMeta: metav1.ObjectMeta{Name: giteaName, Namespace: DEFAULT}})
	})

	It("rejects a repo with no owner", func() {
		newRepo(nil, nil)
		_, err := reconcileRepo()
		Expect(err).To(MatchError(errNoRepoOwner))
	})

	It("rejects a repo with both a user and an org owner", func() {
		newRepo(&hyperspikeiov1.UserRef{Name: userName}, &hyperspikeiov1.OrgRef{Name: orgName})
		_, err := reconcileRepo()
		Expect(err).To(MatchError(errTwoRepoOwners))
	})

	It("waits for an owning user that does not exist", func() {
		newRepo(&hyperspikeiov1.UserRef{Name: userName}, nil)
		res, err := reconcileRepo()
		repo := &hyperspikeiov1.Repo{}
		Expect(k8sClient.Get(ctx, key, repo)).To(Succeed())
		expectWaiting(res, err, repo.Status.Conditions, "OwnerNotFound")
	})

	It("waits while the owning user is not provisioned", func() {
		newGitea(ctx, giteaName)
		newUser(ctx, userName, giteaName)
		newRepo(&hyperspikeiov1.UserRef{Name: userName}, nil)
		res, err := reconcileRepo()
		repo := &hyperspikeiov1.Repo{}
		Expect(k8sClient.Get(ctx, key, repo)).To(Succeed())
		expectWaiting(res, err, repo.Status.Conditions, "OwnerNotReady")
	})

	It("waits while the owning org is not provisioned", func() {
		newGitea(ctx, giteaName)
		newOrg(ctx, orgName, giteaName)
		newRepo(nil, &hyperspikeiov1.OrgRef{Name: orgName})
		res, err := reconcileRepo()
		repo := &hyperspikeiov1.Repo{}
		Expect(k8sClient.Get(ctx, key, repo)).To(Succeed())
		expectWaiting(res, err, repo.Status.Conditions, "OwnerNotReady")
	})

	It("waits while the owner's Gitea instance is not ready", func() {
		newGitea(ctx, giteaName)
		newUser(ctx, userName, giteaName)
		markProvisioned(ctx, &hyperspikeiov1.User{ObjectMeta: metav1.ObjectMeta{Name: userName, Namespace: DEFAULT}})
		newRepo(&hyperspikeiov1.UserRef{Name: userName}, nil)
		res, err := reconcileRepo()
		repo := &hyperspikeiov1.Repo{}
		Expect(k8sClient.Get(ctx, key, repo)).To(Succeed())
		expectWaiting(res, err, repo.Status.Conditions, "OwnerNotReady")
	})

	It("validates teams, settings and branch protections", func() {
		create := func(spec hyperspikeiov1.RepoSpec) error {
			return k8sClient.Create(ctx, &hyperspikeiov1.Repo{
				ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace}, Spec: spec})
		}
		user := &hyperspikeiov1.UserRef{Name: userName}
		Expect(create(hyperspikeiov1.RepoSpec{User: user, Teams: []string{testTeam}})).
			To(MatchError(ContainSubstring("teams need an org")))
		Expect(create(hyperspikeiov1.RepoSpec{User: user, BranchProtections: []hyperspikeiov1.BranchProtection{{
			Rule: testRule, MergeAllowlistTeams: []string{"release"}}}})).
			To(MatchError(ContainSubstring("branch protection teams need an org")))
		Expect(create(hyperspikeiov1.RepoSpec{User: user, BranchProtections: []hyperspikeiov1.BranchProtection{{
			Rule: testRule, EnableForcePush: true}}})).
			To(MatchError(ContainSubstring("enableForcePush needs enablePush")))
		Expect(create(hyperspikeiov1.RepoSpec{User: user, Settings: &hyperspikeiov1.RepoSettings{
			AllowSquashMerge: new(false), DefaultMergeStyle: "squash"}})).
			To(MatchError(ContainSubstring("defaultMergeStyle must be a merge style the settings allow")))
		Expect(create(hyperspikeiov1.RepoSpec{User: user, Settings: &hyperspikeiov1.RepoSettings{
			HasPullRequests: new(false), AllowRebase: new(true)}})).
			To(MatchError(ContainSubstring("pull request settings need hasPullRequests")))
		Expect(create(hyperspikeiov1.RepoSpec{User: user, Settings: &hyperspikeiov1.RepoSettings{
			AllowRebaseUpdate: new(false), DefaultUpdateStyle: "rebase"}})).
			To(MatchError(ContainSubstring("defaultUpdateStyle rebase needs allowRebaseUpdate")))
		Expect(create(hyperspikeiov1.RepoSpec{User: user, Settings: &hyperspikeiov1.RepoSettings{
			HasProjects: new(false), ProjectsMode: "repo"}})).
			To(MatchError(ContainSubstring("projectsMode needs hasProjects")))

		Expect(create(hyperspikeiov1.RepoSpec{Org: &hyperspikeiov1.OrgRef{Name: orgName}, Teams: []string{testTeam},
			Settings: &hyperspikeiov1.RepoSettings{HasPullRequests: new(true), AllowSquashMerge: new(true),
				DefaultMergeStyle: "squash"},
			BranchProtections: []hyperspikeiov1.BranchProtection{{Rule: testRule, EnablePush: true,
				EnableForcePush: true, ForcePushAllowlistTeams: []string{"release"}}}})).To(Succeed())
	})

	It("releases its finalizer on deletion once the owner is gone", func() {
		newRepo(&hyperspikeiov1.UserRef{Name: userName}, nil)
		repo := &hyperspikeiov1.Repo{}
		Expect(k8sClient.Get(ctx, key, repo)).To(Succeed())
		controllerutil.AddFinalizer(repo, repoFinalizer)
		Expect(k8sClient.Update(ctx, repo)).To(Succeed())
		Expect(k8sClient.Delete(ctx, repo)).To(Succeed())

		_, err := reconcileRepo()
		Expect(err).NotTo(HaveOccurred())
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, key, repo))).To(BeTrue())
	})
})
