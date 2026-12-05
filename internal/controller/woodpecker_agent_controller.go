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
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	hyperv1 "hyperspike.io/forge-operator/api/v1"
)

const (
	verbGet    = "get"
	verbCreate = "create"
	verbList   = "list"
	verbDelete = "delete"

	woodpeckerAgentFinalizer = "woodpeckeragent.hyperspike.io/finalizer"
	// woodpeckerAgentOwnerLabel marks the pipeline Role and RoleBinding,
	// which may be in another namespace than the agent, and the step pods
	// the agents start.
	woodpeckerAgentOwnerLabel = "hyperspike.io/woodpecker-agent"
	// woodpeckerAgentPodLabel on a step pod is the UID of the agent pod
	// that started it.
	woodpeckerAgentPodLabel = "hyperspike.io/woodpecker-agent-pod"
	// woodpeckerPipelinesAnnotation on a namespace lists the namespaces,
	// comma-separated, whose agents may run pipelines in it, or "*" for
	// any. Agents get rights to create pods and Secrets there, so a
	// namespace other than the agent's own must opt in.
	woodpeckerPipelinesAnnotation = "hyperspike.io/woodpecker-agent-namespaces"
	// woodpeckerAgentSecretHash on the agents' and the server's pod
	// templates rolls them when the agent secret or token changes: they read
	// it once, at start.
	woodpeckerAgentSecretHash = "hyperspike.io/agent-secret-hash" // #nosec G101 -- an annotation name, not a credential
)

// pipelineNamespacePollInterval is how often an agent whose pipeline
// namespace hasn't let it in looks again: namespaces aren't watched, so
// the operator needs no right to list them all.
const pipelineNamespacePollInterval = time.Minute

// WoodpeckerAgentReconciler reconciles a WoodpeckerAgent object.
type WoodpeckerAgentReconciler struct {
	client.Client
	Recorder events.EventRecorder
	Scheme   *runtime.Scheme
	// OpenShift leaves the pods' UIDs to the namespace's range.
	OpenShift bool
}

// +kubebuilder:rbac:groups=hyperspike.io,resources=woodpeckeragents,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=hyperspike.io,resources=woodpeckeragents/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=hyperspike.io,resources=woodpeckeragents/finalizers,verbs=update
// The agents' pipeline Role grants these, which the operator must hold to
// grant.
// +kubebuilder:rbac:groups="",resources=pods,verbs=create;delete;get;list;watch
// +kubebuilder:rbac:groups="",resources=pods/log,verbs=get
// +kubebuilder:rbac:groups="",resources=persistentvolumeclaims;services;secrets,verbs=create;delete
// +kubebuilder:rbac:groups="",resources=namespaces,verbs=get

// Reconcile runs Woodpecker agents that run workflows as pods: a
// ServiceAccount, a Role and RoleBinding in the pipeline namespace, the
// agent secret or token, and a StatefulSet of stateless agents. The status
// is built in memory and written once, at the end.
func (r *WoodpeckerAgentReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	agent := &hyperv1.WoodpeckerAgent{}
	if err := r.Get(ctx, req.NamespacedName, agent); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if agent.GetDeletionTimestamp() != nil {
		return ctrl.Result{}, r.finalizeAgent(ctx, agent)
	}
	if controllerutil.AddFinalizer(agent, woodpeckerAgentFinalizer) {
		if err := r.Update(ctx, agent); err != nil {
			return ctrl.Result{}, err
		}
	}
	before := agent.DeepCopy()
	res, err := r.reconcileAgent(ctx, agent)
	changed := !equality.Semantic.DeepEqual(before.Status, agent.Status)
	return finishStatus(ctx, r.Client, agent, before, changed, res, err)
}

// agentServer is what the agents connect with: the server's gRPC address,
// the key of their secret or token, and TLS settings.
type agentServer struct {
	address string
	secret  corev1.SecretKeySelector
	secure  bool
	ca      *corev1.SecretKeySelector
	// secretHash and caHash roll the agents when their secret or CA
	// changes.
	secretHash string
	caHash     string
}

