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
	"fmt"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	hyperv1 "hyperspike.io/forge-operator/api/v1"
)

// The User, Org, Repo and Runner controllers wait for the objects they
// depend on (their Gitea instance, and a Repo's or Runner's owner) to be
// ready. They watch those objects instead of polling: a dependency that is
// created, deleted, changes its spec or becomes ready or unready requeues
// the objects that refer to it.

// giteaPollInterval is how often a dependent looks again at a Gitea that is
// ready but whose client isn't, see waitForGitea.
const giteaPollInterval = 10 * time.Second

// waitForGitea is the result for a dependent whose Gitea client came back
// nil. A Gitea that isn't ready is watched, so its becoming ready requeues
// the dependent. A ready one with no client is a TLS Gitea whose
// certificate isn't ready, which isn't watched, so look again shortly.
func waitForGitea(ctx context.Context, c client.Client, key types.NamespacedName) ctrl.Result {
	g := &hyperv1.Forge{}
	if err := c.Get(ctx, key, g); err == nil && g.Status.Ready {
		return ctrl.Result{RequeueAfter: giteaPollInterval}
	}
	return ctrl.Result{}
}

// readinessChanged passes creates, deletes, spec changes and changes to an
// object's readiness, and drops other status updates, which the dependents
// don't act on.
var readinessChanged = builder.WithPredicates(readinessPredicate)

var readinessPredicate = predicate.Funcs{
	UpdateFunc: func(e event.UpdateEvent) bool {
		return e.ObjectOld.GetGeneration() != e.ObjectNew.GetGeneration() ||
			readiness(e.ObjectOld) != readiness(e.ObjectNew)
	},
}

// readiness summarises what a dependent waits for on obj.
func readiness(obj client.Object) string {
	switch o := obj.(type) {
	case *hyperv1.Forge:
		return fmt.Sprint(o.Status.Ready)
	case *hyperv1.User:
		return fmt.Sprint(o.Status.Provisioned, readyStatus(o.Status.Conditions))
	case *hyperv1.Org:
		// Repos also wait on the org's teams.
		return fmt.Sprint(o.Status.Provisioned, readyStatus(o.Status.Conditions), o.Status.Teams)
	case *hyperv1.Woodpecker:
		// Agents read the server's address and agent secret from status.
		return fmt.Sprint(o.Status.GRPCAddress, o.Status.AgentSecretName, readyStatus(o.Status.Conditions))
	}
	return ""
}

func readyStatus(conditions []metav1.Condition) string {
	if c := meta.FindStatusCondition(conditions, conditionReady); c != nil {
		return string(c.Status)
	}
	return ""
}

// requestsFor lists objects with list and requests a reconcile of each one
// match accepts.
func requestsFor[T any, PT interface {
	*T
	client.Object
}](ctx context.Context, c client.Client, list client.ObjectList, items func() []T, match func(PT) bool) []reconcile.Request {
	if err := c.List(ctx, list); err != nil {
		log.FromContext(ctx).Error(err, "listing dependents to requeue")
		return nil
	}
	var requests []reconcile.Request
	all := items()
	for i := range all {
		obj := PT(&all[i])
		if match(obj) {
			requests = append(requests, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(obj)})
		}
	}
	return requests
}

// usersOnGitea requeues the Users in a Gitea instance.
func usersOnGitea(c client.Client) handler.EventHandler {
	return handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, obj client.Object) []reconcile.Request {
		key := client.ObjectKeyFromObject(obj)
		users := &hyperv1.UserList{}
		return requestsFor(ctx, c, users, func() []hyperv1.User { return users.Items }, func(u *hyperv1.User) bool {
			return instanceKey(u.Spec.Instance, u.Namespace) == key
		})
	})
}

// orgsOnGitea requeues the Orgs in a Gitea instance.
func orgsOnGitea(c client.Client) handler.EventHandler {
	return handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, obj client.Object) []reconcile.Request {
		key := client.ObjectKeyFromObject(obj)
		orgs := &hyperv1.OrgList{}
		return requestsFor(ctx, c, orgs, func() []hyperv1.Org { return orgs.Items }, func(o *hyperv1.Org) bool {
			return instanceKey(o.Spec.Instance, o.Namespace) == key
		})
	})
}

// keysOnGitea returns the keys of the Users and Orgs in the Gitea instance
// key.
func keysOnGitea(ctx context.Context, c client.Client, key types.NamespacedName) (users, orgs map[types.NamespacedName]bool, err error) {
	ul := &hyperv1.UserList{}
	if err := c.List(ctx, ul); err != nil {
		return nil, nil, err
	}
	ol := &hyperv1.OrgList{}
	if err := c.List(ctx, ol); err != nil {
		return nil, nil, err
	}
	users, orgs = map[types.NamespacedName]bool{}, map[types.NamespacedName]bool{}
	for i := range ul.Items {
		if instanceKey(ul.Items[i].Spec.Instance, ul.Items[i].Namespace) == key {
			users[client.ObjectKeyFromObject(&ul.Items[i])] = true
		}
	}
	for i := range ol.Items {
		if instanceKey(ol.Items[i].Spec.Instance, ol.Items[i].Namespace) == key {
			orgs[client.ObjectKeyFromObject(&ol.Items[i])] = true
		}
	}
	return users, orgs, nil
}

// ownedRepo is a Repo or MigrateRepo, by key, with the keys of the User or
// Org it belongs to; the other is empty.
type ownedRepo struct {
	key, user, org types.NamespacedName
}

