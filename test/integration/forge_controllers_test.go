//go:build integration

/*
Copyright 2026.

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

package integration

import (
	"context"
	"net/http"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	g "code.gitea.io/sdk/gitea"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	hyperv1 "hyperspike.io/gitea-operator/api/v1"
	"hyperspike.io/gitea-operator/internal/controller"
)

const (
	instanceName = "git"
	userName     = "alice"
	orgName      = "acme"
	teamName     = "developers"
	sshKey       = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIPOkJWuXVmXz4oYyZ7sTqRDYAD8f7S6v9uEYCV0MGkdm it@example.com"
)

// The User, Org and Repo reconcilers are run against each forge the operator
// supports, with the forge's API reached through hclient.Build exactly as in
// a cluster.
var _ = Describe("Forge controllers", func() {
	for _, kind := range forgeKinds {
		Context(kind.name, Ordered, func() {
			var (
				ctx   context.Context
				f     *forge
				ns    string
				api   *g.Client
				users *controller.UserReconciler
				orgs  *controller.OrgReconciler
				repos *controller.RepoReconciler
				migr  *controller.MigrateRepoReconciler
			)

			BeforeAll(func() {
				ctx = context.Background()
				var err error
				f, err = startForge(ctx, kind)
				DeferCleanup(f.terminate, context.Background())
				Expect(err).NotTo(HaveOccurred())
				api = f.api()

				ns = "it-" + kind.name
				Expect(k8sClient.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}})).To(Succeed())

				git := &hyperv1.Gitea{
					ObjectMeta: metav1.ObjectMeta{Name: instanceName, Namespace: ns},
					Spec:       hyperv1.GiteaSpec{Image: envOr(kind.imageEnv, kind.image)},
				}
				Expect(k8sClient.Create(ctx, git)).To(Succeed())
				git.Status.Ready = true
				Expect(k8sClient.Status().Update(ctx, git)).To(Succeed())
				registerForgeURL(git, f.URL)

				Expect(k8sClient.Create(ctx, &corev1.Secret{
					ObjectMeta: metav1.ObjectMeta{Name: instanceName + "-admin", Namespace: ns},
					Data:       map[string][]byte{"token": []byte(f.Token)},
				})).To(Succeed())

				scheme := k8sClient.Scheme()
				users = &controller.UserReconciler{Client: k8sClient, Scheme: scheme}
				orgs = &controller.OrgReconciler{Client: k8sClient, Scheme: scheme, Recorder: events.NewFakeRecorder(100)}
				repos = &controller.RepoReconciler{Client: k8sClient, Scheme: scheme}
				migr = &controller.MigrateRepoReconciler{Client: k8sClient, Scheme: scheme, Recorder: events.NewFakeRecorder(100)}
			})

			instance := func() hyperv1.InstanceType { return hyperv1.InstanceType{Name: instanceName} }
			key := func(name string) types.NamespacedName { return types.NamespacedName{Name: name, Namespace: ns} }

			Describe("User", func() {
				It("creates an active user with the password from its Secret", func() {
					Expect(k8sClient.Create(ctx, &corev1.Secret{
						ObjectMeta: metav1.ObjectMeta{Name: userName + "-password", Namespace: ns},
						Data:       map[string][]byte{"password": []byte("alice-Passw0rd!")},
					})).To(Succeed())
					Expect(k8sClient.Create(ctx, &hyperv1.User{
						ObjectMeta: metav1.ObjectMeta{Name: userName, Namespace: ns},
						Spec: hyperv1.UserSpec{
							Email:    userName + "@example.com",
							FullName: "Alice",
							SSHkeys:  []string{sshKey},
							Password: corev1.SecretKeySelector{
								LocalObjectReference: corev1.LocalObjectReference{Name: userName + "-password"},
								Key:                  "password",
							},
							Instance: instance(),
						},
					})).To(Succeed())

					mustReconcile(ctx, users, key(userName))

					u, _, err := api.GetUserInfo(userName)
					Expect(err).NotTo(HaveOccurred())
					Expect(u.Email).To(Equal(userName + "@example.com"))
					Expect(u.FullName).To(Equal("Alice"))
					Expect(u.IsActive).To(BeTrue())

					keys, _, err := api.ListPublicKeys(userName, g.ListPublicKeysOptions{})
					Expect(err).NotTo(HaveOccurred())
					Expect(keys).To(HaveLen(1))
					Expect(keys[0].Key).To(HavePrefix("ssh-ed25519 "))

					user := &hyperv1.User{}
					Expect(k8sClient.Get(ctx, key(userName), user)).To(Succeed())
					Expect(user.Status.Provisioned).To(BeTrue())
					Expect(user.Finalizers).NotTo(BeEmpty())

					// The password from the Secret signs the user in.
					basic, err := g.NewClient(f.URL, g.SetBasicAuth(userName, "alice-Passw0rd!"))
					Expect(err).NotTo(HaveOccurred())
					me, _, err := basic.GetMyUserInfo()
					Expect(err).NotTo(HaveOccurred())
					Expect(me.UserName).To(Equal(userName))
				})

				It("brings an existing user in line with the spec", func() {
					user := &hyperv1.User{}
					Expect(k8sClient.Get(ctx, key(userName), user)).To(Succeed())
					user.Spec.FullName = "Alice Liddell"
					user.Spec.Email = "liddell@example.com"
					Expect(k8sClient.Update(ctx, user)).To(Succeed())

					mustReconcile(ctx, users, key(userName))

					u, _, err := api.GetUserInfo(userName)
					Expect(err).NotTo(HaveOccurred())
					Expect(u.FullName).To(Equal("Alice Liddell"))
					Expect(u.Email).To(Equal("liddell@example.com"))
				})

				It("generates a password Secret when the referenced one is missing", func() {
					Expect(k8sClient.Create(ctx, &hyperv1.User{
						ObjectMeta: metav1.ObjectMeta{Name: "bob", Namespace: ns},
						Spec: hyperv1.UserSpec{
							Email: "bob@example.com",
							Password: corev1.SecretKeySelector{
								LocalObjectReference: corev1.LocalObjectReference{Name: "bob-password"},
								Key:                  "password",
							},
							Instance: instance(),
						},
					})).To(Succeed())

					mustReconcile(ctx, users, key("bob"))

					secret := &corev1.Secret{}
					Expect(k8sClient.Get(ctx, key("bob-password"), secret)).To(Succeed())
					Expect(secret.Data).To(HaveKeyWithValue("password", Not(BeEmpty())))
					_, _, err := api.GetUserInfo("bob")
					Expect(err).NotTo(HaveOccurred())
				})
			})

			Describe("Org", func() {
				It("creates the org and its team with members", func() {
					Expect(k8sClient.Create(ctx, &hyperv1.Org{
						ObjectMeta: metav1.ObjectMeta{Name: orgName, Namespace: ns},
						Spec: hyperv1.OrgSpec{
							FullName:    "Acme Corp",
							Description: "integration test org",
							Teams: []hyperv1.Team{{
								Name:       teamName,
								Permission: "write",
								Units:      []string{"repo.code", "repo.issues"},
								Members:    []string{userName},
							}},
							Instance: instance(),
						},
					})).To(Succeed())

					mustReconcile(ctx, orgs, key(orgName))

					o, _, err := api.GetOrg(orgName)
					Expect(err).NotTo(HaveOccurred())
					Expect(o.FullName).To(Equal("Acme Corp"))
					Expect(o.Description).To(Equal("integration test org"))

					teams, _, err := api.ListOrgTeams(orgName, g.ListTeamsOptions{})
					Expect(err).NotTo(HaveOccurred())
					var team *g.Team
					for _, t := range teams {
						if t.Name == teamName {
							team = t
						}
					}
					Expect(team).NotTo(BeNil(), "team %q in %v", teamName, teams)
					members, _, err := api.ListTeamMembers(team.ID, g.ListTeamMembersOptions{})
					Expect(err).NotTo(HaveOccurred())
					Expect(members).To(ContainElement(HaveField("UserName", userName)))

					org := &hyperv1.Org{}
					Expect(k8sClient.Get(ctx, key(orgName), org)).To(Succeed())
					Expect(org.Status.Provisioned).To(BeTrue())
					Expect(meta.IsStatusConditionTrue(org.Status.Conditions, "Ready")).To(BeTrue())
					Expect(meta.IsStatusConditionTrue(org.Status.Conditions, "TeamsSynced")).To(BeTrue(),
						"conditions: %+v", org.Status.Conditions)
				})
			})

			Describe("Repo", func() {
				It("creates repos under an org and a user", func() {
					Expect(k8sClient.Create(ctx, &hyperv1.Repo{
						ObjectMeta: metav1.ObjectMeta{Name: "widgets", Namespace: ns},
						Spec: hyperv1.RepoSpec{
							Description: "org repo",
							AutoInit:    true,
							Org:         &hyperv1.OrgRef{Name: orgName},
						},
					})).To(Succeed())
					Expect(k8sClient.Create(ctx, &hyperv1.Repo{
						ObjectMeta: metav1.ObjectMeta{Name: "dotfiles", Namespace: ns},
						Spec: hyperv1.RepoSpec{
							Description: "user repo",
							Private:     true,
							User:        &hyperv1.UserRef{Name: userName},
						},
					})).To(Succeed())

					mustReconcile(ctx, repos, key("widgets"))
					mustReconcile(ctx, repos, key("dotfiles"))

					r, _, err := api.GetRepo(orgName, "widgets")
					Expect(err).NotTo(HaveOccurred())
					Expect(r.Description).To(Equal("org repo"))
					Expect(r.Empty).To(BeFalse(), "auto_init should create an initial commit")

					r, _, err = api.GetRepo(userName, "dotfiles")
					Expect(err).NotTo(HaveOccurred())
					Expect(r.Private).To(BeTrue())

					repo := &hyperv1.Repo{}
					Expect(k8sClient.Get(ctx, key("widgets"), repo)).To(Succeed())
					Expect(repo.Status.Provisioned).To(BeTrue())
				})

				It("syncs description, visibility and archived state", func() {
					repo := &hyperv1.Repo{}
					Expect(k8sClient.Get(ctx, key("widgets"), repo)).To(Succeed())
					repo.Spec.Description = "changed"
					repo.Spec.Private = true
					repo.Spec.Archived = true
					Expect(k8sClient.Update(ctx, repo)).To(Succeed())

					mustReconcile(ctx, repos, key("widgets"))

					r, _, err := api.GetRepo(orgName, "widgets")
					Expect(err).NotTo(HaveOccurred())
					Expect(r.Description).To(Equal("changed"))
					Expect(r.Private).To(BeTrue())
					Expect(r.Archived).To(BeTrue())
				})

				It("deletes the forge repo with the Repo", func() {
					mustDelete(ctx, repos, &hyperv1.Repo{}, key("dotfiles"))
					_, resp, err := api.GetRepo(userName, "dotfiles")
					Expect(err).To(HaveOccurred())
					Expect(resp.StatusCode).To(Equal(http.StatusNotFound))
				})
			})

			// The forge migrates from itself: a public repo of the admin's,
			// cloned from inside the container.
			Describe("MigrateRepo", func() {
				const (
					upstream = "upstream"
					migrated = "upstream-copy"
					mirrored = "upstream-mirror"
				)
				source := func(repo string) string { return "http://localhost:3000/" + forgeAdmin + "/" + repo + ".git" }
				condition := func(name, condType string) *metav1.Condition {
					GinkgoHelper()
					m := &hyperv1.MigrateRepo{}
					Expect(k8sClient.Get(ctx, key(name), m)).To(Succeed())
					return meta.FindStatusCondition(m.Status.Conditions, condType)
				}

				BeforeAll(func() {
					_, _, err := api.CreateRepo(g.CreateRepoOption{Name: upstream, AutoInit: true, Description: "the source"})
					Expect(err).NotTo(HaveOccurred())
				})

				It("migrates a repo into an org", func() {
					Expect(k8sClient.Create(ctx, &hyperv1.MigrateRepo{
						ObjectMeta: metav1.ObjectMeta{Name: migrated, Namespace: ns},
						Spec: hyperv1.MigrateRepoSpec{
							Org:         &hyperv1.OrgRef{Name: orgName},
							URL:         source(upstream),
							Service:     "git",
							Description: "migrated",
						},
					})).To(Succeed())

					mustReconcile(ctx, migr, key(migrated))

					r, _, err := api.GetRepo(orgName, migrated)
					Expect(err).NotTo(HaveOccurred())
					Expect(r.Mirror).To(BeFalse())
					Expect(r.Empty).To(BeFalse(), "the source's commit is migrated")
					Expect(r.Description).To(Equal("migrated"))
					Expect(r.OriginalURL).To(Equal(source(upstream)))
					Expect(condition(migrated, "Ready")).To(HaveField("Status", metav1.ConditionTrue))
					Expect(condition(migrated, "Synced")).To(HaveField("Status", metav1.ConditionTrue))
				})

				It("syncs description and visibility to the migrated repo", func() {
					m := &hyperv1.MigrateRepo{}
					Expect(k8sClient.Get(ctx, key(migrated), m)).To(Succeed())
					m.Spec.Description = "migrated, then edited"
					m.Spec.Private = true
					Expect(k8sClient.Update(ctx, m)).To(Succeed())

					mustReconcile(ctx, migr, key(migrated))

					r, _, err := api.GetRepo(orgName, migrated)
					Expect(err).NotTo(HaveOccurred())
					Expect(r.Description).To(Equal("migrated, then edited"))
					Expect(r.Private).To(BeTrue())
				})

				It("reports a url change it can't apply, and leaves the repo alone", func() {
					m := &hyperv1.MigrateRepo{}
					Expect(k8sClient.Get(ctx, key(migrated), m)).To(Succeed())
					m.Spec.URL = source("elsewhere")
					Expect(k8sClient.Update(ctx, m)).To(Succeed())

					mustReconcile(ctx, migr, key(migrated))

					synced := condition(migrated, "Synced")
					Expect(synced).To(HaveField("Status", metav1.ConditionFalse))
					Expect(synced).To(HaveField("Reason", "ImmutableFieldChanged"))
					r, _, err := api.GetRepo(orgName, migrated)
					Expect(err).NotTo(HaveOccurred())
					Expect(r.OriginalURL).To(Equal(source(upstream)))
				})

				It("migrates a pull mirror into a user's account", func() {
					Expect(k8sClient.Create(ctx, &hyperv1.MigrateRepo{
						ObjectMeta: metav1.ObjectMeta{Name: mirrored, Namespace: ns},
						Spec: hyperv1.MigrateRepoSpec{
							User:   &hyperv1.UserRef{Name: userName},
							URL:    source(upstream),
							Mirror: true,
						},
					})).To(Succeed())

					mustReconcile(ctx, migr, key(mirrored))

					r, _, err := api.GetRepo(userName, mirrored)
					Expect(err).NotTo(HaveOccurred())
					Expect(r.Mirror).To(BeTrue())
					Expect(r.Description).To(BeEmpty(), "a plain git migration brings no metadata")
				})

				It("reports a failed migration, and removes the empty repo the forge leaves", func() {
					Expect(k8sClient.Create(ctx, &hyperv1.MigrateRepo{
						ObjectMeta: metav1.ObjectMeta{Name: "missing-source", Namespace: ns},
						Spec: hyperv1.MigrateRepoSpec{
							Org: &hyperv1.OrgRef{Name: orgName},
							URL: source("does-not-exist"),
						},
					})).To(Succeed())

					Eventually(func() *metav1.Condition {
						_, _ = migr.Reconcile(ctx, ctrl.Request{NamespacedName: key("missing-source")})
						return condition("missing-source", "Ready")
					}).Should(And(
						HaveField("Status", metav1.ConditionFalse),
						HaveField("Reason", "MigrationFailed"),
					))
					_, resp, err := api.GetRepo(orgName, "missing-source")
					Expect(err).To(HaveOccurred())
					Expect(resp.StatusCode).To(Equal(http.StatusNotFound))

					// So a later reconcile tries again, rather than finding
					// an empty repo and reporting it migrated.
					_, err = migr.Reconcile(ctx, ctrl.Request{NamespacedName: key("missing-source")})
					Expect(err).To(HaveOccurred())
					Expect(condition("missing-source", "Ready")).To(HaveField("Reason", "MigrationFailed"))
				})

				It("deletes the migrated repos with their MigrateRepos", func() {
					mustDelete(ctx, migr, &hyperv1.MigrateRepo{}, key(migrated))
					mustDelete(ctx, migr, &hyperv1.MigrateRepo{}, key(mirrored))
					mustDelete(ctx, migr, &hyperv1.MigrateRepo{}, key("missing-source"))
					for owner, name := range map[string]string{orgName: migrated, userName: mirrored} {
						_, resp, err := api.GetRepo(owner, name)
						Expect(err).To(HaveOccurred())
						Expect(resp.StatusCode).To(Equal(http.StatusNotFound))
					}
				})
			})

			Describe("deletion", func() {
				It("deletes the org once its repos are gone", func() {
					mustDelete(ctx, repos, &hyperv1.Repo{}, key("widgets"))
					mustDelete(ctx, orgs, &hyperv1.Org{}, key(orgName))
					_, resp, err := api.GetOrg(orgName)
					Expect(err).To(HaveOccurred())
					Expect(resp.StatusCode).To(Equal(http.StatusNotFound))
				})

				It("deletes the user", func() {
					mustDelete(ctx, users, &hyperv1.User{}, key(userName))
					_, resp, err := api.GetUserInfo(userName)
					Expect(err).To(HaveOccurred())
					Expect(resp.StatusCode).To(Equal(http.StatusNotFound))
				})
			})
		})
	}
})

// mustReconcile reconciles name until the reconciler stops asking to be
// requeued, failing on any error. Reconcilers that add a finalizer, or wait
// for a dependency, return early on the first pass.
func mustReconcile(ctx context.Context, r reconcile.Reconciler, name types.NamespacedName) {
	GinkgoHelper()
	for range 5 {
		res, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: name})
		Expect(err).NotTo(HaveOccurred())
		if res.IsZero() {
			return
		}
	}
	Fail("reconcile of " + name.String() + " kept requeueing")
}

// mustDelete deletes obj and reconciles it until its finalizer is released
// and it is gone from the API server.
func mustDelete(ctx context.Context, r reconcile.Reconciler, obj client.Object, name types.NamespacedName) {
	GinkgoHelper()
	Expect(k8sClient.Get(ctx, name, obj)).To(Succeed())
	Expect(k8sClient.Delete(ctx, obj)).To(Succeed())
	mustReconcile(ctx, r, name)
	Expect(client.IgnoreNotFound(k8sClient.Get(ctx, name, obj))).To(Succeed())
	Eventually(func() error { return k8sClient.Get(ctx, name, obj) }).Should(MatchError(ContainSubstring("not found")))
}
