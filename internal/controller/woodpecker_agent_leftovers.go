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
)

// collectLeftovers deletes what agents that are gone left in the pipeline
// namespace. An agent removes a workflow's step pods, volume and Services
// when the workflow ends, but not when it is killed, and on SIGTERM it has
// only a few seconds to. The server hands the workflow to another agent
// once its lease expires, which starts it again under new names.
//
// Step pods carry the UID of the agent pod that started them; those whose
// agent pod no longer exists are left over, with the volumes they mount,
// the Secrets the backend named after them, and their Services. When the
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

	// A workflow's headless Service is shared by its step pods; it goes
	// only when none of them belongs to a live agent.
	tasksInUse := map[string]bool{}
	var stale []*corev1.Pod
	for i := range steps.Items {
		p := &steps.Items[i]
		if live[types.UID(p.Labels[woodpeckerAgentPodLabel])] {
			tasksInUse[p.Labels[woodpeckerTaskUUIDLabel]] = true
			continue
		}
		stale = append(stale, p)
	}

	for _, p := range stale {
		for _, obj := range stepLeftovers(p, tasksInUse) {
			if err := client.IgnoreNotFound(r.Delete(ctx, obj)); err != nil {
				return fmt.Errorf("delete %T %s/%s: %w", obj, obj.GetNamespace(), obj.GetName(), err)
			}
		}
	}
	return nil
}

// stepLeftovers lists a left-over step pod and what Woodpecker created for
// it: the volumes it mounts, its step and registry Secrets (named after the
// pod; other Secrets a step mounts aren't Woodpecker's), the Service of a
// service step, and the workflow's headless Service unless tasksInUse
// holds its task.
func stepLeftovers(p *corev1.Pod, tasksInUse map[string]bool) []client.Object {
	meta := func(name string) metav1.ObjectMeta {
		return metav1.ObjectMeta{Name: name, Namespace: p.Namespace}
	}
	objs := []client.Object{&corev1.Pod{ObjectMeta: meta(p.Name)}}
	for _, v := range p.Spec.Volumes {
		if v.PersistentVolumeClaim != nil {
			objs = append(objs, &corev1.PersistentVolumeClaim{ObjectMeta: meta(v.PersistentVolumeClaim.ClaimName)})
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
	if task := p.Labels[woodpeckerTaskUUIDLabel]; task != "" && !tasksInUse[task] {
		objs = append(objs, &corev1.Service{ObjectMeta: meta(woodpeckerHeadlessServiceName + strings.ToLower(task))})
	}
	return objs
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
