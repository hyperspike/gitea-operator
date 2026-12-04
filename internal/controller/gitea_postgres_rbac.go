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
	"maps"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	hyperv1 "hyperspike.io/forge-operator/api/v1"
)

// postgresPod is the ServiceAccount the Zalando operator runs Postgres pods
// as, and the ClusterRole holding the permissions Patroni needs.
const postgresPod = "postgres-pod"

// postgresPodBinding is the RoleBinding granting the Zalando postgres-pod
// ServiceAccount its ClusterRole in the Gitea's namespace.
func postgresPodBinding(gitea *hyperv1.Forge) *rbacv1.RoleBinding {
	return &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{
			Name:      gitea.Name + "-" + postgresPod,
			Namespace: gitea.Namespace,
			Labels:    labels(gitea.Name),
		},
		Subjects: []rbacv1.Subject{{Kind: rbacv1.ServiceAccountKind, Name: postgresPod, Namespace: gitea.Namespace}},
		RoleRef:  rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: postgresPod},
	}
}

// upsertPostgresPodBinding binds the postgres-pod ServiceAccount in the
// Gitea's namespace, then removes the ClusterRoleBinding earlier versions
// created for the same purpose. That binding was cluster-wide, named only
// after the Gitea, so same-named instances in other namespaces collided on
// it, and it was never cleaned up.
func (r *ForgeReconciler) upsertPostgresPodBinding(ctx context.Context, gitea *hyperv1.Forge) error {
	rb := postgresPodBinding(gitea)
	if err := controllerutil.SetControllerReference(gitea, rb, r.Scheme); err != nil {
		return err
	}
	err := r.Get(ctx, client.ObjectKeyFromObject(rb), &rbacv1.RoleBinding{})
	if apierrors.IsNotFound(err) {
		r.Recorder.Eventf(gitea, nil, corev1.EventTypeNormal, "Creating",
			"RoleBindingCreate", "RoleBinding %s is being created", rb.Name)
		err = r.Create(ctx, rb)
	}
	if err != nil {
		return err
	}
	return r.removeLegacyPostgresPodCRB(ctx, gitea)
}

// removeLegacyPostgresPodCRB deletes the ClusterRoleBinding named after the
// Gitea only if it is the one the operator created for this namespace: the
// operator's labels, the postgres-pod ClusterRole, and only this namespace's
// postgres-pod ServiceAccount as subject.
func (r *ForgeReconciler) removeLegacyPostgresPodCRB(ctx context.Context, gitea *hyperv1.Forge) error {
	crb := &rbacv1.ClusterRoleBinding{}
	if err := r.Get(ctx, types.NamespacedName{Name: gitea.Name}, crb); err != nil {
		return client.IgnoreNotFound(err)
	}
	want := postgresPodBinding(gitea)
	if !maps.Equal(crb.Labels, want.Labels) || crb.RoleRef != want.RoleRef ||
		len(crb.Subjects) != 1 || crb.Subjects[0] != want.Subjects[0] {
		return nil
	}
	if err := r.Delete(ctx, crb); err != nil {
		return client.IgnoreNotFound(err)
	}
	r.Recorder.Eventf(gitea, nil, corev1.EventTypeNormal, "Deleted",
		"ClusterRoleBindingDelete", "replaced ClusterRoleBinding %s with RoleBinding %s", crb.Name, want.Name)
	return nil
}
