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
	"encoding/json"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	valkeyv1 "hyperspike.io/valkey-operator/api/v1"

	hyperv1 "hyperspike.io/forge-operator/api/v1"
)

// Gitea is the deprecated name of Forge. GiteaReconciler moves each Gitea
// onto a Forge of the same name, then keeps the two in step until the Forge
// is managed directly:
//
//  1. It creates the Forge from the Gitea's spec. Labels and annotations
//     aren't copied: GitOps tools track resources by them, and would prune a
//     Forge carrying the Gitea's as extraneous.
//  2. It moves the controller reference of every object the Gitea owns to
//     the Forge, so nothing is recreated and the pod doesn't roll.
//  3. It records the Gitea's UID and object name prefix on the Forge, which
//     name its cloud resources, and moves the object storage finalizer to it.
//     The Forge reconciler waits for this (migratingFromGitea).
//
// After that the Gitea's spec is copied to the Forge and the Forge's status
// back, until something other than the operator writes the Forge's spec.

const (
	// giteaUIDAnnotation, on a Forge, is the UID of the Gitea it was made
	// from. The backup bucket is named after it, and its presence says the
	// Gitea's objects have moved to the Forge.
	giteaUIDAnnotation = "hyperspike.io/gitea-uid"
	// giteaFinalizer, on a Gitea, deletes its Forge with it, unless the
	// Forge is managed directly.
	giteaFinalizer = "gitea.hyperspike.io/forge"
	// giteaFieldOwner is the field manager of the spec copied from a Gitea.
	// A spec field any other manager owns means the Forge is managed
	// directly.
	giteaFieldOwner = "forge-operator-gitea"

	// conditionMigrated reports a Gitea's move to its Forge.
	conditionMigrated = "Migrated"
	// reasonMigrating is a Forge's Ready reason, and a Gitea's Migrated
	// reason, while the Gitea's objects move to the Forge.
	reasonMigrating = "Migrating"
	// reasonMirrored: the Gitea's spec is copied to the Forge.
	reasonMirrored = "Mirrored"
	// reasonManagedDirectly: the Forge is managed directly, and the Gitea
	// is no longer read.
	reasonManagedDirectly = "ForgeManagedDirectly"
)

// instanceUID is the UID a Forge's cloud resources are named after: the
// Gitea's it was made from, or its own.
func instanceUID(forge *hyperv1.Forge) types.UID {
	if uid := forge.Annotations[giteaUIDAnnotation]; uid != "" {
		return types.UID(uid)
	}
	return forge.UID
}

// migratingFromGitea reports whether forge waits for a Gitea of the same name
// to move its objects to it.
func (r *ForgeReconciler) migratingFromGitea(ctx context.Context, forge *hyperv1.Forge) (bool, error) {
	if forge.Annotations[giteaUIDAnnotation] != "" {
		return false, nil
	}
	err := r.Get(ctx, client.ObjectKeyFromObject(forge), &hyperv1.Gitea{})
	if apierrors.IsNotFound(err) || meta.IsNoMatchError(err) {
		return false, nil
	}
	return err == nil, err
}

// sameName requeues the object of the watching controller's kind with the
// event's object's name: the Forge named after a Gitea, or the other way.
func sameName() handler.EventHandler {
	return handler.EnqueueRequestsFromMapFunc(func(_ context.Context, obj client.Object) []reconcile.Request {
		return []reconcile.Request{{NamespacedName: client.ObjectKeyFromObject(obj)}}
	})
}

// giteaCreatedOrDeleted passes the Gitea events a Forge's migratingFromGitea
// depends on.
var giteaCreatedOrDeleted = predicate.Funcs{
	UpdateFunc: func(event.UpdateEvent) bool { return false },
}

// GiteaReconciler moves deprecated Gitea resources onto Forges.
type GiteaReconciler struct {
	client.Client
	// APIReader reads Forges with their managed fields, which the cache
	// drops, and lists the objects a Gitea owns without caching them.
	APIReader client.Reader
	Recorder  events.EventRecorder
	// Forge cleans up the object storage of a Gitea deleted before it
	// moved to a Forge.
	Forge *ForgeReconciler
}