func (r *WoodpeckerAgentReconciler) reconcileAgent(ctx context.Context, agent *hyperv1.WoodpeckerAgent) (ctrl.Result, error) {
	srv, ok, err := r.resolveServer(ctx, agent)
	if err != nil {
		markReadyCondition(agent, &agent.Status.Conditions, err, "", "", "")
		return ctrl.Result{}, err
	}
	if !ok {
		return ctrl.Result{}, nil
	}
	allowed, err := r.pipelineNamespaceAllowed(ctx, agent)
	if err != nil {
		markReadyCondition(agent, &agent.Status.Conditions, err, "", "", "")
		return ctrl.Result{}, err
	}
	if !allowed {
		// Rights granted before the namespace withdrew its consent go.
		if err := r.deletePipelineRBAC(ctx, agent, ""); err != nil {
			return ctrl.Result{}, err
		}
		ns := pipelineNamespace(agent)
		markCondition(agent, &agent.Status.Conditions, conditionReady, metav1.ConditionFalse, "PipelineNamespaceNotAllowed",
			fmt.Sprintf("namespace %s doesn't list %s in its %s annotation", ns, agent.Namespace, woodpeckerPipelinesAnnotation))
		// Namespaces aren't watched; look again later.
		return ctrl.Result{RequeueAfter: pipelineNamespacePollInterval}, nil
	}
	agent.Status.Server = srv.address
	replacing, err := r.upsertAgent(ctx, agent, srv)
	if err == nil {
		err = r.collectLeftovers(ctx, agent)
	}
	if err == nil && replacing {
		markCondition(agent, &agent.Status.Conditions, conditionReady, metav1.ConditionFalse, "Replacing",
			"replacing the agents' StatefulSet, whose volumes stateless agents no longer use")
		return ctrl.Result{}, nil
	}
	markReadyCondition(agent, &agent.Status.Conditions, err, metav1.ConditionTrue, reasonSynced,
		"the agents' StatefulSet is in place, connecting to "+srv.address)
	return ctrl.Result{}, err
}

// pipelineNamespaceAllowed reports whether the agents may run pipelines in
// their pipeline namespace: their own, or one whose
// woodpeckerPipelinesAnnotation lists theirs. Without that, anyone who can
// create a WoodpeckerAgent could have the operator grant them pods and
// Secrets in any namespace.
func (r *WoodpeckerAgentReconciler) pipelineNamespaceAllowed(ctx context.Context, agent *hyperv1.WoodpeckerAgent) (bool, error) {
	name := pipelineNamespace(agent)
	if name == agent.Namespace {
		return true, nil
	}
	ns := &corev1.Namespace{}
	if err := r.Get(ctx, types.NamespacedName{Name: name}, ns); err != nil {
		return false, client.IgnoreNotFound(err)
	}
	for allowed := range strings.SplitSeq(ns.Annotations[woodpeckerPipelinesAnnotation], ",") {
		if allowed = strings.TrimSpace(allowed); allowed == "*" || allowed == agent.Namespace {
			return true, nil
		}
	}
	return false, nil
}

