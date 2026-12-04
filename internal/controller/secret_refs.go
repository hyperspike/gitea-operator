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
	"slices"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime"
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

// secretRefsField indexes resources by the names of the user-owned Secrets
// their spec references. References are namespace-local, so a lookup pairs it
// with the Secret's namespace.
const secretRefsField = ".spec.secretRefs" // #nosec G101 -- an index name, not a credential

// secretNames returns the distinct Secret names refs point at.
func secretNames(refs ...*corev1.SecretKeySelector) []string {
	var names []string
	for _, ref := range refs {
		if ref != nil && ref.Name != "" && !slices.Contains(names, ref.Name) {
			names = append(names, ref.Name)
		}
	}
	return names
}

// giteaSecretRefs lists the Secrets spec.smtp reads credentials from, those
// spec.configFrom and spec.indexer.url read values from, and with
// spec.gateway and spec.tls the in-cluster certificate's Secret, whose CA is
// copied for the BackendTLSPolicy (cert-manager writes it, so it isn't owned
// by the Gitea).
func giteaSecretRefs(obj client.Object) []string {
	gitea, ok := obj.(*hyperv1.Forge)
	if !ok {
		return nil
	}
	var refs []*corev1.SecretKeySelector
	if gitea.Spec.SMTP != nil {
		refs = append(refs, gitea.Spec.SMTP.User, gitea.Spec.SMTP.Password)
	}
	for i := range gitea.Spec.ConfigFrom {
		refs = append(refs, &gitea.Spec.ConfigFrom[i].SecretKeyRef)
	}
	if gitea.Spec.Indexer != nil {
		refs = append(refs, gitea.Spec.Indexer.URL)
	}
	names := secretNames(refs...)
	if gitea.Spec.Gateway != nil && gitea.Spec.TLS {
		names = append(names, gitea.Name+"-tls")
	}
	return names
}

// migrateRepoSecretRefs lists the Secret spec.authToken reads from.
func migrateRepoSecretRefs(obj client.Object) []string {
	repo, ok := obj.(*hyperv1.MigrateRepo)
	if !ok {
		return nil
	}
	return secretNames(repo.Spec.AuthToken)
}

// watchSecretRefs indexes obj's type with refs and returns a watch on Secrets
// that enqueues every resource of that type referencing the changed Secret,
// so credential changes apply without waiting for an unrelated reconcile.
// Only Secrets something references cause a reconcile, and updates only when
// their data changed.
func watchSecretRefs(mgr ctrl.Manager, b *builder.Builder, obj client.Object, list client.ObjectList,
	refs func(client.Object) []string) (*builder.Builder, error) {
	if err := mgr.GetFieldIndexer().IndexField(context.Background(), obj, secretRefsField, refs); err != nil {
		return nil, err
	}
	return b.Watches(&corev1.Secret{},
		handler.EnqueueRequestsFromMapFunc(secretReferrers(mgr.GetClient(), list)),
		builder.WithPredicates(secretDataChanged)), nil
}

// secretReferrers maps a Secret to reconcile requests for the resources of
// list's type, in the same namespace, whose secretRefsField index holds its
// name.
func secretReferrers(c client.Reader, list client.ObjectList) handler.MapFunc {
	return func(ctx context.Context, secret client.Object) []reconcile.Request {
		items, ok := list.DeepCopyObject().(client.ObjectList)
		if !ok {
			return nil
		}
		if err := c.List(ctx, items, client.InNamespace(secret.GetNamespace()),
			client.MatchingFields{secretRefsField: secret.GetName()}); err != nil {
			log.FromContext(ctx).Error(err, "listing resources that reference a secret",
				"secret", client.ObjectKeyFromObject(secret))
			return nil
		}
		var reqs []reconcile.Request
		_ = meta.EachListItem(items, func(o runtime.Object) error {
			if obj, ok := o.(client.Object); ok {
				reqs = append(reqs, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(obj)})
			}
			return nil
		})
		return reqs
	}
}

// secretDataChanged passes Secret creates and deletes, which make referenced
// credentials appear or disappear, and updates only when the data changed,
// ignoring metadata-only writes such as label or annotation edits. The cache
// keeps a hash of each Secret's data in place of the data (see CacheOptions).
var secretDataChanged = predicate.Funcs{
	UpdateFunc: func(e event.UpdateEvent) bool {
		oldSecret, okOld := e.ObjectOld.(*corev1.Secret)
		newSecret, okNew := e.ObjectNew.(*corev1.Secret)
		if !okOld || !okNew {
			return true
		}
		return secretDataHash(oldSecret) != secretDataHash(newSecret)
	},
}
