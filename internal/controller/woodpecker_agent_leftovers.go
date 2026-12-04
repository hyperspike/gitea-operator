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

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	hyperv1 "hyperspike.io/gitea-operator/api/v1"
)

// Names and labels Woodpecker's Kubernetes backend gives what it creates
// for a workflow (pipeline/backend/kubernetes in Woodpecker 3.x).
const (
	woodpeckerTaskUUIDLabel       = "woodpecker-ci.org/task-uuid"
	woodpeckerServiceLabel        = "service"
	woodpeckerHeadlessServiceName = "wp-hsvc-"
	woodpeckerStepSecretSuffix    = "-step-secret" // #nosec G101 -- a name suffix, not a credential
	// woodpeckerWorkflowVolumeSuffix ends the workflow volume's name,
	// wp-<ulid>-<workflow ID>-default: the server compiles the workflow
	// with the prefix wp_<ulid>_<workflow ID> and the backend makes the
	// volume's name a DNS name.
	woodpeckerWorkflowVolumeSuffix = "-default"
	// ulidLength is the length of a ULID in Crockford base 32.
	ulidLength = 26
)

// stepsInUse is what step pods of live agents use, which leftovers of the
// same workflow must not take with them.
type stepsInUse struct {
	tasks  map[string]bool
	claims map[string]bool
}

// collectLeftovers deletes what agents that are gone left in the pipeline
// namespace. An agent removes a workflow's step pods, volume and Services
// when the workflow ends, but not when it is killed, and on SIGTERM it has
// only a few seconds to. The server hands the workflow to another agent
// once its lease expires, and that agent starts it again under the same
// names (the workflow ID is the task UUID, and the step and volume names
// were fixed when the server compiled it), so until the leftovers go the
// retry fails on names already taken.
//
// Step pods carry the UID of the agent pod that started them; those whose
// agent pod no longer exists are left over, with the workflow volume they
// mount, the Secrets the backend named after them, and their Services. When the
// WoodpeckerAgent is being deleted, everything its agents started goes.
func (r *WoodpeckerAgentReconciler) collectLeftovers(ctx context.Context, agent *hyperv1.WoodpeckerAgent) error {
	ns := pipelineNamespace(agent)
	steps := &corev1.PodList{}
	if err := r.List(ctx, steps, client.InNamespace(ns),
		client.MatchingLabels{woodpeckerAgentOwnerLabel: agentOwner(agent)}); err != nil {
		return fmt.Errorf("step pods: %w", err)
	}
	if len(steps.Items) == 0 {
		return nil
	}
	live := map[types.UID]bool{}
	if agent.DeletionTimestamp.IsZero() {
		agents := &corev1.PodList{}
		if err := r.List(ctx, agents, client.InNamespace(agent.Namespace),
			client.MatchingLabels(woodpeckerLabels(agent.Name))); err != nil {
			return fmt.Errorf("agent pods: %w", err)
		}
		for i := range agents.Items {
			live[agents.Items[i].UID] = true
		}
	}

	// A workflow's headless Service and volume are shared by its step
	// pods, which a retry on a live agent reuses by name: they go only
	// when no step pod of a live agent uses them.
	inUse := stepsInUse{tasks: map[string]bool{}, claims: map[string]bool{}}
	var stale []*corev1.Pod
	for i := range steps.Items {
		p := &steps.Items[i]
		if live[types.UID(p.Labels[woodpeckerAgentPodLabel])] {
			inUse.tasks[p.Labels[woodpeckerTaskUUIDLabel]] = true
			for _, v := range p.Spec.Volumes {
				if v.PersistentVolumeClaim != nil {
					inUse.claims[v.PersistentVolumeClaim.ClaimName] = true
				}
			}
			continue
		}
		stale = append(stale, p)
	}

	for _, p := range stale {
		for _, obj := range stepLeftovers(p, inUse) {
			if err := client.IgnoreNotFound(r.Delete(ctx, obj)); err != nil {
				return fmt.Errorf("delete %T %s/%s: %w", obj, obj.GetNamespace(), obj.GetName(), err)
			}
		}
	}
	return nil
}

// stepLeftovers lists a left-over step pod and what Woodpecker created for
// it: the workflow volume, its step and registry Secrets (named after the
// pod; other Secrets a step mounts aren't Woodpecker's), the Service of a
// service step, and the workflow's headless Service. The workflow volume
// and headless Service stay while inUse holds them. Other volumes a step
// mounts, from the server's WOODPECKER_VOLUME or a trusted repository's
// volumes, are users' own claims and stay.
func stepLeftovers(p *corev1.Pod, inUse stepsInUse) []client.Object {
	meta := func(name string) metav1.ObjectMeta {
		return metav1.ObjectMeta{Name: name, Namespace: p.Namespace}
	}
	task := p.Labels[woodpeckerTaskUUIDLabel]
	objs := []client.Object{&corev1.Pod{ObjectMeta: meta(p.Name)}}
	for _, v := range p.Spec.Volumes {
		if v.PersistentVolumeClaim == nil {
			continue
		}
		claim := v.PersistentVolumeClaim.ClaimName
		if isWorkflowVolume(claim, task) && !inUse.claims[claim] {
			objs = append(objs, &corev1.PersistentVolumeClaim{ObjectMeta: meta(claim)})
		}
	}
	for _, name := range []string{p.Name, p.Name + woodpeckerStepSecretSuffix} {
		if podReferencesSecret(p, name) {
			objs = append(objs, &corev1.Secret{ObjectMeta: meta(name)})
		}
	}
	if svc := p.Labels[woodpeckerServiceLabel]; svc != "" {
		objs = append(objs, &corev1.Service{ObjectMeta: meta(svc)})
	}
	if task != "" && !inUse.tasks[task] {
		objs = append(objs, &corev1.Service{ObjectMeta: meta(woodpeckerHeadlessServiceName + strings.ToLower(task))})
	}
	return objs
}

// isWorkflowVolume reports whether claim is the volume Woodpecker made for
// task's workflow, wp-<ulid>-<task>-default, rather than a claim of the
// user's that a step mounts.
func isWorkflowVolume(claim, task string) bool {
	if task == "" {
		return false
	}
	ulid, ok := strings.CutPrefix(claim, "wp-")
	if !ok {
		return false
	}
	ulid, ok = strings.CutSuffix(ulid, "-"+strings.ToLower(task)+woodpeckerWorkflowVolumeSuffix)
	if !ok || len(ulid) != ulidLength {
		return false
	}
	for _, c := range ulid {
		if (c < '0' || c > '9') && (c < 'a' || c > 'z') {
			return false
		}
	}
	return true
}

// podReferencesSecret reports whether p pulls its image with, or reads
// environment or files from, the Secret name.
func podReferencesSecret(p *corev1.Pod, name string) bool {
	for _, s := range p.Spec.ImagePullSecrets {
		if s.Name == name {
			return true
		}
	}
	for _, v := range p.Spec.Volumes {
		if v.Secret != nil && v.Secret.SecretName == name {
			return true
		}
	}
	for _, c := range append(p.Spec.InitContainers, p.Spec.Containers...) {
		for _, e := range c.EnvFrom {
			if e.SecretRef != nil && e.SecretRef.Name == name {
				return true
			}
		}
		for _, e := range c.Env {
			if e.ValueFrom != nil && e.ValueFrom.SecretKeyRef != nil && e.ValueFrom.SecretKeyRef.Name == name {
				return true
			}
		}
	}
	return false
}