// resolveServer finds what the agents connect with. ok is false, with the
// Ready condition saying why, while it isn't there yet; what it waits on is
// watched.
func (r *WoodpeckerAgentReconciler) resolveServer(ctx context.Context, agent *hyperv1.WoodpeckerAgent) (agentServer, bool, error) {
	notReady := func(reason, msg string) {
		markCondition(agent, &agent.Status.Conditions, conditionReady, metav1.ConditionFalse, reason, msg)
	}
	if s := agent.Spec.Server; s != nil {
		srv := agentServer{address: s.Address, secret: s.TokenSecretRef, secure: s.Secure, ca: s.CASecretRef}
		for _, ref := range []*corev1.SecretKeySelector{&s.TokenSecretRef, s.CASecretRef} {
			if ref == nil {
				continue
			}
			v, _, err := secretValue(ctx, r.Client, agent.Namespace, *ref)
			if apierrors.IsNotFound(err) {
				notReady("SecretNotFound", err.Error())
				return agentServer{}, false, nil
			}
			if err != nil {
				return agentServer{}, false, err
			}
			if ref == s.CASecretRef {
				srv.caHash = shortHash([]byte(v))
			} else {
				srv.secretHash = shortHash([]byte(v))
			}
		}
		return srv, true, nil
	}

	ref := agent.Spec.Woodpecker
	key := types.NamespacedName{Name: ref.Name, Namespace: refNamespace(ref.Namespace, agent.Namespace)}
	wp := &hyperv1.Woodpecker{}
	if err := r.Get(ctx, key, wp); err != nil {
		if apierrors.IsNotFound(err) {
			notReady("WoodpeckerNotFound", err.Error())
			return agentServer{}, false, nil
		}
		return agentServer{}, false, err
	}
	if wp.Status.GRPCAddress == "" || wp.Status.AgentSecretName == "" {
		notReady("WoodpeckerNotReady", fmt.Sprintf("waiting for Woodpecker %s to be deployed", key))
		return agentServer{}, false, nil
	}
	// The agent secret is in the Woodpecker's namespace; a copy is kept in
	// the agent's.
	value, _, err := secretValue(ctx, r.Client, key.Namespace, corev1.SecretKeySelector{
		LocalObjectReference: corev1.LocalObjectReference{Name: wp.Status.AgentSecretName},
		Key:                  woodpeckerAgentSecretKey,
	})
	if err != nil {
		return agentServer{}, false, err
	}
	s := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: agent.Name + "-secret", Namespace: agent.Namespace}}
	if _, err := controllerutil.CreateOrUpdate(ctx, r.Client, s, func() error {
		s.Labels = woodpeckerLabels(agent.Name)
		s.Data = map[string][]byte{woodpeckerAgentSecretKey: []byte(value)}
		return controllerutil.SetControllerReference(agent, s, r.Scheme)
	}); err != nil {
		return agentServer{}, false, fmt.Errorf("agent secret: %w", err)
	}
	return agentServer{
		address: wp.Status.GRPCAddress,
		secret: corev1.SecretKeySelector{
			LocalObjectReference: corev1.LocalObjectReference{Name: s.Name},
			Key:                  woodpeckerAgentSecretKey,
		},
		secretHash: shortHash([]byte(value)),
	}, true, nil
}

// pipelineNamespace is where the agents run steps' pods.
func pipelineNamespace(agent *hyperv1.WoodpeckerAgent) string {
	if p := agent.Spec.Pipelines; p != nil && p.Namespace != "" {
		return p.Namespace
	}
	return agent.Namespace
}

// woodpeckerPipelineRules are what an agent's Kubernetes backend needs in
// the pipeline namespace, as in Woodpecker's Helm chart.
func woodpeckerPipelineRules() []rbacv1.PolicyRule {
	return []rbacv1.PolicyRule{
		{APIGroups: []string{""}, Resources: []string{"pods"}, Verbs: []string{verbCreate, verbDelete, verbGet, verbList, "watch"}},
		{APIGroups: []string{""}, Resources: []string{"pods/log"}, Verbs: []string{verbGet}},
		{APIGroups: []string{""}, Resources: []string{"persistentvolumeclaims", "services", "secrets"}, Verbs: []string{verbCreate, verbDelete}},
	}
}

// agentOwner is the woodpeckerAgentOwnerLabel value of an agent's pipeline
// RBAC: a hash, since its namespace and name together can be longer than a
// label value may be.
func agentOwner(agent *hyperv1.WoodpeckerAgent) string {
	return shortHash([]byte(agent.Namespace + "/" + agent.Name))
}

// pipelineRBACName names the Role and RoleBinding in the pipeline
// namespace, which several namespaces' agents may share, so there the name
// carries a hash of the agent's namespace and name: joining them with a
// dash would let agent x in a-b and agent x-a in b share one.
func pipelineRBACName(agent *hyperv1.WoodpeckerAgent) string {
	if pipelineNamespace(agent) == agent.Namespace {
		return agent.Name + "-pipelines"
	}
	return agent.Name + "-" + agentOwner(agent) + "-pipelines"
}

