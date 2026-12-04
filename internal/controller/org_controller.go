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
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	g "code.gitea.io/sdk/gitea"
	hclient "hyperspike.io/forge-operator/internal/client"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"

	hyperv1 "hyperspike.io/forge-operator/api/v1"
)

// OrgReconciler reconciles a Org object
type OrgReconciler struct {
	client.Client
	Scheme   *runtime.Scheme
	Recorder events.EventRecorder
}

// orgSync is one reconcile of an Org, with the API client for its Gitea
// instance. The client is per request, so it isn't kept on the reconciler.
type orgSync struct {
	*OrgReconciler
	h *hclient.Client
}

const orgFinalizer = "org.hyperspike.io/finalizer"

// giteaOwnersTeam is the team Gitea creates in every org for its owners.
const giteaOwnersTeam = "Owners"

// conditionTeamsSynced is True once every team in spec.teams, and its
// members, has been applied in Gitea.
const conditionTeamsSynced = "TeamsSynced"

// giteaPageSize is the page size used when listing from Gitea. Gitea caps
// responses at 50 items by default.
const giteaPageSize = 50

// +kubebuilder:rbac:groups=hyperspike.io,resources=orgs,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=hyperspike.io,resources=orgs/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=hyperspike.io,resources=orgs/finalizers,verbs=update
// +kubebuilder:rbac:groups=hyperspike.io,resources=forges,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get;list;watch

// Reconcile creates the org in Gitea and keeps it and its teams in line with
// the spec. Progress and problems, such as a team member that doesn't exist,
// are reported as conditions and events. The status is built in memory and
// written once, at the end.
func (r *OrgReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	org := &hyperv1.Org{}
	if err := r.Get(ctx, req.NamespacedName, org); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	before := org.DeepCopy()
	res, err := r.reconcileOrg(ctx, org)
	changed := !equality.Semantic.DeepEqual(before.Status, org.Status)
	return finishStatus(ctx, r.Client, org, before, changed, res, err)
}

//nolint:gocyclo
func (r *OrgReconciler) reconcileOrg(ctx context.Context, org *hyperv1.Org) (ctrl.Result, error) {
	logger := log.FromContext(ctx)
	deleting := org.GetDeletionTimestamp() != nil

	if !deleting && !controllerutil.ContainsFinalizer(org, orgFinalizer) {
		controllerutil.AddFinalizer(org, orgFinalizer)
		if err := r.Update(ctx, org); err != nil {
			return ctrl.Result{}, err
		}
	}

	h, gitea, err := hclient.Build(ctx, r.Client, &org.Spec.Instance, org.Namespace)
	if err != nil {
		if apierrors.IsNotFound(err) && giteaGone(ctx, r.Client, org.Spec.Instance, org.Namespace) {
			if deleting {
				logger.Info("gitea instance no longer exists, releasing finalizer")
				return ctrl.Result{}, r.removeFinalizer(ctx, org)
			}
			// The Gitea is watched; its creation requeues the Org.
			r.setCondition(org, conditionReady, metav1.ConditionFalse, reasonGiteaNotFound, err.Error())
			return ctrl.Result{}, nil
		}
		r.setCondition(org, conditionReady, metav1.ConditionFalse, reasonSyncFailed, err.Error())
		return ctrl.Result{}, err
	}
	if h == nil {
		if deleting && !org.Status.Provisioned {
			// The org was never created, so there's nothing to delete; don't
			// hold the Org for a Gitea that may never be ready.
			return ctrl.Result{}, r.removeFinalizer(ctx, org)
		}
		msg := fmt.Sprintf("waiting for gitea instance %q to be ready", org.Spec.Instance.Name)
		r.setCondition(org, conditionReady, metav1.ConditionFalse, reasonGiteaNotReady, msg)
		return waitForGitea(ctx, r.Client, instanceKey(org.Spec.Instance, org.Namespace)), nil
	}
	s := &orgSync{OrgReconciler: r, h: h}

	if deleting {
		if controllerutil.ContainsFinalizer(org, orgFinalizer) {
			if err := s.deleteOrg(org); err != nil {
				r.warn(org, "DeleteFailed", "Delete", err.Error())
				return ctrl.Result{}, err
			}
			return ctrl.Result{}, r.removeFinalizer(ctx, org)
		}
		return ctrl.Result{}, nil
	}

	created, updated, err := s.upsertOrg(org, gitea)
	if err != nil {
		r.warn(org, "SyncFailed", "Sync", err.Error())
		r.setCondition(org, conditionReady, metav1.ConditionFalse, reasonSyncFailed, err.Error())
		return ctrl.Result{}, err
	}
	if created {
		r.Recorder.Eventf(org, nil, corev1.EventTypeNormal, "Created", "Create", "created org %s in Gitea", org.GiteaName())
	}
	if updated {
		r.Recorder.Eventf(org, nil, corev1.EventTypeNormal, "Updated", "Update", "updated org %s in Gitea", org.GiteaName())
	}
	// The org is ready whatever happens to its teams, so repos owned by it
	// can proceed even if a team is waiting on a missing user.
	org.Status.Provisioned = true
	// A failing webhook or Actions setting marks the org not Ready but
	// doesn't hold back its teams; the error is returned once they're done,
	// so the settings are retried.
	settingsErr := s.syncOrgSettings(ctx, org)
	if settingsErr != nil {
		r.warn(org, "SyncFailed", "Sync", settingsErr.Error())
		r.setCondition(org, conditionReady, metav1.ConditionFalse, reasonSyncFailed, settingsErr.Error())
	} else {
		r.setCondition(org, conditionReady, metav1.ConditionTrue, reasonSynced, "org exists in Gitea and matches the spec")
	}
	res, err := r.syncTeams(ctx, s, org)
	if settingsErr != nil {
		return ctrl.Result{}, errors.Join(err, settingsErr)
	}
	return res, err
}

