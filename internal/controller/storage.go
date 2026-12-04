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

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	hyperv1 "hyperspike.io/forge-operator/api/v1"
)

// +kubebuilder:rbac:groups="",resources=persistentvolumeclaims,verbs=get;list;watch;update;patch

// Default volume sizes, used when the spec doesn't set one.
var (
	defaultGiteaSize    = resource.MustParse("50Gi")
	defaultDatabaseSize = resource.MustParse("15Gi")
	defaultRunnerSize   = resource.MustParse("10Gi")
)

// Event reasons for volume sizes that can't be applied.
const (
	reasonStorageShrink        = "StorageShrinkUnsupported"
	reasonStorageNotExpandable = "StorageNotExpandable"
	reasonStorageExpanding     = "StorageExpanding"
)

func giteaSize(gitea *hyperv1.Gitea) resource.Quantity {
	if s := gitea.Spec.Storage; s != nil && s.GiteaSize != nil {
		return *s.GiteaSize
	}
	return defaultGiteaSize
}

func databaseSize(gitea *hyperv1.Gitea) resource.Quantity {
	if s := gitea.Spec.Storage; s != nil && s.DatabaseSize != nil {
		return *s.DatabaseSize
	}
	return defaultDatabaseSize
}

func runnerSize(runner *hyperv1.Runner) resource.Quantity {
	if s := runner.Spec.Storage; s != nil && s.Size != nil {
		return *s.Size
	}
	return defaultRunnerSize
}

// statefulSetPVC names the PVC a StatefulSet creates from a volume claim
// template for one replica.
func statefulSetPVC(template, sts string, ordinal int) string {
	return fmt.Sprintf("%s-%s-%d", template, sts, ordinal)
}

// growPVC raises a PVC's storage request to want. StatefulSet volume claim
// templates are immutable, so existing volumes are grown in place. A
// missing PVC (not created yet) is left alone. Kubernetes only grows a PVC
// whose StorageClass allows expansion, and never shrinks one: those cases
// are reported as Warning events on owner, not returned as errors, so they
// don't block the rest of the reconcile.
func growPVC(ctx context.Context, c client.Client, rec events.EventRecorder, owner runtime.Object,
	key types.NamespacedName, want resource.Quantity) error {
	logger := log.FromContext(ctx)
	pvc := &corev1.PersistentVolumeClaim{}
	if err := c.Get(ctx, key, pvc); err != nil {
		return client.IgnoreNotFound(err)
	}
	have := pvc.Spec.Resources.Requests[corev1.ResourceStorage]
	switch cmp := want.Cmp(have); {
	case cmp == 0:
		return nil
	case cmp < 0:
		rec.Eventf(owner, pvc, corev1.EventTypeWarning, reasonStorageShrink, "Resize",
			"PVC %s is %s; volumes can't shrink to %s", key.Name, have.String(), want.String())
		return nil
	}

	if pvc.Spec.Resources.Requests == nil {
		pvc.Spec.Resources.Requests = corev1.ResourceList{}
	}
	pvc.Spec.Resources.Requests[corev1.ResourceStorage] = want
	if err := c.Update(ctx, pvc); err != nil {
		// The PVC admission plugin rejects resizing a PVC whose StorageClass
		// doesn't allow expansion.
		if apierrors.IsForbidden(err) || apierrors.IsInvalid(err) {
			rec.Eventf(owner, pvc, corev1.EventTypeWarning, reasonStorageNotExpandable, "Resize",
				"PVC %s can't grow from %s to %s: %v", key.Name, have.String(), want.String(), err)
			return nil
		}
		return err
	}
	logger.Info("growing PVC", "pvc", key.Name, "from", have.String(), "to", want.String())
	rec.Eventf(owner, pvc, corev1.EventTypeNormal, reasonStorageExpanding, "Resize",
		"PVC %s is growing from %s to %s", key.Name, have.String(), want.String())
	return nil
}

// growSize returns the database volume size to write, given the size the
// database CR has now. It only ever grows; a smaller want is reported and the
// current size kept. ok is false when nothing should change.
func growSize(rec events.EventRecorder, owner runtime.Object, what, current string, want resource.Quantity) (string, bool) {
	have, err := resource.ParseQuantity(current)
	if err != nil {
		// Not a size we can compare; set the one the spec asks for.
		return want.String(), current != want.String()
	}
	switch cmp := want.Cmp(have); {
	case cmp > 0:
		return want.String(), true
	case cmp < 0:
		rec.Eventf(owner, nil, corev1.EventTypeWarning, reasonStorageShrink, "Resize",
			"%s volume is %s; volumes can't shrink to %s", what, have.String(), want.String())
	}
	return current, false
}

// sizeString formats a size the way the database CRs take it.
func sizeString(q resource.Quantity) string {
	return q.String()
}

// giteaVolumeRetention is the Gitea StatefulSet's claim retention policy:
// spec.storage.whenDeleted when the Gitea is deleted, and Retain on scale
// down, which a one-replica StatefulSet never does.
func giteaVolumeRetention(gitea *hyperv1.Gitea) *appsv1.StatefulSetPersistentVolumeClaimRetentionPolicy {
	deleted := appsv1.RetainPersistentVolumeClaimRetentionPolicyType
	if gitea.Spec.Storage != nil && gitea.Spec.Storage.WhenDeleted == hyperv1.VolumeDelete {
		deleted = appsv1.DeletePersistentVolumeClaimRetentionPolicyType
	}
	return &appsv1.StatefulSetPersistentVolumeClaimRetentionPolicy{
		WhenDeleted: deleted,
		WhenScaled:  appsv1.RetainPersistentVolumeClaimRetentionPolicyType,
	}
}

// runnerVolumeRetention deletes runner volumes with their replicas: they
// hold only Docker images and build caches, which a new runner rebuilds.
func runnerVolumeRetention() *appsv1.StatefulSetPersistentVolumeClaimRetentionPolicy {
	return &appsv1.StatefulSetPersistentVolumeClaimRetentionPolicy{
		WhenDeleted: appsv1.DeletePersistentVolumeClaimRetentionPolicyType,
		WhenScaled:  appsv1.DeletePersistentVolumeClaimRetentionPolicyType,
	}
}