// +kubebuilder:rbac:groups=hyperspike.io,resources=gitea,verbs=get;list;watch;update;patch
// +kubebuilder:rbac:groups=hyperspike.io,resources=gitea/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=hyperspike.io,resources=gitea/finalizers,verbs=update
// +kubebuilder:rbac:groups="",resources=services;secrets;serviceaccounts;configmaps,verbs=list;patch
// +kubebuilder:rbac:groups=apps,resources=statefulsets,verbs=list;patch
// +kubebuilder:rbac:groups=policy,resources=poddisruptionbudgets,verbs=list;patch
// +kubebuilder:rbac:groups=networking.k8s.io,resources=ingresses;networkpolicies,verbs=list;patch
// +kubebuilder:rbac:groups=rbac.authorization.k8s.io,resources=roles;rolebindings,verbs=list;patch
// +kubebuilder:rbac:groups=cert-manager.io,resources=certificates,verbs=list;patch
// +kubebuilder:rbac:groups=acid.zalan.do,resources=postgresqls,verbs=list;patch
// +kubebuilder:rbac:groups=postgresql.cnpg.io,resources=clusters,verbs=list;patch
// +kubebuilder:rbac:groups=hyperspike.io,resources=valkeys,verbs=list;patch
// +kubebuilder:rbac:groups=monitoring.coreos.com,resources=servicemonitors,verbs=list;patch
// +kubebuilder:rbac:groups=gateway.networking.k8s.io,resources=httproutes;tcproutes;backendtlspolicies;referencegrants,verbs=list;patch

// Reconcile moves a Gitea onto its Forge and keeps them in step.
func (r *GiteaReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	gitea := &hyperv1.Gitea{}
	if err := r.Get(ctx, req.NamespacedName, gitea); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	forge, err := r.liveForge(ctx, req.NamespacedName)
	if err != nil {
		return ctrl.Result{}, err
	}
	if !gitea.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, r.finalize(ctx, gitea, forge)
	}
	if !controllerutil.ContainsFinalizer(gitea, giteaFinalizer) {
		controllerutil.AddFinalizer(gitea, giteaFinalizer)
		if err := r.Update(ctx, gitea); err != nil {
			return ctrl.Result{}, err
		}
	}
	if forge == nil {
		if forge, err = r.createForge(ctx, gitea); err != nil {
			return ctrl.Result{}, err
		}
	}
	if err := r.migrate(ctx, gitea, forge); err != nil {
		return ctrl.Result{}, err
	}
	reason, msg := reasonMirrored, fmt.Sprintf("Forge %s runs this instance, and this Gitea's spec is copied to it. "+
		"Change kind: Gitea to kind: Forge in its manifest, apply it, then delete this Gitea", forge.Name)
	if forge.Annotations[giteaUIDAnnotation] != string(gitea.UID) || managedDirectly(forge) {
		reason, msg = reasonManagedDirectly, fmt.Sprintf("Forge %s is managed directly, so this Gitea is no longer read. "+
			"Delete it; the Forge is kept", forge.Name)
	} else if !equality.Semantic.DeepEqual(forge.Spec, gitea.Spec) {
		forge.Spec = *gitea.Spec.DeepCopy()
		// managedFields left set would replace the server's.
		forge.ManagedFields = nil
		if err := r.Update(ctx, forge, client.FieldOwner(giteaFieldOwner)); err != nil {
			return ctrl.Result{}, err
		}
	}
	return ctrl.Result{}, r.mirrorStatus(ctx, gitea, forge, reason, msg)
}

// liveForge reads the Forge named key from the API server, with its managed
// fields, or returns nil when there is none.
func (r *GiteaReconciler) liveForge(ctx context.Context, key types.NamespacedName) (*hyperv1.Forge, error) {
	forge := &hyperv1.Forge{}
	if err := r.APIReader.Get(ctx, key, forge); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	return forge, nil
}