// syncTeams brings the org's teams in line with the spec, reporting how in
// the TeamsSynced condition.
func (r *OrgReconciler) syncTeams(ctx context.Context, s *orgSync, org *hyperv1.Org) (ctrl.Result, error) {
	mapped, err := r.groupMappedTeams(ctx, org)
	if err != nil {
		return ctrl.Result{}, err
	}
	problems, err := s.reconcileTeams(ctx, org, mapped)
	if err != nil {
		r.warn(org, "TeamSyncFailed", "Sync", err.Error())
		r.setCondition(org, conditionTeamsSynced, metav1.ConditionFalse, reasonSyncFailed, err.Error())
		return ctrl.Result{}, err
	}
	// A unit the forge doesn't know is a spec error, not something to wait
	// for; report it ahead of members that don't exist yet.
	if unknown := unknownUnits(org); len(unknown) > 0 {
		msg := strings.Join(append(unknown, problems...), "; ")
		if !meta.IsStatusConditionPresentAndEqual(org.Status.Conditions, conditionTeamsSynced, metav1.ConditionFalse) {
			r.warn(org, "UnknownUnit", "Sync", msg)
		}
		r.setCondition(org, conditionTeamsSynced, metav1.ConditionFalse, "UnknownUnit", msg)
		return ctrl.Result{}, nil
	}
	if len(problems) > 0 {
		msg := strings.Join(problems, "; ")
		if !meta.IsStatusConditionPresentAndEqual(org.Status.Conditions, conditionTeamsSynced, metav1.ConditionFalse) {
			r.warn(org, "MemberNotFound", "Sync", msg)
		}
		// Users aren't watched, so poll until the missing ones exist.
		r.setCondition(org, conditionTeamsSynced, metav1.ConditionFalse, "MemberNotFound", msg)
		return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
	}
	r.setCondition(org, conditionTeamsSynced, metav1.ConditionTrue, reasonSynced,
		fmt.Sprintf("%d team(s) in sync", len(org.Spec.Teams)))
	return ctrl.Result{}, nil
}

