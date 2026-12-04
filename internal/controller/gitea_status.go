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

	cnpgv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	zalandov1 "github.com/zalando/postgres-operator/pkg/apis/acid.zalan.do/v1"
	appsv1 "k8s.io/api/apps/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	hyperv1 "hyperspike.io/forge-operator/api/v1"
)

// Gitea condition types. conditionReady mirrors status.ready.
const (
	conditionDatabaseReady = "DatabaseReady"
	conditionCacheReady    = "CacheReady"
	conditionInstanceReady = "InstanceReady"
	conditionAPIToken      = "ApiToken"
)

// Reasons for a Gitea's Ready condition being False.
const (
	reasonPostgresOperatorMissing = "PostgresOperatorMissing"
	reasonDatabaseNotReady        = "DatabaseNotReady"
	reasonCacheNotReady           = "CacheNotReady"
	reasonInstanceNotReady        = "InstanceNotReady"
	reasonAPIUnavailable          = "APIUnavailable"
)

// markGitea records a condition on the Gitea's status in memory. Reconcile
// writes the status once, at the end.
func markGitea(gitea *hyperv1.Forge, conditionType string, status metav1.ConditionStatus, reason, message string) {
	markCondition(gitea, &gitea.Status.Conditions, conditionType, status, reason, message)
}

// markReady sets the Ready condition and status.ready together.
func markReady(gitea *hyperv1.Forge, ready bool, reason, message string) {
	status := metav1.ConditionFalse
	if ready {
		status = metav1.ConditionTrue
	}
	markGitea(gitea, conditionReady, status, reason, message)
	gitea.Status.Ready = ready
}

// writeGiteaStatus writes the status the reconcile built, in one patch and
// only when it differs from before. The patch carries the resourceVersion the
// reconcile read, so a status computed from a stale read is rejected with a
// conflict instead of overwriting a newer one, and it always carries
// status.ready, which the schema requires and a plain diff would leave out
// while it stays false.
func (r *ForgeReconciler) writeGiteaStatus(ctx context.Context, gitea *hyperv1.Forge, before *hyperv1.ForgeStatus) error {
	if equality.Semantic.DeepEqual(before, &gitea.Status) {
		return nil
	}
	old := gitea.DeepCopy()
	old.Status = *before
	diff, err := client.MergeFromWithOptions(old, client.MergeFromWithOptimisticLock{}).Data(gitea)
	if err != nil {
		return err
	}
	patch := map[string]any{}
	if err := json.Unmarshal(diff, &patch); err != nil {
		return err
	}
	status, _ := patch["status"].(map[string]any)
	if status == nil {
		status = map[string]any{}
	}
	status["ready"] = gitea.Status.Ready
	patch["status"] = status
	data, err := json.Marshal(patch)
	if err != nil {
		return err
	}
	err = r.Status().Patch(ctx, gitea, client.RawPatch(types.MergePatchType, data))
	return client.IgnoreNotFound(err)
}

// instanceUp reports whether Gitea's StatefulSet has a ready pod running its
// current template. The StatefulSet is owned, so its status changes trigger a
// reconcile.
func (r *ForgeReconciler) instanceUp(ctx context.Context, gitea *hyperv1.Forge) (bool, error) {
	sts := &appsv1.StatefulSet{}
	err := r.Get(ctx, types.NamespacedName{Name: gitea.Name, Namespace: gitea.Namespace}, sts)
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return stsUp(sts), nil
}

// stsUp reports whether sts has observed its latest spec and has a pod of
// that spec ready. Gitea runs a single replica, so an updated replica and a
// ready one are the same pod.
func stsUp(sts *appsv1.StatefulSet) bool {
	return sts.Status.ObservedGeneration >= sts.Generation &&
		sts.Status.UpdatedReplicas > 0 && sts.Status.ReadyReplicas > 0
}

// kindServed reports whether the API server serves gvk. The manager's
// RESTMapper rediscovers on a miss, so CRDs installed after the operator
// started are found. Only a definite no-match counts as not served; a failed
// discovery is left to the request that follows to report.
func kindServed(mapper meta.RESTMapper, gvk schema.GroupVersionKind) bool {
	_, err := mapper.RESTMapping(gvk.GroupKind(), gvk.Version)
	return !meta.IsNoMatchError(err)
}

// The Postgres CRs a Gitea's database is made from.
var (
	cnpgClusterGVK = cnpgv1.SchemeGroupVersion.WithKind("Cluster")
	// Zalando registers its kind in lower case.
	zalandoGVK = zalandov1.SchemeGroupVersion.WithKind("postgresql")
)

// postgresProvider names the operator that runs the Gitea's database:
// spec.postgres.provider, or the Zalando operator when it's unset.
func postgresProvider(gitea *hyperv1.Forge) string {
	if gitea.Spec.Postgres.Provider == Cnpg {
		return Cnpg
	}
	return "zalando"
}

// postgresName is the name of the Gitea's Postgres CR.
func postgresName(gitea *hyperv1.Forge) string {
	if gitea.Spec.Postgres.Provider == Cnpg {
		return gitea.Name + "-db"
	}
	return gitea.Name + "-" + gitea.Name
}

// postgresServed reports whether the CRD of the Gitea's Postgres provider is
// installed.
func (r *ForgeReconciler) postgresServed(gitea *hyperv1.Forge) bool {
	if gitea.Spec.Postgres.Provider == Cnpg {
		return kindServed(r.RESTMapper(), cnpgClusterGVK)
	}
	return kindServed(r.RESTMapper(), zalandoGVK)
}