// createForge creates the Forge for gitea from its spec. Its object name
// prefix is recorded once its objects have moved, in migrate.
func (r *GiteaReconciler) createForge(ctx context.Context, gitea *hyperv1.Gitea) (*hyperv1.Forge, error) {
	forge := &hyperv1.Forge{
		ObjectMeta: metav1.ObjectMeta{Name: gitea.Name, Namespace: gitea.Namespace},
		Spec:       *gitea.Spec.DeepCopy(),
	}
	if err := r.Create(ctx, forge, client.FieldOwner(giteaFieldOwner)); err != nil {
		return nil, err
	}
	r.Recorder.Eventf(gitea, forge, corev1.EventTypeNormal, "Migrating", "CreateForge",
		"Created Forge %s from this Gitea; Gitea is deprecated", forge.Name)
	return forge, nil
}

// migrate moves gitea's objects to forge, then releases the Gitea's object
// storage finalizer, which the Forge holds from then on.
func (r *GiteaReconciler) migrate(ctx context.Context, gitea *hyperv1.Gitea, forge *hyperv1.Forge) error {
	if err := r.moveToForge(ctx, gitea, forge); err != nil {
		return err
	}
	if forge.Annotations[giteaUIDAnnotation] == string(gitea.UID) && controllerutil.ContainsFinalizer(gitea, objectFinalizer) {
		controllerutil.RemoveFinalizer(gitea, objectFinalizer)
		return r.Update(ctx, gitea)
	}
	return nil
}

// moveToForge moves gitea's objects to forge, unless forge was already made
// from a Gitea. It records the Gitea's UID and object name prefix on the
// Forge, with the object storage finalizer, before the Gitea's is released,
// so a crash part way leaves the cleanup with one of them.
func (r *GiteaReconciler) moveToForge(ctx context.Context, gitea *hyperv1.Gitea, forge *hyperv1.Forge) error {
	if forge.Annotations[giteaUIDAnnotation] == "" {
		if err := r.adoptOwned(ctx, gitea, forge); err != nil {
			return fmt.Errorf("move the objects of Gitea %s to its Forge: %w", gitea.Name, err)
		}
		base := forge.DeepCopy()
		if forge.Annotations == nil {
			forge.Annotations = map[string]string{}
		}
		forge.Annotations[giteaUIDAnnotation] = string(gitea.UID)
		if controllerutil.ContainsFinalizer(gitea, objectFinalizer) || gitea.Annotations[objectPrefixAnnotation] != "" {
			forge.Annotations[objectPrefixAnnotation] = objectPrefix(asForge(gitea))
		}
		if controllerutil.ContainsFinalizer(gitea, objectFinalizer) {
			controllerutil.AddFinalizer(forge, objectFinalizer)
		}
		if err := r.Patch(ctx, forge, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})); err != nil {
			return err
		}
		r.Recorder.Eventf(gitea, forge, corev1.EventTypeNormal, "Migrated", "MoveObjects",
			"Moved the objects of this Gitea to Forge %s", forge.Name)
	}
	return nil
}