// syncOrgSettings applies the org's webhooks and Actions settings.
func (r *orgSync) syncOrgSettings(ctx context.Context, org *hyperv1.Org) error {
	name := org.GiteaName()
	return errors.Join(
		syncWebhooks(ctx, r.Client, org.Namespace, orgHooks{h: r.h.Client, org: name}, org.Spec.Webhooks, &org.Status.Webhooks),
		syncActions(ctx, r.Client, org.Namespace, orgActions{h: r.h.Client, org: name}, org.Spec.Actions, &org.Status.Actions),
	)
}

// giteaGone reports whether the Gitea instance has been deleted, as opposed
// to some other object hclient.Build needs being missing. A connection
// counts as gone when its token Secret is: deleting a namespace deletes it
// alongside the resources that use it, and those mustn't be held by their
// finalizers for a token that won't come back. The Secret is watched, so
// creating it again picks the resources up.
func giteaGone(ctx context.Context, c client.Client, instance hyperv1.InstanceType, ns string) bool {
	if conn := instance.Connection; conn != nil {
		err := c.Get(ctx, types.NamespacedName{Name: conn.TokenSecretRef.Name, Namespace: refNamespace(instance.Namespace, ns)},
			&corev1.Secret{})
		return apierrors.IsNotFound(err)
	}
	err := c.Get(ctx, instanceKey(instance, ns), &hyperv1.Forge{})
	return apierrors.IsNotFound(err)
}

func (r *OrgReconciler) removeFinalizer(ctx context.Context, org *hyperv1.Org) error {
	if !controllerutil.RemoveFinalizer(org, orgFinalizer) {
		return nil
	}
	return r.Update(ctx, org)
}

func (r *OrgReconciler) warn(org *hyperv1.Org, reason, action, note string) {
	r.Recorder.Eventf(org, nil, corev1.EventTypeWarning, reason, action, "%s", note)
}

// setCondition records a condition on the Org's status in memory.
// Reconcile writes the status once, at the end.
func (r *OrgReconciler) setCondition(org *hyperv1.Org, conditionType string, status metav1.ConditionStatus, reason, message string) {
	markCondition(org, &org.Status.Conditions, conditionType, status, reason, message)
}

func orgVisibility(v string) g.VisibleType {
	switch v {
	case "public":
		return g.VisibleTypePublic
	case "limited":
		return g.VisibleTypeLimited
	default:
		return g.VisibleTypePrivate
	}
}

// upsertOrg creates the org in Gitea or brings its settings in line with the
// spec, reporting which it did.
func (r *orgSync) upsertOrg(org *hyperv1.Org, gitea *hyperv1.Forge) (created, updated bool, err error) {
	vis := orgVisibility(org.Spec.Visibility)
	website := org.Spec.Website
	if website == "" && gitea != nil && gitea.Spec.Ingress.Host != "" {
		website = "https://" + gitea.Spec.Ingress.Host + "/" + org.GiteaName()
	}
	want := &g.Organization{
		Name:        org.GiteaName(),
		FullName:    org.Spec.FullName,
		Description: org.Spec.Description,
		Website:     website,
		Location:    org.Spec.Location,
		Visibility:  string(vis),
	}

	existing, resp, err := r.h.GetOrg(org.GiteaName())
	if err == nil {
		if compare(want, existing) {
			return false, false, nil
		}
		_, err = r.h.EditOrg(org.GiteaName(), g.EditOrgOption{
			FullName:    org.Spec.FullName,
			Description: org.Spec.Description,
			Website:     website,
			Location:    org.Spec.Location,
			Visibility:  vis,
		})
		return false, err == nil, err
	}
	if resp == nil || resp.StatusCode != http.StatusNotFound {
		return false, false, err
	}
	_, _, err = r.h.CreateOrg(g.CreateOrgOption{
		Name:        org.GiteaName(),
		FullName:    org.Spec.FullName,
		Description: org.Spec.Description,
		Website:     website,
		Location:    org.Spec.Location,
		Visibility:  vis,
	})
	return err == nil, false, err
}