// repoLister lists Repos or MigrateRepos with their owners.
type repoLister func(context.Context, client.Client) ([]ownedRepo, error)

func repoOwnerKeys(user *hyperv1.UserRef, org *hyperv1.OrgRef, ns string) (u, o types.NamespacedName) {
	if user != nil {
		u = types.NamespacedName{Name: user.Name, Namespace: refNamespace(user.Namespace, ns)}
	}
	if org != nil {
		o = types.NamespacedName{Name: org.Name, Namespace: refNamespace(org.Namespace, ns)}
	}
	return u, o
}

func listRepos(ctx context.Context, c client.Client) ([]ownedRepo, error) {
	list := &hyperv1.RepoList{}
	if err := c.List(ctx, list); err != nil {
		return nil, err
	}
	out := make([]ownedRepo, 0, len(list.Items))
	for i := range list.Items {
		r := &list.Items[i]
		u, o := repoOwnerKeys(r.Spec.User, r.Spec.Org, r.Namespace)
		out = append(out, ownedRepo{key: client.ObjectKeyFromObject(r), user: u, org: o})
	}
	return out, nil
}

func listMigrateRepos(ctx context.Context, c client.Client) ([]ownedRepo, error) {
	list := &hyperv1.MigrateRepoList{}
	if err := c.List(ctx, list); err != nil {
		return nil, err
	}
	out := make([]ownedRepo, 0, len(list.Items))
	for i := range list.Items {
		r := &list.Items[i]
		u, o := repoOwnerKeys(r.Spec.User, r.Spec.Org, r.Namespace)
		out = append(out, ownedRepo{key: client.ObjectKeyFromObject(r), user: u, org: o})
	}
	return out, nil
}

// requestsForRepos lists repos and requests a reconcile of each one match
// accepts.
func requestsForRepos(ctx context.Context, c client.Client, list repoLister, match func(ownedRepo) bool) []reconcile.Request {
	repos, err := list(ctx, c)
	if err != nil {
		log.FromContext(ctx).Error(err, "listing repos to requeue")
		return nil
	}
	var requests []reconcile.Request
	for _, r := range repos {
		if match(r) {
			requests = append(requests, reconcile.Request{NamespacedName: r.key})
		}
	}
	return requests
}

// runnerOrgKey returns the key of the Org a Runner registers with.
func runnerOrgKey(runner *hyperv1.Runner) types.NamespacedName {
	if runner.Spec.Org == nil {
		return types.NamespacedName{}
	}
	return types.NamespacedName{Name: runner.Spec.Org.Name, Namespace: refNamespace(runner.Spec.Org.Namespace, runner.Namespace)}
}

// reposForOwner requeues the repos that belong to a User or an Org.
func reposForOwner(c client.Client, list repoLister) handler.EventHandler {
	return handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, obj client.Object) []reconcile.Request {
		key := client.ObjectKeyFromObject(obj)
		_, isUser := obj.(*hyperv1.User)
		return requestsForRepos(ctx, c, list, func(r ownedRepo) bool {
			if isUser {
				return r.user == key
			}
			return r.org == key
		})
	})
}

// reposOnGitea requeues the repos whose owner is in a Gitea instance.
func reposOnGitea(c client.Client, list repoLister) handler.EventHandler {
	return handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, obj client.Object) []reconcile.Request {
		users, orgs, err := keysOnGitea(ctx, c, client.ObjectKeyFromObject(obj))
		if err != nil {
			log.FromContext(ctx).Error(err, "listing repo owners to requeue")
			return nil
		}
		return requestsForRepos(ctx, c, list, func(r ownedRepo) bool {
			return users[r.user] || orgs[r.org]
		})
	})
}

// runnersForOrg requeues the Runners that register with an Org.
func runnersForOrg(c client.Client) handler.EventHandler {
	return handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, obj client.Object) []reconcile.Request {
		key := client.ObjectKeyFromObject(obj)
		runners := &hyperv1.RunnerList{}
		return requestsFor(ctx, c, runners, func() []hyperv1.Runner { return runners.Items }, func(r *hyperv1.Runner) bool {
			return runnerOrgKey(r) == key
		})
	})
}

// runnersOnGitea requeues the Runners registered instance-wide on a Gitea,
// or whose Org is in it.
func runnersOnGitea(c client.Client) handler.EventHandler {
	return handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, obj client.Object) []reconcile.Request {
		_, orgs, err := keysOnGitea(ctx, c, client.ObjectKeyFromObject(obj))
		if err != nil {
			log.FromContext(ctx).Error(err, "listing runner orgs to requeue")
			return nil
		}
		key := client.ObjectKeyFromObject(obj)
		runners := &hyperv1.RunnerList{}
		return requestsFor(ctx, c, runners, func() []hyperv1.Runner { return runners.Items }, func(r *hyperv1.Runner) bool {
			if i := runnerInstance(r); i != nil {
				return instanceKey(*i, r.Namespace) == key
			}
			return orgs[runnerOrgKey(r)]
		})
	})
}

// oauthAppsOnGitea requeues the OAuthApps in a Gitea instance.
func oauthAppsOnGitea(c client.Client) handler.EventHandler {
	return handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, obj client.Object) []reconcile.Request {
		key := client.ObjectKeyFromObject(obj)
		apps := &hyperv1.OAuthAppList{}
		return requestsFor(ctx, c, apps, func() []hyperv1.OAuthApp { return apps.Items }, func(a *hyperv1.OAuthApp) bool {
			return instanceKey(a.Spec.Instance, a.Namespace) == key
		})
	})
}