// finalize handles a Gitea being deleted. Its objects are moved to its Forge
// first, if it has one, so a Gitea deleted in favour of a Forge applied
// beside it doesn't take them with it, and the Forge is deleted unless it is
// managed directly. A Gitea that never moved to a Forge cleans up its object
// storage as before.
func (r *GiteaReconciler) finalize(ctx context.Context, gitea *hyperv1.Gitea, forge *hyperv1.Forge) error {
	if !controllerutil.ContainsFinalizer(gitea, giteaFinalizer) && !controllerutil.ContainsFinalizer(gitea, objectFinalizer) {
		return nil
	}
	switch {
	case forge != nil && forge.DeletionTimestamp.IsZero():
		if err := r.moveToForge(ctx, gitea, forge); err != nil {
			return err
		}
		if forge.Annotations[giteaUIDAnnotation] == string(gitea.UID) && !managedDirectly(forge) {
			if err := r.Delete(ctx, forge); client.IgnoreNotFound(err) != nil {
				return err
			}
			r.Recorder.Eventf(gitea, forge, corev1.EventTypeNormal, "Deleting", "DeleteForge",
				"Deleting Forge %s with this Gitea", forge.Name)
		} else {
			r.Recorder.Eventf(gitea, forge, corev1.EventTypeNormal, "Deleting", "KeepForge",
				"Forge %s is managed directly, so it is kept", forge.Name)
		}
	case controllerutil.ContainsFinalizer(gitea, objectFinalizer):
		if err := r.Forge.cleanupObjectStorage(ctx, asForge(gitea), gitea); err != nil {
			return err
		}
	}
	controllerutil.RemoveFinalizer(gitea, objectFinalizer)
	controllerutil.RemoveFinalizer(gitea, giteaFinalizer)
	return client.IgnoreNotFound(r.Update(ctx, gitea))
}

// asForge is gitea as the Forge reconciler sees one, for naming and cleaning
// up its cloud resources before it has a Forge.
func asForge(gitea *hyperv1.Gitea) *hyperv1.Forge {
	return &hyperv1.Forge{
		TypeMeta:   metav1.TypeMeta{APIVersion: hyperv1.SchemeGroupVersion.String(), Kind: "Forge"},
		ObjectMeta: *gitea.ObjectMeta.DeepCopy(),
		Spec:       *gitea.Spec.DeepCopy(),
		Status:     *gitea.Status.DeepCopy(),
	}
}

// managedDirectly reports whether a field manager other than the operator's
// Gitea copy owns part of forge's spec: someone applied or edited the Forge.
func managedDirectly(forge *hyperv1.Forge) bool {
	for _, mf := range forge.ManagedFields {
		if mf.Manager == giteaFieldOwner || mf.Subresource != "" || mf.FieldsV1 == nil {
			continue
		}
		fields := map[string]json.RawMessage{}
		if err := json.Unmarshal(mf.FieldsV1.GetRawBytes(), &fields); err != nil {
			continue
		}
		if _, ok := fields["f:spec"]; ok {
			return true
		}
	}
	return false
}

// mirrorStatus copies forge's status to gitea, with a Migrated condition, so
// what waits on the Gitea's Ready keeps working. A condition the Forge has
// observed at its current generation is stamped with the Gitea's.
func (r *GiteaReconciler) mirrorStatus(ctx context.Context, gitea *hyperv1.Gitea, forge *hyperv1.Forge, reason, msg string) error {
	before := gitea.DeepCopy()
	status := forge.Status.DeepCopy()
	for i := range status.Conditions {
		if status.Conditions[i].ObservedGeneration == forge.Generation {
			status.Conditions[i].ObservedGeneration = gitea.Generation
		}
	}
	if old := meta.FindStatusCondition(gitea.Status.Conditions, conditionMigrated); old != nil {
		meta.SetStatusCondition(&status.Conditions, *old)
	}
	gitea.Status = *status
	if c := meta.FindStatusCondition(before.Status.Conditions, conditionMigrated); c == nil || c.Reason != reason {
		r.Recorder.Eventf(gitea, forge, corev1.EventTypeNormal, reason, "Migrate", "%s", msg)
	}
	meta.SetStatusCondition(&gitea.Status.Conditions, metav1.Condition{
		Type: conditionMigrated, Status: metav1.ConditionTrue, Reason: reason, Message: msg,
		ObservedGeneration: gitea.Generation,
	})
	if equality.Semantic.DeepEqual(before.Status, gitea.Status) {
		return nil
	}
	// An update sends the whole status, with the status.ready the schema
	// requires; it fails on a stale read, and the Forge's next change
	// requeues the Gitea.
	return client.IgnoreNotFound(r.Status().Update(ctx, gitea))
}