// unknownUnits lists the unitsMap entries, across all teams, that aren't a
// repository unit. Teams with one are skipped by reconcileTeams.
func unknownUnits(org *hyperv1.Org) []string {
	var out []string
	for _, t := range org.Spec.Teams {
		for _, k := range slices.Sorted(maps.Keys(t.UnitsMap)) {
			if !slices.Contains(teamUnits, g.RepoUnitType(k)) {
				out = append(out, fmt.Sprintf("team %q: unknown unit %q", t.Name, k))
			}
		}
	}
	return out
}

func hasUnknownUnit(team *hyperv1.Team) bool {
	for k := range team.UnitsMap {
		if !slices.Contains(teamUnits, g.RepoUnitType(k)) {
			return true
		}
	}
	return false
}

// unitsMapOption converts a team's unitsMap to the form the API takes.
func unitsMapOption(team *hyperv1.Team) map[string]string {
	if len(team.UnitsMap) == 0 {
		return nil
	}
	out := make(map[string]string, len(team.UnitsMap))
	for k, v := range team.UnitsMap {
		out[k] = string(v)
	}
	return out
}

// teamMatches reports whether a Gitea team already has the settings the spec
// asks for.
func teamMatches(existing *g.Team, team *hyperv1.Team, perm g.AccessMode) bool {
	return existing.Description == team.Description &&
		existing.CanCreateOrgRepo == team.CreateOrgRepo &&
		existing.IncludesAllRepositories == team.IncludeAllRepos &&
		permissionMatches(existing, perm) &&
		unitsMatch(existing, team, perm)
}

// permissionMatches reports whether the team's permission is perm. Gitea
// reports "none" as the permission of a team whose access is set per unit,
// which is every non-admin team created through the API; its units, which
// unitsMatch compares, then say what access it has. Forgejo reports the
// permission. Comparing Gitea's "none" with the spec's permission would edit
// the team on every reconcile.
func permissionMatches(existing *g.Team, perm g.AccessMode) bool {
	if existing.Permission == perm {
		return true
	}
	return existing.Permission == g.AccessModeNone && len(existing.UnitsMap) > 0 &&
		perm != g.AccessModeAdmin && perm != g.AccessModeOwner
}

// unitsMatch reports whether the team's per-unit access matches the spec.
// Admin and owner teams get every unit, so there is nothing to compare. With
// a unitsMap the team has exactly the units it lists, at the access it gives.
// Without one, every unit the team has is at its permission; which units
// those are isn't compared, since Gitea leaves out units that are disabled
// on the instance.
func unitsMatch(existing *g.Team, team *hyperv1.Team, perm g.AccessMode) bool {
	if perm == g.AccessModeAdmin || perm == g.AccessModeOwner {
		return true
	}
	if len(team.UnitsMap) > 0 {
		return maps.Equal(existing.UnitsMap, unitsMapOption(team))
	}
	for _, access := range existing.UnitsMap {
		if access != string(perm) {
			return false
		}
	}
	return true
}

// listTeams returns every team in the org, following pagination.
func (r *orgSync) listTeams(orgName string) ([]*g.Team, error) {
	var all []*g.Team
	for page := 1; ; page++ {
		teams, _, err := r.h.SearchOrgTeams(orgName, &g.SearchTeamsOptions{
			ListOptions: g.ListOptions{Page: page, PageSize: giteaPageSize},
		})
		if err != nil {
			return nil, err
		}
		all = append(all, teams...)
		if len(teams) < giteaPageSize {
			return all, nil
		}
	}
}