func (r *WoodpeckerAgentReconciler) upsertAgent(ctx context.Context, agent *hyperv1.WoodpeckerAgent, srv agentServer) (replacing bool, err error) {
	sa := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: agent.Name, Namespace: agent.Namespace}}
	if _, err := controllerutil.CreateOrUpdate(ctx, r.Client, sa, func() error {
		sa.Labels = woodpeckerLabels(agent.Name)
		return controllerutil.SetControllerReference(agent, sa, r.Scheme)
	}); err != nil {
		return false, fmt.Errorf("service account: %w", err)
	}
	if err := r.upsertPipelineRBAC(ctx, agent); err != nil {
		return false, fmt.Errorf("pipeline RBAC: %w", err)
	}

	sts := woodpeckerAgentStatefulSet(agent, srv, r.OpenShift)
	if err := setTemplateHash(&sts.Spec.Template); err != nil {
		return false, err
	}
	existing := &appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Name: agent.Name, Namespace: agent.Namespace}}
	if err := r.Get(ctx, client.ObjectKeyFromObject(existing), existing); client.IgnoreNotFound(err) != nil {
		return false, fmt.Errorf("statefulset: %w", err)
	}
	if len(existing.Spec.VolumeClaimTemplates) > 0 || !existing.DeletionTimestamp.IsZero() {
		// Agents used to keep agent.conf on a volume, and claim templates
		// are immutable: replace the StatefulSet, whose retention policy
		// deletes the volumes. Its deletion requeues the agent.
		if existing.DeletionTimestamp.IsZero() {
			if err := r.Delete(ctx, existing); client.IgnoreNotFound(err) != nil {
				return false, fmt.Errorf("statefulset: %w", err)
			}
		}
		return true, nil
	}
	_, err = controllerutil.CreateOrUpdate(ctx, r.Client, existing, func() error {
		if existing.CreationTimestamp.IsZero() {
			// The selector and claim templates are immutable.
			existing.Spec = sts.Spec
		}
		existing.Labels = sts.Labels
		existing.Spec.Replicas = sts.Spec.Replicas
		if templateChanged(&existing.Spec.Template, &sts.Spec.Template) {
			existing.Spec.Template = sts.Spec.Template
		}
		return controllerutil.SetControllerReference(agent, existing, r.Scheme)
	})
	if err != nil {
		return false, fmt.Errorf("statefulset: %w", err)
	}
	return false, nil
}

// upsertPipelineRBAC grants the agents' ServiceAccount the pipeline Role.
// In another namespace they can't be owned, so they are labelled and
// removed by the finalizer.
func (r *WoodpeckerAgentReconciler) upsertPipelineRBAC(ctx context.Context, agent *hyperv1.WoodpeckerAgent) error {
	ns := pipelineNamespace(agent)
	name := pipelineRBACName(agent)
	label := func(obj client.Object) error {
		l := woodpeckerLabels(agent.Name)
		l[woodpeckerAgentOwnerLabel] = agentOwner(agent)
		obj.SetLabels(l)
		if ns == agent.Namespace {
			return controllerutil.SetControllerReference(agent, obj, r.Scheme)
		}
		return nil
	}
	role := &rbacv1.Role{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns}}
	if _, err := controllerutil.CreateOrUpdate(ctx, r.Client, role, func() error {
		role.Rules = woodpeckerPipelineRules()
		return label(role)
	}); err != nil {
		return err
	}
	rb := &rbacv1.RoleBinding{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns}}
	_, err := controllerutil.CreateOrUpdate(ctx, r.Client, rb, func() error {
		rb.Subjects = []rbacv1.Subject{{Kind: rbacv1.ServiceAccountKind, Name: agent.Name, Namespace: agent.Namespace}}
		if rb.CreationTimestamp.IsZero() {
			// The role reference is immutable.
			rb.RoleRef = rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "Role", Name: name}
		}
		return label(rb)
	})
	if err != nil {
		return err
	}
	// A pipeline namespace the spec moved away from keeps a Role and
	// RoleBinding the owner references don't reach.
	return r.deletePipelineRBAC(ctx, agent, ns)
}