// giteaOwnedKinds are the kinds the Forge reconciler creates owned by the
// instance. A kind whose CRD isn't installed is skipped.
var giteaOwnedKinds = []schema.GroupVersionKind{
	{Version: "v1", Kind: "Service"},
	{Version: "v1", Kind: "Secret"},
	{Version: "v1", Kind: "ServiceAccount"},
	{Version: "v1", Kind: "ConfigMap"},
	{Group: "apps", Version: "v1", Kind: "StatefulSet"},
	{Group: "policy", Version: "v1", Kind: "PodDisruptionBudget"},
	{Group: "networking.k8s.io", Version: "v1", Kind: "Ingress"},
	{Group: "networking.k8s.io", Version: "v1", Kind: "NetworkPolicy"},
	{Group: "rbac.authorization.k8s.io", Version: "v1", Kind: "Role"},
	{Group: "rbac.authorization.k8s.io", Version: "v1", Kind: "RoleBinding"},
	{Group: "cert-manager.io", Version: "v1", Kind: "Certificate"},
	zalandoGVK,
	cnpgClusterGVK,
	valkeyv1.GroupVersion.WithKind("Valkey"),
	{Group: "monitoring.coreos.com", Version: "v1", Kind: "ServiceMonitor"},
	gatewayV1.WithKind("HTTPRoute"),
	gatewayV1.WithKind("TCPRoute"),
	gatewayV1alpha2.WithKind("TCPRoute"),
	gatewayV1.WithKind("BackendTLSPolicy"),
	gatewayV1.WithKind("ReferenceGrant"),
	gatewayV1beta1.WithKind("ReferenceGrant"),
}

// adoptOwned points the owner references of everything gitea owns at forge.
// It reads metadata only, from the API server, so it neither caches nor
// fetches the data of every Secret in the namespace.
func (r *GiteaReconciler) adoptOwned(ctx context.Context, gitea *hyperv1.Gitea, forge *hyperv1.Forge) error {
	logger := log.FromContext(ctx)
	for _, gvk := range giteaOwnedKinds {
		list := &metav1.PartialObjectMetadataList{}
		list.SetGroupVersionKind(gvk.GroupVersion().WithKind(gvk.Kind + "List"))
		if err := r.APIReader.List(ctx, list, client.InNamespace(gitea.Namespace)); err != nil {
			if meta.IsNoMatchError(err) || apierrors.IsNotFound(err) {
				continue
			}
			return fmt.Errorf("list %s: %w", gvk.Kind, err)
		}
		for i := range list.Items {
			obj := &list.Items[i]
			refs, moved := reownRefs(obj.OwnerReferences, gitea.UID, forge)
			if !moved {
				continue
			}
			base := obj.DeepCopy()
			obj.OwnerReferences = refs
			obj.SetGroupVersionKind(gvk)
			if err := r.Patch(ctx, obj, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})); err != nil {
				return fmt.Errorf("move %s %s: %w", gvk.Kind, obj.Name, err)
			}
			logger.Info("moved to Forge", "kind", gvk.Kind, "name", obj.Name, "forge", forge.Name)
		}
	}
	return nil
}

// reownRefs replaces the references to the owner with UID from with ones to
// forge, keeping their controller and blockOwnerDeletion settings.
func reownRefs(refs []metav1.OwnerReference, from types.UID, forge *hyperv1.Forge) ([]metav1.OwnerReference, bool) {
	out := make([]metav1.OwnerReference, 0, len(refs))
	moved := false
	for _, ref := range refs {
		if ref.UID == from {
			ref.APIVersion = hyperv1.SchemeGroupVersion.String()
			ref.Kind = "Forge"
			ref.Name = forge.Name
			ref.UID = forge.UID
			moved = true
		}
		out = append(out, ref)
	}
	return out, moved
}

// SetupWithManager sets up the controller with the Manager.
func (r *GiteaReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&hyperv1.Gitea{}).
		Watches(&hyperv1.Forge{}, sameName()).
		Complete(r)
}