// reconcileTeams applies spec.teams, and deletes the teams the operator
// managed that the spec no longer declares. Teams created in the forge,
// which were never in the spec, are left alone. status.teams records the
// declared teams, so a team that already existed when the spec declared it
// is managed from then on.
// It returns a description of each problem that needs a change outside the
// org to resolve (such as a member that doesn't exist yet); err is reserved
// for failures worth retrying.
func (r *orgSync) reconcileTeams(ctx context.Context, org *hyperv1.Org, mapped groupMappedTeams) ([]string, error) {
	teams, err := r.listTeams(org.GiteaName())
	if err != nil {
		return nil, err
	}
	existing := make(map[string]*g.Team, len(teams))
	for _, t := range teams {
		existing[t.Name] = t
	}

	var problems []string
	for i := range org.Spec.Teams {
		team := &org.Spec.Teams[i]
		if hasUnknownUnit(team) {
			// Reported by unknownUnits; leave the team as it is.
			continue
		}
		p, err := r.upsertTeam(ctx, org, team, existing[team.Name], effectiveMemberPolicy(team, mapped))
		if err != nil {
			return problems, fmt.Errorf("team %q: %w", team.Name, err)
		}
		problems = append(problems, p...)
	}

	declared := make(map[string]bool, len(org.Spec.Teams))
	for _, t := range org.Spec.Teams {
		declared[t.Name] = true
	}
	managed := make([]string, 0, len(declared))
	for name := range declared {
		if name != giteaOwnersTeam {
			managed = append(managed, name)
		}
	}
	var deleteErr error
	for _, name := range org.Status.Teams {
		t := existing[name]
		// Gitea creates and depends on the Owners team (e.g. repo migrations
		// fail without it), and it can't be recreated through the API.
		if declared[name] || name == giteaOwnersTeam {
			continue
		}
		if t == nil {
			continue
		}
		if _, err := r.h.DeleteTeam(t.ID); err != nil {
			// Still managed: the next reconcile retries.
			managed = append(managed, name)
			deleteErr = errors.Join(deleteErr, fmt.Errorf("deleting team %q: %w", name, err))
			continue
		}
		r.Recorder.Eventf(org, nil, corev1.EventTypeNormal, "TeamDeleted", "Delete", "deleted team %s, which spec.teams no longer declares", name)
	}
	slices.Sort(managed)
	org.Status.Teams = managed
	if deleteErr != nil {
		return problems, deleteErr
	}
	return problems, nil
}

func teamPermission(p string) g.AccessMode {
	switch p {
	case "owner":
		return g.AccessModeOwner
	case "admin":
		return g.AccessModeAdmin
	case "write":
		return g.AccessModeWrite
	case "read":
		return g.AccessModeRead
	default:
		return g.AccessModeNone
	}
}

var teamUnits = []g.RepoUnitType{
	g.RepoUnitCode,
	g.RepoUnitIssues,
	g.RepoUnitPulls,
	g.RepoUnitExtIssues,
	g.RepoUnitWiki,
	g.RepoUnitExtWiki,
	g.RepoUnitReleases,
	g.RepoUnitProjects,
	g.RepoUnitPackages,
	g.RepoUnitActions,
}

// upsertTeam creates or updates one team (existing is nil when it doesn't
// exist yet) and reconciles its members.
func (r *orgSync) upsertTeam(ctx context.Context, org *hyperv1.Org, team *hyperv1.Team, existing *g.Team,
	policy hyperv1.TeamMemberPolicy) ([]string, error) {
	perm := teamPermission(team.Permission)
	var id int64
	switch {
	case existing == nil:
		t, _, err := r.h.CreateTeam(org.GiteaName(), g.CreateTeamOption{
			Name:                    team.Name,
			Description:             team.Description,
			CanCreateOrgRepo:        team.CreateOrgRepo,
			IncludesAllRepositories: team.IncludeAllRepos,
			Permission:              perm,
			Units:                   teamUnits,
			UnitsMap:                unitsMapOption(team),
		})
		if err != nil {
			return nil, err
		}
		id = t.ID
		r.Recorder.Eventf(org, nil, corev1.EventTypeNormal, "TeamCreated", "Create", "created team %s", team.Name)
	case !teamMatches(existing, team, perm):
		id = existing.ID
		if _, err := r.h.EditTeam(id, g.EditTeamOption{
			Name:                    team.Name,
			Description:             &team.Description,
			CanCreateOrgRepo:        &team.CreateOrgRepo,
			IncludesAllRepositories: &team.IncludeAllRepos,
			Permission:              perm,
			Units:                   teamUnits,
			UnitsMap:                unitsMapOption(team),
		}); err != nil {
			return nil, err
		}
		r.Recorder.Eventf(org, nil, corev1.EventTypeNormal, "TeamUpdated", "Update", "updated team %s", team.Name)
	default:
		id = existing.ID
	}
	return r.reconcileMembers(ctx, org, team, id, policy)
}

