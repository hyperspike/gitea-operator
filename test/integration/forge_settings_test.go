//go:build integration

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

package integration

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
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

	hyperv1 "hyperspike.io/forge-operator/api/v1"
	"hyperspike.io/forge-operator/internal/controller"
)

// newDeployKey returns a fresh ed25519 public key in authorized_keys
// format. The forge refuses a key already in use as another account's key.
func newDeployKey() string {
	GinkgoHelper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	Expect(err).NotTo(HaveOccurred())
	var blob []byte
	for _, part := range [][]byte{[]byte("ssh-ed25519"), pub} {
		blob = binary.BigEndian.AppendUint32(blob, uint32(len(part)))
		blob = append(blob, part...)
	}
	return "ssh-ed25519 " + base64.StdEncoding.EncodeToString(blob) + " deploy@example.com"
}

// Repo, Org and User settings beyond the resources themselves: webhooks,
// branch protection, collaborators, deploy keys, topics, labels, Actions
// secrets and variables, and access tokens.
var _ = Describe("Forge settings", func() {
	for _, kind := range forgeKinds {
		Context(kind.name, Ordered, func() {
			const (
				owner    = "settings-co"
				repoName = "service"
				bob      = "bob"
				carol    = "carol"
				bobPW    = "bob-Passw0rd!x"
				hookURL  = "https://ci.example.com/hook"
				otherURL = "https://other.example.com/hook"
				pwKey    = "password"
				readPerm = "read"
			)
			var (
				ctx   context.Context
				f     *forge
				ns    string
				api   *g.Client
				users *controller.UserReconciler
				orgs  *controller.OrgReconciler
				repos *controller.RepoReconciler
			)
			key := func(name string) types.NamespacedName { return types.NamespacedName{Name: name, Namespace: ns} }
			instance := hyperv1.InstanceType{Name: instanceName}
			secretRef := func(name, k string) corev1.SecretKeySelector {
				return corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: name}, Key: k}
			}
			putSecret := func(name string, data map[string]string) {
				GinkgoHelper()
				s := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns}}
				err := k8sClient.Get(ctx, key(name), s)
				s.StringData = data
				if err != nil {
					Expect(k8sClient.Create(ctx, s)).To(Succeed())
				} else {
					Expect(k8sClient.Update(ctx, s)).To(Succeed())
				}
			}
			getRepo := func() *hyperv1.Repo {
				GinkgoHelper()
				r := &hyperv1.Repo{}
				Expect(k8sClient.Get(ctx, key(repoName), r)).To(Succeed())
				return r
			}
			updateRepo := func(edit func(*hyperv1.Repo)) {
				GinkgoHelper()
				r := getRepo()
				edit(r)
				Expect(k8sClient.Update(ctx, r)).To(Succeed())
				mustReconcile(ctx, repos, key(repoName))
			}
			hooks := func() []*g.Hook {
				GinkgoHelper()
				h, _, err := api.ListRepoHooks(owner, repoName, g.ListHooksOptions{})
				Expect(err).NotTo(HaveOccurred())
				return h
			}

			BeforeAll(func() {
				ctx = context.Background()
				var err error
				f, err = startForge(ctx, kind)
				DeferCleanup(f.terminate, context.Background())
				Expect(err).NotTo(HaveOccurred())
				api = f.api()

				ns = "its-" + kind.name
				Expect(k8sClient.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}})).To(Succeed())
				git := &hyperv1.Forge{
					ObjectMeta: metav1.ObjectMeta{Name: instanceName, Namespace: ns},
					Spec:       hyperv1.ForgeSpec{Image: envOr(kind.imageEnv, kind.image)},
				}
				Expect(k8sClient.Create(ctx, git)).To(Succeed())
				git.Status.Ready = true
				Expect(k8sClient.Status().Update(ctx, git)).To(Succeed())
				registerForgeURL(git, f.URL)
				putSecret(instanceName+"-admin", map[string]string{"token": f.Token})

				scheme := k8sClient.Scheme()
				users = &controller.UserReconciler{Client: k8sClient, Scheme: scheme, Recorder: events.NewFakeRecorder(1000)}
				orgs = &controller.OrgReconciler{Client: k8sClient, Scheme: scheme, Recorder: events.NewFakeRecorder(1000)}
				repos = &controller.RepoReconciler{Client: k8sClient, Scheme: scheme}

				putSecret(bob+"-password", map[string]string{pwKey: bobPW})
				Expect(k8sClient.Create(ctx, &hyperv1.User{
					ObjectMeta: metav1.ObjectMeta{Name: bob, Namespace: ns},
					Spec:       hyperv1.UserSpec{Email: bob + "@example.com", Instance: instance},
				})).To(Succeed())
				mustReconcile(ctx, users, key(bob))
				_, _, err = api.AdminCreateUser(g.CreateUserOption{
					Username: carol, Email: carol + "@example.com", Password: "carol-Passw0rd!x",
					MustChangePassword: new(false),
				})
				Expect(err).NotTo(HaveOccurred())

				Expect(k8sClient.Create(ctx, &hyperv1.Org{
					ObjectMeta: metav1.ObjectMeta{Name: owner, Namespace: ns},
					Spec:       hyperv1.OrgSpec{Instance: instance},
				})).To(Succeed())
				mustReconcile(ctx, orgs, key(owner))
			})

			Describe("Repo", func() {
				deployKey := ""

				It("applies topics, collaborators, branch protection, deploy keys, webhooks, labels and Actions settings", func() {
					deployKey = newDeployKey()
					putSecret("hook", map[string]string{"secret": "s3cret"})
					putSecret("registry", map[string]string{"token": "registry-token"})
					hookSecret := secretRef("hook", "secret")
					Expect(k8sClient.Create(ctx, &hyperv1.Repo{
						ObjectMeta: metav1.ObjectMeta{Name: repoName, Namespace: ns},
						Spec: hyperv1.RepoSpec{
							AutoInit:      true,
							Org:           &hyperv1.OrgRef{Name: owner},
							Topics:        []string{"infra", "terraform"},
							Collaborators: []hyperv1.RepoCollaborator{{User: bob, Permission: readPerm}},
							BranchProtections: []hyperv1.BranchProtection{{
								Rule: "main", RequiredApprovals: 1, EnableStatusCheck: true,
								StatusCheckContexts: []string{"ci/build"}, DismissStaleApprovals: true,
								BlockOnRejectedReviews: true,
							}},
							DeployKeys: []hyperv1.DeployKey{{Title: "argocd", PublicKey: deployKey}},
							Webhooks: []hyperv1.Webhook{{
								URL: hookURL, Events: []string{"push", "pull_request"}, SecretRef: &hookSecret,
							}},
							Labels: []hyperv1.Label{{Name: "bug", Color: "#ee0701", Description: "broken"}},
							Actions: &hyperv1.ActionsSpec{
								Secrets:   []hyperv1.ActionsSecret{{Name: "REGISTRY_TOKEN", SecretKeyRef: secretRef("registry", "token")}},
								Variables: []hyperv1.ActionsVariable{{Name: "REGISTRY", Value: "ghcr.io/hyperspike"}},
							},
						},
					})).To(Succeed())

					mustReconcile(ctx, repos, key(repoName))
					// A second pass changes nothing, and duplicates nothing.
					mustReconcile(ctx, repos, key(repoName))

					topics, _, err := api.ListRepoTopics(owner, repoName, g.ListRepoTopicsOptions{})
					Expect(err).NotTo(HaveOccurred())
					Expect(topics).To(ConsistOf("infra", "terraform"))

					perm, _, err := api.CollaboratorPermission(owner, repoName, bob)
					Expect(err).NotTo(HaveOccurred())
					Expect(perm.Permission).To(Equal(g.AccessModeRead))

					bp, _, err := api.GetBranchProtection(owner, repoName, "main")
					Expect(err).NotTo(HaveOccurred())
					Expect(bp.RequiredApprovals).To(BeEquivalentTo(1))
					Expect(bp.StatusCheckContexts).To(ConsistOf("ci/build"))
					Expect(bp.EnablePush).To(BeFalse())

					keys, _, err := api.ListDeployKeys(owner, repoName, g.ListDeployKeysOptions{})
					Expect(err).NotTo(HaveOccurred())
					Expect(keys).To(ConsistOf(SatisfyAll(HaveField("Title", "argocd"), HaveField("ReadOnly", true))))

					Expect(hooks()).To(ConsistOf(SatisfyAll(
						HaveField("Config", HaveKeyWithValue("url", hookURL)),
						HaveField("Active", true),
					)))

					labels, _, err := api.ListRepoLabels(owner, repoName, g.ListLabelsOptions{})
					Expect(err).NotTo(HaveOccurred())
					Expect(labels).To(ConsistOf(SatisfyAll(HaveField("Name", "bug"), HaveField("Color", "ee0701"))))

					secrets, _, err := api.ListRepoActionSecret(owner, repoName, g.ListRepoActionSecretOption{})
					Expect(err).NotTo(HaveOccurred())
					Expect(secrets).To(ConsistOf(HaveField("Name", "REGISTRY_TOKEN")))
					v, _, err := api.GetRepoActionVariable(owner, repoName, "REGISTRY")
					Expect(err).NotTo(HaveOccurred())
					Expect(v.Value).To(Equal("ghcr.io/hyperspike"))

					r := getRepo()
					Expect(meta.IsStatusConditionTrue(r.Status.Conditions, "Ready")).To(BeTrue())
					Expect(r.Status.Managed.Webhooks).To(HaveLen(1))
					Expect(r.Status.Actions.Secrets).To(ConsistOf(HaveField("Source", Not(ContainSubstring("registry-token")))))
				})

				It("makes collaborators authoritative while the list is set", func() {
					_, err := api.AddCollaborator(owner, repoName, carol, g.AddCollaboratorOption{})
					Expect(err).NotTo(HaveOccurred())
					updateRepo(func(r *hyperv1.Repo) { r.Spec.Collaborators[0].Permission = permWrite })

					collabs, _, err := api.ListCollaborators(owner, repoName, g.ListCollaboratorsOptions{})
					Expect(err).NotTo(HaveOccurred())
					Expect(collabs).To(ConsistOf(HaveField("UserName", bob)))
					perm, _, err := api.CollaboratorPermission(owner, repoName, bob)
					Expect(err).NotTo(HaveOccurred())
					Expect(perm.Permission).To(Equal(g.AccessModeWrite))
				})

				It("replaces a webhook when its secret changes, and leaves hooks it didn't create alone", func() {
					_, _, err := api.CreateRepoHook(owner, repoName, g.CreateHookOption{
						Type: g.HookTypeGitea, Active: true, Events: []string{"push"},
						Config: map[string]string{"url": otherURL, "content_type": "json"},
					})
					Expect(err).NotTo(HaveOccurred())
					before := getRepo().Status.Managed.Webhooks[0].ID

					putSecret("hook", map[string]string{"secret": "rotated"})
					mustReconcile(ctx, repos, key(repoName))

					after := getRepo().Status.Managed.Webhooks[0].ID
					Expect(after).NotTo(Equal(before))
					Expect(hooks()).To(ConsistOf(
						SatisfyAll(HaveField("ID", after), HaveField("Config", HaveKeyWithValue("url", hookURL))),
						HaveField("Config", HaveKeyWithValue("url", otherURL)),
					))
				})

				It("edits a webhook, a label, a protection rule and a variable in place", func() {
					id := getRepo().Status.Managed.Webhooks[0].ID
					updateRepo(func(r *hyperv1.Repo) {
						r.Spec.Webhooks[0].Active = new(false)
						r.Spec.Labels[0].Color = "00aabb"
						r.Spec.BranchProtections[0].RequiredApprovals = 2
						r.Spec.Actions.Variables[0].Value = "quay.io/hyperspike"
					})

					h, _, err := api.GetRepoHook(owner, repoName, id)
					Expect(err).NotTo(HaveOccurred())
					Expect(h.Active).To(BeFalse())
					labels, _, err := api.ListRepoLabels(owner, repoName, g.ListLabelsOptions{})
					Expect(err).NotTo(HaveOccurred())
					Expect(labels).To(ConsistOf(HaveField("Color", "00aabb")))
					bp, _, err := api.GetBranchProtection(owner, repoName, "main")
					Expect(err).NotTo(HaveOccurred())
					Expect(bp.RequiredApprovals).To(BeEquivalentTo(2))
					v, _, err := api.GetRepoActionVariable(owner, repoName, "REGISTRY")
					Expect(err).NotTo(HaveOccurred())
					Expect(v.Value).To(Equal("quay.io/hyperspike"))
				})

				It("replaces a deploy key whose access changes", func() {
					updateRepo(func(r *hyperv1.Repo) { r.Spec.DeployKeys[0].ReadOnly = new(false) })
					keys, _, err := api.ListDeployKeys(owner, repoName, g.ListDeployKeysOptions{})
					Expect(err).NotTo(HaveOccurred())
					Expect(keys).To(ConsistOf(SatisfyAll(HaveField("Title", "argocd"), HaveField("ReadOnly", false))))
				})

				It("removes what it created once the spec drops it", func() {
					updateRepo(func(r *hyperv1.Repo) {
						r.Spec.Topics = nil
						r.Spec.Collaborators = nil
						r.Spec.BranchProtections = nil
						r.Spec.DeployKeys = nil
						r.Spec.Webhooks = nil
						r.Spec.Labels = nil
						r.Spec.Actions = nil
					})

					topics, _, err := api.ListRepoTopics(owner, repoName, g.ListRepoTopicsOptions{})
					Expect(err).NotTo(HaveOccurred())
					Expect(topics).To(BeEmpty())
					collabs, _, err := api.ListCollaborators(owner, repoName, g.ListCollaboratorsOptions{})
					Expect(err).NotTo(HaveOccurred())
					Expect(collabs).To(BeEmpty())
					_, resp, _ := api.GetBranchProtection(owner, repoName, "main")
					Expect(resp.StatusCode).To(Equal(http.StatusNotFound))
					keys, _, err := api.ListDeployKeys(owner, repoName, g.ListDeployKeysOptions{})
					Expect(err).NotTo(HaveOccurred())
					Expect(keys).To(BeEmpty())
					Expect(hooks()).To(ConsistOf(HaveField("Config", HaveKeyWithValue("url", otherURL))),
						"the hook the operator didn't create stays")
					labels, _, err := api.ListRepoLabels(owner, repoName, g.ListLabelsOptions{})
					Expect(err).NotTo(HaveOccurred())
					Expect(labels).To(BeEmpty())
					secrets, _, err := api.ListRepoActionSecret(owner, repoName, g.ListRepoActionSecretOption{})
					Expect(err).NotTo(HaveOccurred())
					Expect(secrets).To(BeEmpty())
					_, resp, _ = api.GetRepoActionVariable(owner, repoName, "REGISTRY")
					Expect(resp.StatusCode).To(Equal(http.StatusNotFound))

					r := getRepo()
					Expect(r.Status.Managed).To(BeNil())
					Expect(r.Status.Actions).To(BeNil())
				})
			})

			Describe("Repo settings, teams and branch protection", func() {
				const (
					platform  = "platform"
					deployers = "deployers"
				)
				isGitea := kind.name == "gitea"
				pKey := func() types.NamespacedName { return key(platform) }
				getPlatform := func() *hyperv1.Repo {
					GinkgoHelper()
					r := &hyperv1.Repo{}
					Expect(k8sClient.Get(ctx, pKey(), r)).To(Succeed())
					return r
				}
				updatePlatform := func(edit func(*hyperv1.Repo)) {
					GinkgoHelper()
					r := getPlatform()
					edit(r)
					Expect(k8sClient.Update(ctx, r)).To(Succeed())
				}
				// reconcilePlatform reconciles a Repo expected to fail, past
				// the passes that only add its finalizer.
				reconcilePlatform := func() error {
					var err error
					for range 3 {
						_, err = repos.Reconcile(ctx, ctrl.Request{NamespacedName: pKey()})
					}
					return err
				}
				// raw reads a forge API path as the admin, for settings the
				// SDK doesn't decode.
				raw := func(path string) map[string]any {
					GinkgoHelper()
					req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.URL+"/api/v1"+path, nil)
					Expect(err).NotTo(HaveOccurred())
					req.Header.Set("Authorization", "token "+f.Token)
					resp, err := http.DefaultClient.Do(req)
					Expect(err).NotTo(HaveOccurred())
					defer func() { _ = resp.Body.Close() }()
					Expect(resp.StatusCode).To(Equal(http.StatusOK))
					out := map[string]any{}
					Expect(json.NewDecoder(resp.Body).Decode(&out)).To(Succeed())
					return out
				}
				ready := func() *metav1.Condition {
					GinkgoHelper()
					c := meta.FindStatusCondition(getPlatform().Status.Conditions, "Ready")
					Expect(c).NotTo(BeNil())
					return c
				}
				repoTeams := func() []string {
					GinkgoHelper()
					teams, _, err := api.GetRepoTeams(owner, platform)
					Expect(err).NotTo(HaveOccurred())
					names := make([]string, 0, len(teams))
					for _, t := range teams {
						names = append(names, t.Name)
					}
					return names
				}

				It("applies units and merge settings, and leaves them be once they match", func() {
					Expect(k8sClient.Create(ctx, &hyperv1.Repo{
						ObjectMeta: metav1.ObjectMeta{Name: platform, Namespace: ns},
						Spec: hyperv1.RepoSpec{
							AutoInit: true,
							Org:      &hyperv1.OrgRef{Name: owner},
							Settings: &hyperv1.RepoSettings{
								HasWiki: new(false), HasProjects: new(false), HasPullRequests: new(true),
								AllowMergeCommits: new(false), AllowSquashMerge: new(true), AllowRebaseUpdate: new(true),
								DefaultMergeStyle: "squash", DefaultUpdateStyle: "rebase",
								DefaultDeleteBranchAfterMerge: new(true), DefaultAllowMaintainerEdit: new(true),
								AllowManualMerge: new(true),
							},
						},
					})).To(Succeed())
					mustReconcile(ctx, repos, pKey())

					got := raw("/repos/" + owner + "/" + platform)
					Expect(got).To(HaveKeyWithValue("has_wiki", false))
					Expect(got).To(HaveKeyWithValue("has_projects", false))
					Expect(got).To(HaveKeyWithValue("allow_merge_commits", false))
					Expect(got).To(HaveKeyWithValue("allow_squash_merge", true))
					Expect(got).To(HaveKeyWithValue("default_merge_style", "squash"))
					Expect(got).To(HaveKeyWithValue("default_update_style", "rebase"))
					Expect(got).To(HaveKeyWithValue("default_delete_branch_after_merge", true))
					Expect(got).To(HaveKeyWithValue("default_allow_maintainer_edit", true))
					if isGitea {
						Expect(got).To(HaveKeyWithValue("allow_manual_merge", true))
						Expect(getPlatform().Status.Managed).To(BeNil(), "Gitea reports every setting")
					} else {
						Expect(getPlatform().Status.Managed.UnreportedSettings).NotTo(BeEmpty())
					}
					Expect(ready().Status).To(Equal(metav1.ConditionTrue))

					// The forge reports what was sent, so another pass edits
					// nothing.
					before := got["updated_at"]
					mustReconcile(ctx, repos, pKey())
					Expect(raw("/repos/" + owner + "/" + platform)["updated_at"]).To(Equal(before))
				})

				It("sets the projects mode on Gitea, and reports it on Forgejo", func() {
					updatePlatform(func(r *hyperv1.Repo) {
						r.Spec.Settings.HasProjects = new(true)
						r.Spec.Settings.ProjectsMode = "repo"
					})
					if isGitea {
						mustReconcile(ctx, repos, pKey())
						Expect(raw("/repos/" + owner + "/" + platform)).To(HaveKeyWithValue("projects_mode", "repo"))
					} else {
						Expect(reconcilePlatform()).To(MatchError(ContainSubstring("projectsMode")))
						Expect(ready().Status).To(Equal(metav1.ConditionFalse))
						Expect(raw("/repos/" + owner + "/" + platform)).To(HaveKeyWithValue("has_projects", true))
					}
					updatePlatform(func(r *hyperv1.Repo) { r.Spec.Settings.ProjectsMode = "" })
					mustReconcile(ctx, repos, pKey())
				})

				It("waits for a team that doesn't exist, then gives it access", func() {
					updatePlatform(func(r *hyperv1.Repo) { r.Spec.Teams = []string{deployers} })
					// A team created in the web UI has no watch, so the Repo
					// retries.
					res, err := repos.Reconcile(ctx, ctrl.Request{NamespacedName: pKey()})
					Expect(err).NotTo(HaveOccurred())
					Expect(res.RequeueAfter).To(BeNumerically(">", 0))
					c := ready()
					Expect(c.Status).To(Equal(metav1.ConditionFalse))
					Expect(c.Reason).To(Equal("TeamNotFound"))
					Expect(c.Message).To(ContainSubstring(deployers))

					_, _, err = api.CreateTeam(owner, g.CreateTeamOption{Name: deployers, Permission: g.AccessModeWrite,
						Units: []g.RepoUnitType{g.RepoUnitCode}})
					Expect(err).NotTo(HaveOccurred())
					mustReconcile(ctx, repos, pKey())
					Expect(ready().Status).To(Equal(metav1.ConditionTrue))
					Expect(repoTeams()).To(ContainElement(deployers))
					Expect(getPlatform().Status.Managed.Teams).To(ConsistOf(deployers))
				})

				It("reports allowlisted users the forge drops for lack of access", func() {
					updatePlatform(func(r *hyperv1.Repo) {
						r.Spec.BranchProtections = []hyperv1.BranchProtection{{
							Rule: "main", MergeAllowlistUsers: []string{carol},
						}}
					})
					Expect(reconcilePlatform()).To(MatchError(ContainSubstring("didn't keep every setting")))
					Expect(ready().Status).To(Equal(metav1.ConditionFalse))
				})

				It("applies the merge, approvals and deploy-key allowlists", func() {
					updatePlatform(func(r *hyperv1.Repo) {
						// Merging needs write access.
						r.Spec.Collaborators = []hyperv1.RepoCollaborator{{User: bob, Permission: permWrite}}
						r.Spec.BranchProtections = []hyperv1.BranchProtection{{
							Rule: "main", EnablePush: true, PushAllowlistDeployKeys: true,
							MergeAllowlistUsers: []string{bob}, MergeAllowlistTeams: []string{deployers},
							RequiredApprovals: 1, ApprovalsAllowlistUsers: []string{bob},
							BlockOnOfficialReviewRequests: true, UnprotectedFilePatterns: "docs/**",
						}}
					})
					mustReconcile(ctx, repos, pKey())

					bp, _, err := api.GetBranchProtection(owner, platform, "main")
					Expect(err).NotTo(HaveOccurred())
					Expect(bp.EnablePushWhitelist).To(BeTrue())
					Expect(bp.PushWhitelistDeployKeys).To(BeTrue())
					Expect(bp.EnableMergeWhitelist).To(BeTrue())
					Expect(bp.MergeWhitelistUsernames).To(ConsistOf(bob))
					Expect(bp.MergeWhitelistTeams).To(ConsistOf(deployers))
					Expect(bp.EnableApprovalsWhitelist).To(BeTrue())
					Expect(bp.ApprovalsWhitelistUsernames).To(ConsistOf(bob))
					Expect(bp.BlockOnOfficialReviewRequests).To(BeTrue())
					Expect(bp.UnprotectedFilePatterns).To(Equal("docs/**"))

					before := bp.Updated
					mustReconcile(ctx, repos, pKey())
					bp, _, err = api.GetBranchProtection(owner, platform, "main")
					Expect(err).NotTo(HaveOccurred())
					Expect(bp.Updated).To(Equal(before), "a rule that matches isn't edited")
				})

				It("applies Gitea's force-push and bypass allowlists and priority, and reports them on Forgejo", func() {
					updatePlatform(func(r *hyperv1.Repo) {
						b := &r.Spec.BranchProtections[0]
						b.EnableForcePush = true
						b.ForcePushAllowlistUsers = []string{bob}
						b.BypassAllowlistTeams = []string{deployers}
						b.Priority = new(int64(3))
					})
					if !isGitea {
						Expect(reconcilePlatform()).To(MatchError(ContainSubstring("the forge has no force push")))
						Expect(ready().Status).To(Equal(metav1.ConditionFalse))
						updatePlatform(func(r *hyperv1.Repo) {
							b := &r.Spec.BranchProtections[0]
							b.EnableForcePush, b.ForcePushAllowlistUsers, b.BypassAllowlistTeams, b.Priority = false, nil, nil, nil
						})
						mustReconcile(ctx, repos, pKey())
						Expect(ready().Status).To(Equal(metav1.ConditionTrue))
						return
					}
					mustReconcile(ctx, repos, pKey())
					bp := raw("/repos/" + owner + "/" + platform + "/branch_protections/main")
					Expect(bp).To(HaveKeyWithValue("enable_force_push", true))
					Expect(bp).To(HaveKeyWithValue("enable_force_push_allowlist", true))
					Expect(bp).To(HaveKeyWithValue("force_push_allowlist_usernames", ConsistOf(bob)))
					Expect(bp).To(HaveKeyWithValue("enable_bypass_allowlist", true))
					Expect(bp).To(HaveKeyWithValue("bypass_allowlist_teams", ConsistOf(deployers)))
					Expect(bp).To(HaveKeyWithValue("priority", BeEquivalentTo(3)))

					before := bp["updated_at"]
					mustReconcile(ctx, repos, pKey())
					Expect(raw("/repos/" + owner + "/" + platform + "/branch_protections/main")["updated_at"]).To(Equal(before))

					// Dropping them turns them off.
					updatePlatform(func(r *hyperv1.Repo) {
						b := &r.Spec.BranchProtections[0]
						b.EnableForcePush, b.ForcePushAllowlistUsers, b.BypassAllowlistTeams = false, nil, nil
					})
					mustReconcile(ctx, repos, pKey())
					bp = raw("/repos/" + owner + "/" + platform + "/branch_protections/main")
					Expect(bp).To(HaveKeyWithValue("enable_force_push", false))
					Expect(bp).To(HaveKeyWithValue("enable_bypass_allowlist", false))
				})

				It("takes access only from the teams it gave it", func() {
					const readers = "readers"
					_, _, err := api.CreateTeam(owner, g.CreateTeamOption{Name: readers, Permission: g.AccessModeRead,
						Units: []g.RepoUnitType{g.RepoUnitCode}})
					Expect(err).NotTo(HaveOccurred())
					_, err = api.AddRepoTeam(owner, platform, readers)
					Expect(err).NotTo(HaveOccurred())

					updatePlatform(func(r *hyperv1.Repo) { r.Spec.Teams = []string{deployers, readers} })
					mustReconcile(ctx, repos, pKey())
					Expect(getPlatform().Status.Managed.Teams).To(ConsistOf(deployers), "readers already had access")

					updatePlatform(func(r *hyperv1.Repo) {
						r.Spec.Teams = nil
						r.Spec.BranchProtections = nil
						r.Spec.Collaborators = nil
					})
					mustReconcile(ctx, repos, pKey())
					Expect(repoTeams()).To(ContainElement(readers))
					Expect(repoTeams()).NotTo(ContainElement(deployers))
					if m := getPlatform().Status.Managed; m != nil {
						Expect(m.Teams).To(BeEmpty())
					}
				})
			})

			Describe("Org", func() {
				It("applies webhooks and Actions settings, and removes them once dropped", func() {
					putSecret("org-ci", map[string]string{"token": "org-token"})
					o := &hyperv1.Org{}
					Expect(k8sClient.Get(ctx, key(owner), o)).To(Succeed())
					o.Spec.Webhooks = []hyperv1.Webhook{{URL: hookURL, Events: []string{"repository"}}}
					o.Spec.Actions = &hyperv1.ActionsSpec{
						Secrets:   []hyperv1.ActionsSecret{{Name: "CI_TOKEN", SecretKeyRef: secretRef("org-ci", "token")}},
						Variables: []hyperv1.ActionsVariable{{Name: "ENV", Value: "prod"}},
					}
					Expect(k8sClient.Update(ctx, o)).To(Succeed())
					mustReconcile(ctx, orgs, key(owner))
					mustReconcile(ctx, orgs, key(owner))

					h, _, err := api.ListOrgHooks(owner, g.ListHooksOptions{})
					Expect(err).NotTo(HaveOccurred())
					Expect(h).To(ConsistOf(HaveField("Config", HaveKeyWithValue("url", hookURL))))
					secrets, _, err := api.ListOrgActionSecret(owner, g.ListOrgActionSecretOption{})
					Expect(err).NotTo(HaveOccurred())
					Expect(secrets).To(ConsistOf(HaveField("Name", "CI_TOKEN")))
					v, _, err := api.GetOrgActionVariable(owner, "ENV")
					Expect(err).NotTo(HaveOccurred())
					Expect(v.Data).To(Equal("prod"))

					Expect(k8sClient.Get(ctx, key(owner), o)).To(Succeed())
					o.Spec.Webhooks, o.Spec.Actions = nil, nil
					Expect(k8sClient.Update(ctx, o)).To(Succeed())
					mustReconcile(ctx, orgs, key(owner))

					h, _, err = api.ListOrgHooks(owner, g.ListHooksOptions{})
					Expect(err).NotTo(HaveOccurred())
					Expect(h).To(BeEmpty())
					secrets, _, err = api.ListOrgActionSecret(owner, g.ListOrgActionSecretOption{})
					Expect(err).NotTo(HaveOccurred())
					Expect(secrets).To(BeEmpty())
				})
			})

			Describe("User", func() {
				getUser := func() *hyperv1.User {
					GinkgoHelper()
					u := &hyperv1.User{}
					Expect(k8sClient.Get(ctx, key(bob), u)).To(Succeed())
					return u
				}
				updateUser := func(edit func(*hyperv1.User)) {
					GinkgoHelper()
					u := getUser()
					edit(u)
					Expect(k8sClient.Update(ctx, u)).To(Succeed())
					mustReconcile(ctx, users, key(bob))
				}
				tokenSecret := func(name string) *corev1.Secret {
					GinkgoHelper()
					s := &corev1.Secret{}
					Expect(k8sClient.Get(ctx, key(name), s)).To(Succeed())
					return s
				}
				signsIn := func(token string) bool {
					c, err := g.NewClient(f.URL, g.SetToken(token), g.SetGiteaVersion(""))
					Expect(err).NotTo(HaveOccurred())
					me, _, err := c.GetMyUserInfo()
					return err == nil && me.UserName == bob
				}
				const secretName = bob + "-ci-token"

				It("sets the user's Actions variables through sudo", func() {
					updateUser(func(u *hyperv1.User) {
						u.Spec.Actions = &hyperv1.ActionsSpec{Variables: []hyperv1.ActionsVariable{{Name: "HOME_REGION", Value: "eu"}}}
					})
					sudo, err := g.NewClient(f.URL, g.SetToken(f.Token), g.SetSudo(bob))
					Expect(err).NotTo(HaveOccurred())
					v, _, err := sudo.GetUserActionVariable("HOME_REGION")
					Expect(err).NotTo(HaveOccurred())
					Expect(v.Data).To(Equal("eu"))
				})

				It("writes an access token to a Secret", func() {
					updateUser(func(u *hyperv1.User) {
						u.Spec.Tokens = []hyperv1.AccessToken{{Name: "ci", Scopes: []string{"read:user"}}}
					})
					mustReconcile(ctx, users, key(bob))

					s := tokenSecret(secretName)
					Expect(s.Data).To(HaveKeyWithValue("username", []byte(bob)))
					Expect(signsIn(string(s.Data["token"]))).To(BeTrue())
					Expect(getUser().Status.Tokens).To(ConsistOf(HaveField("SecretName", secretName)))
				})

				It("replaces the token when its Secret is deleted, revoking the old one", func() {
					old := string(tokenSecret(secretName).Data["token"])
					Expect(k8sClient.Delete(ctx, tokenSecret(secretName))).To(Succeed())
					mustReconcile(ctx, users, key(bob))

					fresh := string(tokenSecret(secretName).Data["token"])
					Expect(fresh).NotTo(Equal(old))
					Expect(signsIn(fresh)).To(BeTrue())
					Expect(signsIn(old)).To(BeFalse())
				})

				It("replaces the token when its scopes change", func() {
					old := string(tokenSecret(secretName).Data["token"])
					updateUser(func(u *hyperv1.User) { u.Spec.Tokens[0].Scopes = []string{"read:user", "read:repository"} })
					fresh := string(tokenSecret(secretName).Data["token"])
					Expect(fresh).NotTo(Equal(old))
					Expect(signsIn(old)).To(BeFalse())
				})

				It("revokes a dropped token and deletes its Secret", func() {
					old := string(tokenSecret(secretName).Data["token"])
					updateUser(func(u *hyperv1.User) { u.Spec.Tokens = nil; u.Spec.Actions = nil })
					Expect(signsIn(old)).To(BeFalse())
					Expect(k8sClient.Get(ctx, key(secretName), &corev1.Secret{})).To(MatchError(ContainSubstring("not found")))
					Expect(getUser().Status.Tokens).To(BeEmpty())
				})

				It("refuses tokens for a user that signs in through a login source", func() {
					err := k8sClient.Create(ctx, &hyperv1.User{
						ObjectMeta: metav1.ObjectMeta{Name: "oidc-user", Namespace: ns},
						Spec: hyperv1.UserSpec{
							Email: "oidc@example.com", SourceId: 1, Instance: instance,
							Tokens: []hyperv1.AccessToken{{Name: "ci", Scopes: []string{"all"}}},
						},
					})
					Expect(err).To(MatchError(ContainSubstring("tokens need the forge's own password")))
				})
			})
		})
	}
})
