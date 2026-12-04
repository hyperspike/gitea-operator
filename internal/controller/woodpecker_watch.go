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
	"strings"

	g "code.gitea.io/sdk/gitea"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	hyperv1 "hyperspike.io/forge-operator/api/v1"
)

func createOAuth2Option(name, redirect string) g.CreateOauth2Option {
	return g.CreateOauth2Option{Name: name, ConfidentialClient: true, RedirectURIs: []string{redirect}}
}

func listOAuth2Option(page int) g.ListOauth2Option {
	return g.ListOauth2Option{ListOptions: g.ListOptions{Page: page, PageSize: giteaPageSize}}
}

// woodpeckerOrgKey returns the key of the Org a Woodpecker is limited to.
func woodpeckerOrgKey(wp *hyperv1.Woodpecker) types.NamespacedName {
	if wp.Spec.Org == nil {
		return types.NamespacedName{}
	}
	return types.NamespacedName{Name: wp.Spec.Org.Name, Namespace: refNamespace(wp.Spec.Org.Namespace, wp.Namespace)}
}

// woodpeckersOnGitea requeues the Woodpeckers on a Gitea, directly or
// through their Org.
func woodpeckersOnGitea(c client.Client) handler.EventHandler {
	return handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, obj client.Object) []reconcile.Request {
		key := client.ObjectKeyFromObject(obj)
		_, orgs, err := keysOnGitea(ctx, c, key)
		if err != nil {
			log.FromContext(ctx).Error(err, "listing woodpecker orgs to requeue")
			return nil
		}
		list := &hyperv1.WoodpeckerList{}
		return requestsFor(ctx, c, list, func() []hyperv1.Woodpecker { return list.Items }, func(wp *hyperv1.Woodpecker) bool {
			if wp.Spec.Instance != nil {
				return instanceKey(*wp.Spec.Instance, wp.Namespace) == key
			}
			return orgs[woodpeckerOrgKey(wp)]
		})
	})
}

// woodpeckersForOrg requeues the Woodpeckers limited to an Org.
func woodpeckersForOrg(c client.Client) handler.EventHandler {
	return handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, obj client.Object) []reconcile.Request {
		key := client.ObjectKeyFromObject(obj)
		list := &hyperv1.WoodpeckerList{}
		return requestsFor(ctx, c, list, func() []hyperv1.Woodpecker { return list.Items }, func(wp *hyperv1.Woodpecker) bool {
			return woodpeckerOrgKey(wp) == key
		})
	})
}

// woodpeckerForDatabaseObject requeues the Woodpecker a CloudNativePG
// Database or DatabaseRole was made for, from its ref annotation: they live
// in the Gitea's namespace, so they can't have the Woodpecker as owner.
func woodpeckerForDatabaseObject() handler.EventHandler {
	return handler.EnqueueRequestsFromMapFunc(func(_ context.Context, obj client.Object) []reconcile.Request {
		ns, name, ok := strings.Cut(obj.GetAnnotations()[woodpeckerRefAnnotation], "/")
		if !ok {
			return nil
		}
		return []reconcile.Request{{NamespacedName: types.NamespacedName{Namespace: ns, Name: name}}}
	})
}

// agentsForWoodpecker requeues the WoodpeckerAgents registered with a
// Woodpecker.
func agentsForWoodpecker(c client.Client) handler.EventHandler {
	return handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, obj client.Object) []reconcile.Request {
		key := client.ObjectKeyFromObject(obj)
		list := &hyperv1.WoodpeckerAgentList{}
		return requestsFor(ctx, c, list, func() []hyperv1.WoodpeckerAgent { return list.Items }, func(a *hyperv1.WoodpeckerAgent) bool {
			return a.Spec.Woodpecker != nil &&
				types.NamespacedName{Name: a.Spec.Woodpecker.Name, Namespace: refNamespace(a.Spec.Woodpecker.Namespace, a.Namespace)} == key
		})
	})
}
