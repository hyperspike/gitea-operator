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
	"slices"
	"strings"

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

	hyperv1 "hyperspike.io/forge-operator/api/v1"
	"hyperspike.io/forge-operator/internal/controller"
)

const (
	instanceName = "git"
	userName     = "alice"
	orgName      = "acme"
	teamName     = "developers"
	permWrite    = "write"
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
				runrs *controller.RunnerReconciler
				oauth *controller.OAuthAppReconciler
				// orgEvents and userEvents record the Org and User
				// reconcilers' events.
				orgEvents  *events.FakeRecorder
				userEvents *events.FakeRecorder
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

				git := &hyperv1.Forge{
					ObjectMeta: metav1.ObjectMeta{Name: instanceName, Namespace: ns},
					Spec:       hyperv1.ForgeSpec{Image: envOr(kind.imageEnv, kind.image)},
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
				userEvents = events.NewFakeRecorder(1000)
				users = &controller.UserReconciler{Client: k8sClient, Scheme: scheme, Recorder: userEvents}
				orgEvents = events.NewFakeRecorder(1000)
				orgs = &controller.OrgReconciler{Client: k8sClient, Scheme: scheme, Recorder: orgEvents}
				repos = &controller.RepoReconciler{Client: k8sClient, Scheme: scheme}
				runrs = &controller.RunnerReconciler{Client: k8sClient, Scheme: scheme, Recorder: events.NewFakeRecorder(100)}
				migr = &controller.MigrateRepoReconciler{Client: k8sClient, Scheme: scheme, Recorder: events.NewFakeRecorder(100)}
				oauth = &controller.OAuthAppReconciler{Client: k8sClient, Scheme: scheme, Recorder: events.NewFakeRecorder(100)}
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
					Expect(meta.IsStatusConditionTrue(user.Status.Conditions, "Ready")).To(BeTrue())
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
								Permission: permWrite,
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

			// Teams in the org created above, against the forge's own team
			// API: alice is the declared member, bob a user the forge has.
			Describe("Teams", func() {
				const reviewers = "reviewers"

				findTeam := func(name string) *g.Team {
					GinkgoHelper()
					teams, _, err := api.ListOrgTeams(orgName, g.ListTeamsOptions{})
					Expect(err).NotTo(HaveOccurred())
					for _, t := range teams {
						if t.Name == name {
							return t
						}
					}
					return nil
				}
				members := func(team string) []string {
					GinkgoHelper()
					t := findTeam(team)
					Expect(t).NotTo(BeNil(), "team %q", team)
					users, _, err := api.ListTeamMembers(t.ID, g.ListTeamMembersOptions{})
					Expect(err).NotTo(HaveOccurred())
					names := make([]string, 0, len(users))
					for _, u := range users {
						names = append(names, u.UserName)
					}
					return names
				}
				updateOrg := func(mutate func(*hyperv1.Org)) {
					GinkgoHelper()
					org := &hyperv1.Org{}
					Expect(k8sClient.Get(ctx, key(orgName), org)).To(Succeed())
					mutate(org)
					Expect(k8sClient.Update(ctx, org)).To(Succeed())
					mustReconcile(ctx, orgs, key(orgName))
				}
				teamSpec := func(org *hyperv1.Org, name string) *hyperv1.Team {
					for i := range org.Spec.Teams {
						if org.Spec.Teams[i].Name == name {
							return &org.Spec.Teams[i]
						}
					}
					Fail("no team " + name + " in the spec")
					return nil
				}
				teamsSynced := func() *metav1.Condition {
					GinkgoHelper()
					org := &hyperv1.Org{}
					Expect(k8sClient.Get(ctx, key(orgName), org)).To(Succeed())
					return meta.FindStatusCondition(org.Status.Conditions, "TeamsSynced")
				}

				It("leaves a team that matches the spec alone", func() {
					// Drain what earlier reconciles recorded.
					for len(orgEvents.Events) > 0 {
						<-orgEvents.Events
					}
					mustReconcile(ctx, orgs, key(orgName))
					var recorded []string
					for len(orgEvents.Events) > 0 {
						recorded = append(recorded, <-orgEvents.Events)
					}
					Expect(recorded).NotTo(ContainElement(ContainSubstring("TeamUpdated")))
				})

				It("brings a team edited in the forge back to the spec", func() {
					t := findTeam(teamName)
					desc := "edited in the forge"
					_, err := api.EditTeam(t.ID, g.EditTeamOption{
						Name: teamName, Description: &desc, Permission: g.AccessModeRead,
						UnitsMap: map[string]string{"repo.code": "read"},
					})
					Expect(err).NotTo(HaveOccurred())

					mustReconcile(ctx, orgs, key(orgName))

					t = findTeam(teamName)
					// Gitea reports "none" for a team whose access is set per
					// unit, Forgejo the permission; the units are what count.
					Expect(t.Permission).To(Or(Equal(g.AccessModeWrite), Equal(g.AccessModeNone)))
					Expect(t.Description).To(BeEmpty())
					Expect(t.UnitsMap).To(HaveKeyWithValue("repo.code", "write"))
					Expect(t.UnitsMap).To(HaveKeyWithValue("repo.issues", "write"))
				})

				It("removes a member added in the forge, by default", func() {
					_, err := api.AddTeamMember(findTeam(teamName).ID, "bob")
					Expect(err).NotTo(HaveOccurred())

					mustReconcile(ctx, orgs, key(orgName))

					Expect(members(teamName)).To(ConsistOf(userName))
				})

				It("keeps a member added in the forge with the Additive policy", func() {
					updateOrg(func(o *hyperv1.Org) { teamSpec(o, teamName).MemberPolicy = hyperv1.TeamMembersAdditive })
					_, err := api.AddTeamMember(findTeam(teamName).ID, "bob")
					Expect(err).NotTo(HaveOccurred())

					mustReconcile(ctx, orgs, key(orgName))

					Expect(members(teamName)).To(ConsistOf(userName, "bob"))
				})

				It("leaves membership alone with the Ignore policy", func() {
					updateOrg(func(o *hyperv1.Org) { teamSpec(o, teamName).MemberPolicy = hyperv1.TeamMembersIgnore })
					_, err := api.RemoveTeamMember(findTeam(teamName).ID, userName)
					Expect(err).NotTo(HaveOccurred())

					mustReconcile(ctx, orgs, key(orgName))

					Expect(members(teamName)).To(ConsistOf("bob"))

					By("going back to Exact")
					updateOrg(func(o *hyperv1.Org) { teamSpec(o, teamName).MemberPolicy = hyperv1.TeamMembersExact })
					Expect(members(teamName)).To(ConsistOf(userName))
				})

				It("sets per-unit access from unitsMap", func() {
					updateOrg(func(o *hyperv1.Org) {
						o.Spec.Teams = append(o.Spec.Teams, hyperv1.Team{
							Name:       reviewers,
							Permission: "read",
							UnitsMap: map[string]hyperv1.TeamUnitAccess{
								"repo.code":  "read",
								"repo.pulls": "write",
							},
						})
					})

					t := findTeam(reviewers)
					Expect(t).NotTo(BeNil())
					Expect(t.UnitsMap).To(HaveKeyWithValue("repo.code", "read"))
					Expect(t.UnitsMap).To(HaveKeyWithValue("repo.pulls", "write"))
					Expect(t.UnitsMap).NotTo(HaveKeyWithValue("repo.wiki", Or(Equal("read"), Equal("write"))))
					Expect(teamsSynced()).To(HaveField("Status", metav1.ConditionTrue))
				})

				It("reports a team with an unknown unit and leaves it unchanged", func() {
					updateOrg(func(o *hyperv1.Org) {
						teamSpec(o, reviewers).UnitsMap["repo.bogus"] = "read"
						teamSpec(o, reviewers).UnitsMap["repo.code"] = "write"
					})

					Expect(teamsSynced()).To(And(
						HaveField("Status", metav1.ConditionFalse),
						HaveField("Reason", "UnknownUnit"),
					))
					Expect(findTeam(reviewers).UnitsMap).To(HaveKeyWithValue("repo.code", "read"))

					updateOrg(func(o *hyperv1.Org) { delete(teamSpec(o, reviewers).UnitsMap, "repo.bogus") })
					Expect(teamsSynced()).To(HaveField("Status", metav1.ConditionTrue))
					Expect(findTeam(reviewers).UnitsMap).To(HaveKeyWithValue("repo.code", "write"))
				})

				It("deletes a team the spec drops, but not one made in the forge, or Owners", func() {
					_, _, err := api.CreateTeam(orgName, g.CreateTeamOption{
						Name: "made-by-hand", Permission: g.AccessModeRead, Units: []g.RepoUnitType{g.RepoUnitCode},
					})
					Expect(err).NotTo(HaveOccurred())

					mustReconcile(ctx, orgs, key(orgName))
					Expect(findTeam("made-by-hand")).NotTo(BeNil())

					updateOrg(func(o *hyperv1.Org) {
						o.Spec.Teams = slices.DeleteFunc(o.Spec.Teams, func(t hyperv1.Team) bool { return t.Name == reviewers })
					})

					Expect(findTeam(reviewers)).To(BeNil())
					Expect(findTeam("made-by-hand")).NotTo(BeNil())
					Expect(findTeam("Owners")).NotTo(BeNil())
					Expect(findTeam(teamName)).NotTo(BeNil())

					org := &hyperv1.Org{}
					Expect(k8sClient.Get(ctx, key(orgName), org)).To(Succeed())
					Expect(org.Status.Teams).To(Equal([]string{teamName}))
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
					Expect(meta.IsStatusConditionTrue(repo.Status.Conditions, "Ready")).To(BeTrue())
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

			// Runner pods don't run under envtest; this covers getting the
			// registration token from the forge and storing it.
			Describe("Runner", func() {
				It("stores an org's runner registration token from the forge", func() {
					Expect(k8sClient.Create(ctx, &hyperv1.Runner{
						ObjectMeta: metav1.ObjectMeta{Name: "acme-runners", Namespace: ns},
						Spec:       hyperv1.RunnerSpec{Replicas: new(int32(1)), Org: &hyperv1.OrgRef{Name: orgName}},
					})).To(Succeed())

					mustReconcile(ctx, runrs, key("acme-runners"))

					secret := &corev1.Secret{}
					Expect(k8sClient.Get(ctx, key("acme-runners"), secret)).To(Succeed())
					Expect(secret.Data).To(HaveKeyWithValue("token", Not(BeEmpty())))
					runner := &hyperv1.Runner{}
					Expect(k8sClient.Get(ctx, key("acme-runners"), runner)).To(Succeed())
					Expect(runner.Status.Provisioned).To(BeTrue())
					Expect(meta.IsStatusConditionTrue(runner.Status.Conditions, "Ready")).To(BeTrue())
				})

				It("stores an instance-wide registration token, and fetches it again to scale up", func() {
					inst := instance()
					Expect(k8sClient.Create(ctx, &hyperv1.Runner{
						ObjectMeta: metav1.ObjectMeta{Name: "site-runners", Namespace: ns},
						Spec:       hyperv1.RunnerSpec{Replicas: new(int32(1)), Instance: &inst},
					})).To(Succeed())

					mustReconcile(ctx, runrs, key("site-runners"))
					secret := &corev1.Secret{}
					Expect(k8sClient.Get(ctx, key("site-runners"), secret)).To(Succeed())
					first := string(secret.Data["token"])
					Expect(first).NotTo(BeEmpty())
					runner := &hyperv1.Runner{}
					Expect(k8sClient.Get(ctx, key("site-runners"), runner)).To(Succeed())
					Expect(meta.IsStatusConditionTrue(runner.Status.Conditions, "Ready")).To(BeTrue())

					// A token reset in the forge leaves a stale one stored.
					// Nothing new registers, so it stays until runners scale
					// up, when the forge's current token is fetched again.
					secret.Data["token"] = []byte("stale")
					Expect(k8sClient.Update(ctx, secret)).To(Succeed())
					mustReconcile(ctx, runrs, key("site-runners"))
					Expect(k8sClient.Get(ctx, key("site-runners"), secret)).To(Succeed())
					Expect(string(secret.Data["token"])).To(Equal("stale"))

					Expect(k8sClient.Get(ctx, key("site-runners"), runner)).To(Succeed())
					runner.Spec.Replicas = new(int32(2))
					Expect(k8sClient.Update(ctx, runner)).To(Succeed())
					mustReconcile(ctx, runrs, key("site-runners"))
					Expect(k8sClient.Get(ctx, key("site-runners"), secret)).To(Succeed())
					Expect(string(secret.Data["token"])).To(Equal(first))

					mustDelete(ctx, runrs, &hyperv1.Runner{}, key("site-runners"))
				})

				It("reports why there is no token for an org the forge doesn't have", func() {
					Expect(k8sClient.Create(ctx, &hyperv1.Org{
						ObjectMeta: metav1.ObjectMeta{Name: "not-in-forge", Namespace: ns},
						Spec:       hyperv1.OrgSpec{Instance: instance()},
					})).To(Succeed())
					Expect(k8sClient.Create(ctx, &hyperv1.Runner{
						ObjectMeta: metav1.ObjectMeta{Name: "orphan-runners", Namespace: ns},
						Spec:       hyperv1.RunnerSpec{Replicas: new(int32(1)), Org: &hyperv1.OrgRef{Name: "not-in-forge"}},
					})).To(Succeed())

					_, err := runrs.Reconcile(ctx, ctrl.Request{NamespacedName: key("orphan-runners")})
					Expect(err).To(MatchError(ContainSubstring("404")))

					objMeta := func(name string) metav1.ObjectMeta { return metav1.ObjectMeta{Name: name, Namespace: ns} }
					Expect(k8sClient.Delete(ctx, &hyperv1.Runner{ObjectMeta: objMeta("orphan-runners")})).To(Succeed())
					Expect(k8sClient.Delete(ctx, &hyperv1.Org{ObjectMeta: objMeta("not-in-forge")})).To(Succeed())
				})
			})

			// A connection reaches the same forge without a Gitea resource,
			// through a URL and an admin token Secret.
			Describe("Connection", func() {
				const (
					connOrg    = "external-org"
					connUser   = "external-user"
					connRunner = "external-runners"
					tokenName  = "external-admin-token"
				)
				conn := func() hyperv1.InstanceType {
					return hyperv1.InstanceType{Connection: &hyperv1.GiteaConnection{
						URL: f.URL,
						TokenSecretRef: corev1.SecretKeySelector{
							LocalObjectReference: corev1.LocalObjectReference{Name: tokenName}, Key: adminTokenKey},
					}}
				}

				It("manages an org and a user on a forge it doesn't deploy", func() {
					Expect(k8sClient.Create(ctx, &corev1.Secret{
						ObjectMeta: metav1.ObjectMeta{Name: tokenName, Namespace: ns},
						Data:       map[string][]byte{adminTokenKey: []byte(f.Token)},
					})).To(Succeed())
					Expect(k8sClient.Create(ctx, &hyperv1.Org{
						ObjectMeta: metav1.ObjectMeta{Name: connOrg, Namespace: ns},
						Spec:       hyperv1.OrgSpec{Instance: conn()},
					})).To(Succeed())
					mustReconcile(ctx, orgs, key(connOrg))
					_, _, err := api.GetOrg(connOrg)
					Expect(err).NotTo(HaveOccurred())

					Expect(k8sClient.Create(ctx, &hyperv1.User{
						ObjectMeta: metav1.ObjectMeta{Name: connUser, Namespace: ns},
						Spec:       hyperv1.UserSpec{Email: connUser + "@example.com", Instance: conn()},
					})).To(Succeed())
					mustReconcile(ctx, users, key(connUser))
					_, _, err = api.GetUserInfo(connUser)
					Expect(err).NotTo(HaveOccurred())

					mustDelete(ctx, orgs, &hyperv1.Org{}, key(connOrg))
					_, resp, err := api.GetOrg(connOrg)
					Expect(err).To(HaveOccurred())
					Expect(resp.StatusCode).To(Equal(http.StatusNotFound))
					mustDelete(ctx, users, &hyperv1.User{}, key(connUser))
				})

				It("registers runners instance-wide through a connection", func() {
					inst := conn()
					Expect(k8sClient.Create(ctx, &hyperv1.Runner{
						ObjectMeta: metav1.ObjectMeta{Name: connRunner, Namespace: ns},
						Spec:       hyperv1.RunnerSpec{Replicas: new(int32(1)), Instance: &inst},
					})).To(Succeed())
					mustReconcile(ctx, runrs, key(connRunner))

					secret := &corev1.Secret{}
					Expect(k8sClient.Get(ctx, key(connRunner), secret)).To(Succeed())
					Expect(secret.Data).To(HaveKeyWithValue(adminTokenKey, Not(BeEmpty())))
					runner := &hyperv1.Runner{}
					Expect(k8sClient.Get(ctx, key(connRunner), runner)).To(Succeed())
					Expect(runner.Status.URL).To(Equal(f.URL))
					mustDelete(ctx, runrs, &hyperv1.Runner{}, key(connRunner))
				})
			})

			Describe("OAuthApp", func() {
				const appName = "argocd"
				secretKey := func() types.NamespacedName { return key(appName + "-oauth-client") }
				credentials := func() *corev1.Secret {
					GinkgoHelper()
					s := &corev1.Secret{}
					Expect(k8sClient.Get(ctx, secretKey(), s)).To(Succeed())
					return s
				}

				It("registers the application and writes its credentials and the forge's OIDC endpoints", func() {
					Expect(k8sClient.Create(ctx, &hyperv1.OAuthApp{
						ObjectMeta: metav1.ObjectMeta{Name: appName, Namespace: ns},
						Spec: hyperv1.OAuthAppSpec{
							Instance:     instance(),
							RedirectURIs: []string{"https://argocd.example.com/auth/callback"},
							// Gitea sets it; Forgejo doesn't have it, which
							// mustn't turn into an update on every reconcile.
							SkipSecondaryAuthorization: true,
						},
					})).To(Succeed())
					mustReconcile(ctx, oauth, key(appName))

					app := &hyperv1.OAuthApp{}
					Expect(k8sClient.Get(ctx, key(appName), app)).To(Succeed())
					Expect(app.Status.ApplicationID).NotTo(BeZero())
					forgeApp, _, err := api.GetOauth2(app.Status.ApplicationID)
					Expect(err).NotTo(HaveOccurred())
					Expect(forgeApp.Name).To(Equal(appName))
					Expect(forgeApp.ConfidentialClient).To(BeTrue())
					Expect(forgeApp.RedirectURIs).To(ConsistOf("https://argocd.example.com/auth/callback"))

					s := credentials()
					Expect(string(s.Data["clientID"])).To(Equal(forgeApp.ClientID))
					Expect(s.Data["clientSecret"]).NotTo(BeEmpty())
					issuer := string(s.Data["issuer"])
					Expect(issuer).To(HavePrefix("http"))
					Expect(app.Status.Issuer).To(Equal(issuer))
					Expect(string(s.Data["discoveryURL"])).To(
						Equal(strings.TrimSuffix(issuer, "/") + "/.well-known/openid-configuration"))
					Expect(string(s.Data["authorizationURL"])).To(HaveSuffix("/login/oauth/authorize"))
					Expect(string(s.Data["tokenURL"])).To(HaveSuffix("/login/oauth/access_token"))
					Expect(string(s.Data["userinfoURL"])).To(HaveSuffix("/login/oauth/userinfo"))

					rv := s.ResourceVersion
					mustReconcile(ctx, oauth, key(appName))
					Expect(credentials().ResourceVersion).To(Equal(rv), "a matching application keeps its secret")
				})

				It("regenerates the client secret, keeping the client ID, when the redirect URIs change", func() {
					before := credentials()
					app := &hyperv1.OAuthApp{}
					Expect(k8sClient.Get(ctx, key(appName), app)).To(Succeed())
					app.Spec.RedirectURIs = append(app.Spec.RedirectURIs, "https://argocd.example.com/pkce/verify")
					Expect(k8sClient.Update(ctx, app)).To(Succeed())
					mustReconcile(ctx, oauth, key(appName))

					forgeApp, _, err := api.GetOauth2(app.Status.ApplicationID)
					Expect(err).NotTo(HaveOccurred())
					Expect(forgeApp.RedirectURIs).To(HaveLen(2))
					after := credentials()
					Expect(after.Data["clientID"]).To(Equal(before.Data["clientID"]))
					Expect(after.Data["clientSecret"]).NotTo(Equal(before.Data["clientSecret"]))
				})

				It("deletes the application with the OAuthApp", func() {
					app := &hyperv1.OAuthApp{}
					Expect(k8sClient.Get(ctx, key(appName), app)).To(Succeed())
					id := app.Status.ApplicationID
					mustDelete(ctx, oauth, &hyperv1.OAuthApp{}, key(appName))
					_, resp, err := api.GetOauth2(id)
					Expect(err).To(HaveOccurred())
					Expect(resp.StatusCode).To(Equal(http.StatusNotFound))
					Expect(k8sClient.Delete(ctx, credentials())).To(Succeed())
				})
			})

			Describe("Repo settings", func() {
				const (
					gadgets      = "gadgets"
					relics       = "relics"
					mirrorTarget = "mirror-target"
					renamedOrg   = "acme-renamed"
				)
				mirrorURL := "http://localhost:3000/" + forgeAdmin + "/" + mirrorTarget + ".git"
				pushMirrors := func(owner, repo string) []*g.PushMirrorResponse {
					GinkgoHelper()
					mirrors, _, err := api.ListPushMirrors(owner, repo, g.ListOptions{})
					Expect(err).NotTo(HaveOccurred())
					return mirrors
				}
				mirrorSpec := func() *hyperv1.MirrorSpec {
					return &hyperv1.MirrorSpec{
						Enable: true, RemoteURL: mirrorURL, Interval: "8h0m0s",
						UserName: forgeAdmin, Password: forgeAdminPW,
					}
				}

				BeforeAll(func() {
					_, _, err := api.CreateRepo(g.CreateRepoOption{Name: mirrorTarget})
					Expect(err).NotTo(HaveOccurred())
				})

				It("names the forge repo from spec.name, which can't change", func() {
					Expect(k8sClient.Create(ctx, &hyperv1.Repo{
						ObjectMeta: metav1.ObjectMeta{Name: orgName + "-" + gadgets, Namespace: ns},
						Spec:       hyperv1.RepoSpec{Name: gadgets, AutoInit: true, Org: &hyperv1.OrgRef{Name: orgName}},
					})).To(Succeed())

					mustReconcile(ctx, repos, key(orgName+"-"+gadgets))

					_, _, err := api.GetRepo(orgName, gadgets)
					Expect(err).NotTo(HaveOccurred())

					repo := &hyperv1.Repo{}
					Expect(k8sClient.Get(ctx, key(orgName+"-"+gadgets), repo)).To(Succeed())
					repo.Spec.Name = "gizmos"
					Expect(k8sClient.Update(ctx, repo)).To(MatchError(ContainSubstring("immutable")))
				})

				It("creates a repo archived", func() {
					Expect(k8sClient.Create(ctx, &hyperv1.Repo{
						ObjectMeta: metav1.ObjectMeta{Name: relics, Namespace: ns},
						Spec:       hyperv1.RepoSpec{AutoInit: true, Archived: true, Org: &hyperv1.OrgRef{Name: orgName}},
					})).To(Succeed())

					mustReconcile(ctx, repos, key(relics))

					r, _, err := api.GetRepo(orgName, relics)
					Expect(err).NotTo(HaveOccurred())
					Expect(r.Archived).To(BeTrue())
				})

				It("sets up a push mirror on a new repo", func() {
					Expect(k8sClient.Create(ctx, &hyperv1.Repo{
						ObjectMeta: metav1.ObjectMeta{Name: "mirrored", Namespace: ns},
						Spec: hyperv1.RepoSpec{
							AutoInit: true, Org: &hyperv1.OrgRef{Name: orgName}, Mirror: mirrorSpec(),
						},
					})).To(Succeed())

					mustReconcile(ctx, repos, key("mirrored"))

					Expect(pushMirrors(orgName, "mirrored")).To(ConsistOf(
						HaveField("RemoteAddress", ContainSubstring(mirrorTarget))))
				})

				It("adds a push mirror to an existing repo", func() {
					repo := &hyperv1.Repo{}
					Expect(k8sClient.Get(ctx, key(orgName+"-"+gadgets), repo)).To(Succeed())
					repo.Spec.Mirror = mirrorSpec()
					Expect(k8sClient.Update(ctx, repo)).To(Succeed())

					mustReconcile(ctx, repos, key(orgName+"-"+gadgets))
					mustReconcile(ctx, repos, key(orgName+"-"+gadgets))

					Expect(pushMirrors(orgName, gadgets)).To(ConsistOf(
						HaveField("RemoteAddress", ContainSubstring(mirrorTarget))), "one mirror, not one a reconcile")
				})

				It("creates repos in an org named by its spec.name", func() {
					Expect(k8sClient.Create(ctx, &hyperv1.Org{
						ObjectMeta: metav1.ObjectMeta{Name: "acme-k8s-name", Namespace: ns},
						Spec:       hyperv1.OrgSpec{Name: renamedOrg, Instance: instance()},
					})).To(Succeed())
					mustReconcile(ctx, orgs, key("acme-k8s-name"))
					Expect(k8sClient.Create(ctx, &hyperv1.Repo{
						ObjectMeta: metav1.ObjectMeta{Name: "in-renamed", Namespace: ns},
						Spec:       hyperv1.RepoSpec{Org: &hyperv1.OrgRef{Name: "acme-k8s-name"}},
					})).To(Succeed())

					mustReconcile(ctx, repos, key("in-renamed"))

					_, _, err := api.GetOrg(renamedOrg)
					Expect(err).NotTo(HaveOccurred())
					_, _, err = api.GetRepo(renamedOrg, "in-renamed")
					Expect(err).NotTo(HaveOccurred())
				})

				It("deletes these repos and the renamed org", func() {
					for _, name := range []string{orgName + "-" + gadgets, relics, "mirrored", "in-renamed"} {
						mustDelete(ctx, repos, &hyperv1.Repo{}, key(name))
					}
					mustDelete(ctx, orgs, &hyperv1.Org{}, key("acme-k8s-name"))
					_, resp, err := api.GetOrg(renamedOrg)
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

			// Deleting a User whose account the forge won't delete yet, or
			// has already deleted.
			Describe("User deletion", func() {
				const carol = "carol"
				newCarol := func() {
					GinkgoHelper()
					Expect(k8sClient.Create(ctx, &hyperv1.User{
						ObjectMeta: metav1.ObjectMeta{Name: carol, Namespace: ns},
						Spec: hyperv1.UserSpec{
							Email: carol + "@example.com",
							Password: corev1.SecretKeySelector{
								LocalObjectReference: corev1.LocalObjectReference{Name: carol + "-password"},
								Key:                  "password",
							},
							Instance: instance(),
						},
					})).To(Succeed())
					mustReconcile(ctx, users, key(carol))
				}
				// refusedEvent is the Warning a refused delete records.
				refusedEvent := func(reason string) {
					GinkgoHelper()
					Eventually(userEvents.Events).Should(Receive(And(
						ContainSubstring("Warning DeleteRefused"), ContainSubstring(reason))))
				}
				deleteCR := func() {
					GinkgoHelper()
					user := &hyperv1.User{ObjectMeta: metav1.ObjectMeta{Name: carol, Namespace: ns}}
					Expect(k8sClient.Delete(ctx, user)).To(Succeed())
				}

				It("keeps the finalizer while the user owns a repo, and deletes the user once it doesn't", func() {
					newCarol()
					_, _, err := api.AdminCreateRepo(carol, g.CreateRepoOption{Name: "carols-repo"})
					Expect(err).NotTo(HaveOccurred())
					deleteCR()

					_, err = users.Reconcile(ctx, ctrl.Request{NamespacedName: key(carol)})
					Expect(err).To(MatchError(ContainSubstring("still has ownership of repositories")))
					refusedEvent("still has ownership of repositories")
					user := &hyperv1.User{}
					Expect(k8sClient.Get(ctx, key(carol), user)).To(Succeed(), "the finalizer is kept")
					_, _, err = api.GetUserInfo(carol)
					Expect(err).NotTo(HaveOccurred())

					_, err = api.DeleteRepo(carol, "carols-repo")
					Expect(err).NotTo(HaveOccurred())
					mustReconcile(ctx, users, key(carol))
					Eventually(func() error { return k8sClient.Get(ctx, key(carol), &hyperv1.User{}) }).
						Should(MatchError(ContainSubstring("not found")))
				})

				It("releases the finalizer when the forge has already deleted the user", func() {
					newCarol()
					_, err := api.AdminDeleteUser(carol)
					Expect(err).NotTo(HaveOccurred())
					deleteCR()

					mustReconcile(ctx, users, key(carol))
					Eventually(func() error { return k8sClient.Get(ctx, key(carol), &hyperv1.User{}) }).
						Should(MatchError(ContainSubstring("not found")))
				})

				// The forges refuse to delete any member of an org, so the
				// user leaves its orgs first.
				It("removes the user from its orgs, then deletes it", func() {
					newCarol()
					team := teamID(api, orgName, teamName)
					_, err := api.AddTeamMember(team, carol)
					Expect(err).NotTo(HaveOccurred())
					deleteCR()

					mustReconcile(ctx, users, key(carol))

					Eventually(func() error { return k8sClient.Get(ctx, key(carol), &hyperv1.User{}) }).
						Should(MatchError(ContainSubstring("not found")))
					_, resp, err := api.GetUserInfo(carol)
					Expect(err).To(HaveOccurred())
					Expect(resp.StatusCode).To(Equal(http.StatusNotFound))
				})

				// An org's last owner can't leave it; deleting the org, or
				// adding another owner, is left to a person.
				It("keeps the finalizer, with a warning, while the user is an org's last owner", func() {
					newCarol()
					_, _, err := api.AdminCreateOrg(carol, g.CreateOrgOption{Name: "carols-org"})
					Expect(err).NotTo(HaveOccurred())
					deleteCR()

					_, err = users.Reconcile(ctx, ctrl.Request{NamespacedName: key(carol)})
					Expect(err).To(MatchError(ContainSubstring("carols-org")))
					refusedEvent("carols-org")
					Expect(k8sClient.Get(ctx, key(carol), &hyperv1.User{})).To(Succeed(), "the finalizer is kept")

					_, err = api.DeleteOrg("carols-org")
					Expect(err).NotTo(HaveOccurred())
					mustReconcile(ctx, users, key(carol))
					Eventually(func() error { return k8sClient.Get(ctx, key(carol), &hyperv1.User{}) }).
						Should(MatchError(ContainSubstring("not found")))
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

// teamID returns the ID of org's team called name.
func teamID(api *g.Client, org, name string) int64 {
	GinkgoHelper()
	teams, _, err := api.ListOrgTeams(org, g.ListTeamsOptions{})
	Expect(err).NotTo(HaveOccurred())
	for _, t := range teams {
		if t.Name == name {
			return t.ID
		}
	}
	Fail("no team " + name + " in org " + org)
	return 0
}

// mustReconcile reconciles name until the reconciler stops asking to be
// requeued, failing on any error. Reconcilers that add a finalizer, or wait
// for a dependency, return early on the first pass.
// adminTokenKey is the key of the Secrets holding forge tokens.
const adminTokenKey = "token"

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