// listMembers returns every member of a team, following pagination.
func (r *orgSync) listMembers(id int64) ([]*g.User, error) {
	var all []*g.User
	for page := 1; ; page++ {
		users, _, err := r.h.ListTeamMembers(id, g.ListTeamMembersOptions{
			ListOptions: g.ListOptions{Page: page, PageSize: giteaPageSize},
		})
		if err != nil {
			return nil, err
		}
		all = append(all, users...)
		if len(users) < giteaPageSize {
			return all, nil
		}
	}
}

// reconcileMembers applies the team's effective member policy: Exact makes
// the members match the spec, Additive only adds, and Ignore leaves them
// alone. Members
// that don't exist in Gitea are returned as problems rather than errors.
func (r *orgSync) reconcileMembers(ctx context.Context, org *hyperv1.Org, team *hyperv1.Team, id int64,
	policy hyperv1.TeamMemberPolicy) ([]string, error) {
	logger := log.FromContext(ctx)
	if policy == hyperv1.TeamMembersIgnore {
		return nil, nil
	}
	users, err := r.listMembers(id)
	if err != nil {
		return nil, err
	}
	current := make(map[string]bool, len(users))
	for _, u := range users {
		current[u.UserName] = true
	}
	want := make(map[string]bool, len(team.Members))
	for _, u := range team.Members {
		want[u] = true
	}

	var problems, added, removed []string
	for _, u := range team.Members {
		if current[u] {
			continue
		}
		resp, err := r.h.AddTeamMember(id, u)
		if err != nil {
			if resp != nil && resp.StatusCode == http.StatusNotFound {
				problems = append(problems, fmt.Sprintf("team %q: user %q does not exist in Gitea", team.Name, u))
				continue
			}
			return problems, fmt.Errorf("adding %q: %w", u, err)
		}
		added = append(added, u)
	}
	for _, u := range users {
		if want[u.UserName] || policy == hyperv1.TeamMembersAdditive {
			continue
		}
		if _, err := r.h.RemoveTeamMember(id, u.UserName); err != nil {
			return problems, fmt.Errorf("removing %q: %w", u.UserName, err)
		}
		removed = append(removed, u.UserName)
	}
	if len(added) > 0 || len(removed) > 0 {
		logger.Info("updated team members", "team", team.Name, "added", added, "removed", removed)
		r.Recorder.Eventf(org, nil, corev1.EventTypeNormal, "MembersUpdated", "Update",
			"team %s: added [%s], removed [%s]", team.Name, strings.Join(added, ", "), strings.Join(removed, ", "))
	}
	return problems, nil
}

// deleteOrg deletes the org from Gitea, treating an already-missing org as
// success.
func (r *orgSync) deleteOrg(org *hyperv1.Org) error {
	resp, err := r.h.DeleteOrg(org.GiteaName())
	if err != nil && resp != nil && resp.StatusCode == http.StatusNotFound {
		return nil
	}
	return err
}

func compare(fetch, req *g.Organization) bool {
	return fetch.FullName == req.FullName &&
		fetch.Description == req.Description &&
		fetch.Website == req.Website &&
		fetch.Location == req.Location &&
		fetch.Visibility == req.Visibility
}

// SetupWithManager sets up the controller with the Manager.
func (r *OrgReconciler) SetupWithManager(mgr ctrl.Manager) error {
	b, err := watchSecretRefs(mgr, ctrl.NewControllerManagedBy(mgr), &hyperv1.Org{}, &hyperv1.OrgList{}, orgSecretRefs)
	if err != nil {
		return err
	}
	return b.
		For(&hyperv1.Org{}).
		// An Auth's groupTeamMap decides which teams' members are left to
		// group sync.
		Watches(&hyperv1.Auth{}, handler.EnqueueRequestsFromMapFunc(r.orgsForAuth)).
		Watches(&hyperv1.Forge{}, orgsOnGitea(mgr.GetClient()), readinessChanged).
		Complete(r)
}
