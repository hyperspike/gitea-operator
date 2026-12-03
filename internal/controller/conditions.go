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
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"
)

// Condition types shared across resources.
const (
	// conditionReady is True once the resource exists in Gitea.
	conditionReady = "Ready"
	// conditionSynced is True when the Gitea resource matches the spec.
	conditionSynced = "Synced"
)

// markCondition records a condition in conditions, stamped with obj's
// generation. It doesn't write the status. conditions must point into obj's
// status.
func markCondition(obj client.Object, conditions *[]metav1.Condition,
	conditionType string, status metav1.ConditionStatus, reason, message string) {
	meta.SetStatusCondition(conditions, metav1.Condition{
		Type:               conditionType,
		Status:             status,
		Reason:             reason,
		Message:            message,
		ObservedGeneration: obj.GetGeneration(),
	})
}

// Reasons for a resource's Ready condition, shared by the controllers of
// resources that live in a Gitea instance.
const (
	reasonGiteaNotFound = "GiteaNotFound"
	reasonGiteaNotReady = "GiteaNotReady"
	reasonSyncFailed    = "SyncFailed"
	reasonSynced        = "Synced"
)

// markReadyCondition records the Ready condition from a reconcile's outcome:
// False with reasonSyncFailed and the error when err is set, and otherwise
// the given status. It doesn't write the status.
func markReadyCondition(obj client.Object, conditions *[]metav1.Condition, err error,
	status metav1.ConditionStatus, reason, message string) {
	if err != nil {
		status, reason, message = metav1.ConditionFalse, reasonSyncFailed, err.Error()
	}
	markCondition(obj, conditions, conditionReady, status, reason, message)
}

// patchStatus writes the status a reconcile built in memory, as one merge
// patch, when changed says it differs from what was read. The patch carries
// the object's current resourceVersion, so a status built from a stale read
// fails with a conflict instead of overwriting a newer one; the caller
// requeues on that. before is the object as read, and is modified.
func patchStatus(ctx context.Context, c client.Client, obj, before client.Object, changed bool) error {
	if !changed {
		return nil
	}
	// The reconcile may have updated the object (a finalizer), moving its
	// resourceVersion on; the lock is against the latest one it saw.
	before.SetResourceVersion(obj.GetResourceVersion())
	err := c.Status().Patch(ctx, obj, client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{}))
	return client.IgnoreNotFound(err)
}

// finishStatus writes the status after a reconcile and combines the
// reconcile's result with the write's. A conflict from a stale read requeues
// instead of reporting an error.
func finishStatus(ctx context.Context, c client.Client, obj, before client.Object, changed bool,
	res ctrl.Result, err error) (ctrl.Result, error) {
	serr := patchStatus(ctx, c, obj, before, changed)
	switch {
	case serr == nil:
		return res, err
	case err != nil:
		log.FromContext(ctx).Error(serr, "failed to write status")
		return res, err
	case apierrors.IsConflict(serr):
		return ctrl.Result{RequeueAfter: time.Second}, nil
	default:
		return res, serr
	}
}
