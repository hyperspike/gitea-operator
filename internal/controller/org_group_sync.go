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
	"fmt"
	"strings"

	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	hyperv1 "hyperspike.io/gitea-operator/api/v1"
)

// groupMappedTeams is the set of team names (lowercased) in one org that an
// Auth's groupTeamMap fills at sign-in. Gitea matches org and team names
// case-insensitively.
type groupMappedTeams map[string]bool

// instanceKey resolves an instance reference, which defaults to the
// referencing object's namespace.
func instanceKey(instance hyperv1.InstanceType, defaultNamespace string) types.NamespacedName {
	ns := instance.Namespace
	if ns == "" {
		ns = defaultNamespace
	}
	return types.NamespacedName{Namespace: ns, Name: instance.Name}
}

// teamsMappedFromAuths returns the teams of org that any Auth for the same
// Gitea instance, other than one being deleted, maps a group to.
func teamsMappedFromAuths(org *hyperv1.Org, auths []hyperv1.Auth) groupMappedTeams {
	mapped := groupMappedTeams{}
	orgInstance := instanceKey(org.Spec.Instance, org.Namespace)
	for i := range auths {
		auth := &auths[i]
		if auth.DeletionTimestamp != nil || instanceKey(auth.Spec.Instance, auth.Namespace) != orgInstance {
			continue
		}
		for _, orgTeams := range auth.Spec.GroupTeamMap {
			for orgName, teams := range orgTeams {
				if !strings.EqualFold(orgName, org.GiteaName()) {
					continue
				}
				for _, team := range teams {
					mapped[strings.ToLower(team)] = true
				}
			}
		}
	}
	return mapped
}

// effectiveMemberPolicy applies the default for an unset memberPolicy: group
// sync owns the members of a group-mapped team.
func effectiveMemberPolicy(team *hyperv1.Team, mapped groupMappedTeams) hyperv1.TeamMemberPolicy {
	if team.MemberPolicy != "" {
		return team.MemberPolicy
	}
	if mapped[strings.ToLower(team.Name)] {
		return hyperv1.TeamMembersIgnore
	}
	return hyperv1.TeamMembersExact
}

func (r *OrgReconciler) groupMappedTeams(ctx context.Context, org *hyperv1.Org) (groupMappedTeams, error) {
	auths := &hyperv1.AuthList{}
	if err := r.List(ctx, auths); err != nil {
		return nil, fmt.Errorf("listing auths: %w", err)
	}
	return teamsMappedFromAuths(org, auths.Items), nil
}

// orgsForAuth requeues every Org on the Auth's Gitea instance, so a change to
// its groupTeamMap updates which teams' members the operator leaves alone.
func (r *OrgReconciler) orgsForAuth(ctx context.Context, obj client.Object) []reconcile.Request {
	auth, ok := obj.(*hyperv1.Auth)
	if !ok {
		return nil
	}
	orgs := &hyperv1.OrgList{}
	if err := r.List(ctx, orgs); err != nil {
		log.FromContext(ctx).Error(err, "listing orgs for auth", "auth", client.ObjectKeyFromObject(auth))
		return nil
	}
	authInstance := instanceKey(auth.Spec.Instance, auth.Namespace)
	var requests []reconcile.Request
	for i := range orgs.Items {
		org := &orgs.Items[i]
		if instanceKey(org.Spec.Instance, org.Namespace) == authInstance {
			requests = append(requests, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(org)})
		}
	}
	return requests
}