// deletePipelineRBAC deletes the agent's pipeline Roles and RoleBindings
// outside keep ("" for all).
func (r *WoodpeckerAgentReconciler) deletePipelineRBAC(ctx context.Context, agent *hyperv1.WoodpeckerAgent, keep string) error {
	sel := client.MatchingLabels{woodpeckerAgentOwnerLabel: agentOwner(agent)}
	roles := &rbacv1.RoleList{}
	if err := r.List(ctx, roles, sel); err != nil {
		return err
	}
	for i := range roles.Items {
		if roles.Items[i].Namespace != keep {
			if err := client.IgnoreNotFound(r.Delete(ctx, &roles.Items[i])); err != nil {
				return err
			}
		}
	}
	rbs := &rbacv1.RoleBindingList{}
	if err := r.List(ctx, rbs, sel); err != nil {
		return err
	}
	for i := range rbs.Items {
		if rbs.Items[i].Namespace != keep {
			if err := client.IgnoreNotFound(r.Delete(ctx, &rbs.Items[i])); err != nil {
				return err
			}
		}
	}
	return nil
}

// agentLabels renders spec.labels as WOODPECKER_AGENT_LABELS, sorted so
// the template is stable.
func agentLabels(labels map[string]string) string {
	parts := make([]string, 0, len(labels))
	for _, k := range slices.Sorted(maps.Keys(labels)) {
		parts = append(parts, k+"="+labels[k])
	}
	return strings.Join(parts, ",")
}

// woodpeckerAgentStatefulSet renders the agents' StatefulSet.
func woodpeckerAgentStatefulSet(agent *hyperv1.WoodpeckerAgent, srv agentServer, openShift bool) *appsv1.StatefulSet {
	image := agent.Spec.Image
	if image == "" {
		image = defaultImage(woodpeckerAgentImage)
	}
	secretFile := woodpeckerSecretsDir + "/agent/" + woodpeckerAgentSecretKey
	// Step pods carry the agent and the agent pod that started them, so
	// the operator can find what an agent that is gone left behind.
	podLabels, _ := json.Marshal(map[string]string{
		woodpeckerAgentOwnerLabel: agentOwner(agent),
		woodpeckerAgentPodLabel:   "$(POD_UID)",
	})
	env := []corev1.EnvVar{
		{Name: "POD_UID", ValueFrom: &corev1.EnvVarSource{FieldRef: &corev1.ObjectFieldSelector{FieldPath: "metadata.uid"}}},
		{Name: "WOODPECKER_SERVER", Value: srv.address},
		{Name: "WOODPECKER_AGENT_SECRET_FILE", Value: secretFile},
		{Name: "WOODPECKER_BACKEND", Value: "kubernetes"},
		{Name: "WOODPECKER_BACKEND_K8S_NAMESPACE", Value: pipelineNamespace(agent)},
		{Name: "WOODPECKER_BACKEND_K8S_POD_LABELS", Value: string(podLabels)},
	}
	if srv.secure {
		env = append(env,
			corev1.EnvVar{Name: "WOODPECKER_GRPC_SECURE", Value: strconv.FormatBool(true)},
			corev1.EnvVar{Name: "WOODPECKER_GRPC_SKIP_VERIFY", Value: "false"})
	}
	if m := agent.Spec.MaxWorkflows; m != nil {
		env = append(env, corev1.EnvVar{Name: "WOODPECKER_MAX_WORKFLOWS", Value: strconv.Itoa(int(*m))})
	}
	if len(agent.Spec.Labels) > 0 {
		env = append(env, corev1.EnvVar{Name: "WOODPECKER_AGENT_LABELS", Value: agentLabels(agent.Spec.Labels)})
	}
	if p := agent.Spec.Pipelines; p != nil {
		if p.StorageClassName != "" {
			env = append(env, corev1.EnvVar{Name: "WOODPECKER_BACKEND_K8S_STORAGE_CLASS", Value: p.StorageClassName})
		}
		if p.VolumeSize != nil {
			env = append(env, corev1.EnvVar{Name: "WOODPECKER_BACKEND_K8S_VOLUME_SIZE", Value: p.VolumeSize.String()})
		}
		if p.ReadWriteMany != nil {
			env = append(env, corev1.EnvVar{Name: "WOODPECKER_BACKEND_K8S_STORAGE_RWX", Value: strconv.FormatBool(*p.ReadWriteMany)})
		}
	}
	ping := &corev1.Probe{ProbeHandler: corev1.ProbeHandler{Exec: &corev1.ExecAction{
		Command: []string{"/bin/woodpecker-agent", "ping"}}}, PeriodSeconds: 10}
	c := corev1.Container{
		Name:  "agent",
		Image: image,
		// Stateless: no agent.conf, so an agent registered with the shared
		// secret removes itself from the server when it exits cleanly
		// instead of staying listed offline. An agent token finds its
		// record by the token. WOODPECKER_AGENT_CONFIG_FILE can't be set
		// empty: the agent ignores an empty variable.
		Args: []string{"--agent-config="},
		Env:  env,
		VolumeMounts: []corev1.VolumeMount{
			{Name: "agent-secret", MountPath: woodpeckerSecretsDir + "/agent", ReadOnly: true},
		},
		LivenessProbe: ping,
	}
	if agent.Spec.Resources != nil {
		c.Resources = *agent.Spec.Resources.DeepCopy()
	}
	pod := corev1.PodSpec{
		ServiceAccountName: agent.Name,
		Containers:         []corev1.Container{c},
		Volumes: []corev1.Volume{{Name: "agent-secret", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
			SecretName: srv.secret.Name,
			Items:      []corev1.KeyToPath{{Key: srv.secret.Key, Path: woodpeckerAgentSecretKey}},
		}}}},
	}
	applyRestricted(&pod, openShift)
	l := woodpeckerLabels(agent.Name)
	tmpl := corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{
		Labels:      maps.Clone(l),
		Annotations: map[string]string{woodpeckerAgentSecretHash: srv.secretHash},
	}, Spec: pod}
	if srv.ca != nil {
		applyRunnerCA(runnerTarget{
			ca: &corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
				SecretName: srv.ca.Name, Items: []corev1.KeyToPath{{Key: srv.ca.Key, Path: runnerCAKey}}}},
			caHash: srv.caHash,
		}, &tmpl)
	}
	replicas := int32(1)
	if agent.Spec.Replicas != nil {
		replicas = *agent.Spec.Replicas
	}
	return &appsv1.StatefulSet{
		ObjectMeta: metav1.ObjectMeta{Name: agent.Name, Namespace: agent.Namespace, Labels: l},
		Spec: appsv1.StatefulSetSpec{
			Replicas: &replicas,
			Selector: &metav1.LabelSelector{MatchLabels: l},
			Template: tmpl,
		},
	}
}

// finalizeAgent removes the pipeline Role and RoleBinding, which owner
// references don't reach in another namespace, and whatever the agents
// left in it.
func (r *WoodpeckerAgentReconciler) finalizeAgent(ctx context.Context, agent *hyperv1.WoodpeckerAgent) error {
	if !controllerutil.ContainsFinalizer(agent, woodpeckerAgentFinalizer) {
		return nil
	}
	if err := r.collectLeftovers(ctx, agent); err != nil {
		return err
	}
	if err := r.deletePipelineRBAC(ctx, agent, ""); err != nil {
		return err
	}
	controllerutil.RemoveFinalizer(agent, woodpeckerAgentFinalizer)
	return r.Update(ctx, agent)
}

// agentSecretRefs lists the Secrets spec.server reads its token and CA
// from.
func agentSecretRefs(obj client.Object) []string {
	agent, ok := obj.(*hyperv1.WoodpeckerAgent)
	if !ok || agent.Spec.Server == nil {
		return nil
	}
	return secretNames(&agent.Spec.Server.TokenSecretRef, agent.Spec.Server.CASecretRef)
}

// SetupWithManager sets up the controller with the Manager.
func (r *WoodpeckerAgentReconciler) SetupWithManager(mgr ctrl.Manager) error {
	b := ctrl.NewControllerManagedBy(mgr).
		For(&hyperv1.WoodpeckerAgent{}).
		Owns(&appsv1.StatefulSet{}).
		Owns(&corev1.ServiceAccount{}).
		Owns(&corev1.Secret{}).
		Owns(&rbacv1.Role{}).
		Owns(&rbacv1.RoleBinding{}).
		Watches(&hyperv1.Woodpecker{}, agentsForWoodpecker(mgr.GetClient()), readinessChanged)
	b, err := watchSecretRefs(mgr, b, &hyperv1.WoodpeckerAgent{}, &hyperv1.WoodpeckerAgentList{}, agentSecretRefs)
	if err != nil {
		return err
	}
	return b.Complete(r)
}
