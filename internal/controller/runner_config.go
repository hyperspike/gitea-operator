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
	"crypto/sha256"
	"encoding/hex"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/yaml"

	hyperv1 "hyperspike.io/gitea-operator/api/v1"
)

const (
	runnerConfigKey  = "config.yaml"
	runnerConfigDir  = "/config"
	runnerConfigVol  = "runner-config"
	runnerConfigHash = "hyperspike.io/runner-config-hash"
)

func runnerConfigName(runner *hyperv1.Runner) string {
	return runner.Name + "-config"
}

// actRunnerConfig is the part of act_runner's config.yaml the operator
// writes. act_runner fills in defaults for whatever is left out.
type actRunnerConfig struct {
	Runner    actRunnerSection     `json:"runner"`
	Cache     *actRunnerCache      `json:"cache,omitempty"`
	Container *actRunnerContainers `json:"container,omitempty"`
}

type actRunnerSection struct {
	Capacity *int32 `json:"capacity,omitempty"`
	Timeout  string `json:"timeout,omitempty"`
	// Labels in config.yaml take precedence over the ones registered in
	// .runner, and act_runner declares them to the forge each time it
	// starts, so a change needs no new registration.
	Labels []string `json:"labels,omitempty"`
}

type actRunnerCache struct {
	Enabled *bool  `json:"enabled,omitempty"`
	Dir     string `json:"dir,omitempty"`
	Host    string `json:"host,omitempty"`
	Port    *int32 `json:"port,omitempty"`
}

type actRunnerContainers struct {
	Network string `json:"network,omitempty"`
}

// runnerConfigYAML renders act_runner's config.yaml from spec.labels and
// spec.config. ok is false when neither is set: the runner then runs
// without a config file, on act_runner's defaults, as before they existed.
func runnerConfigYAML(runner *hyperv1.Runner) (string, bool, error) {
	cfg := runner.Spec.Config
	if len(runner.Spec.Labels) == 0 && cfg == nil {
		return "", false, nil
	}
	out := actRunnerConfig{Runner: actRunnerSection{Labels: runner.Spec.Labels}}
	if cfg != nil {
		out.Runner.Capacity = cfg.Capacity
		if cfg.TimeoutMinutes != nil {
			out.Runner.Timeout = (time.Duration(*cfg.TimeoutMinutes) * time.Minute).String()
		}
		if c := cfg.Cache; c != nil {
			out.Cache = &actRunnerCache{Enabled: c.Enabled, Dir: c.Dir, Host: c.Host, Port: c.Port}
		}
		if cfg.Network != "" {
			out.Container = &actRunnerContainers{Network: cfg.Network}
		}
	}
	b, err := yaml.Marshal(out)
	if err != nil {
		return "", false, err
	}
	return string(b), true, nil
}

// applyRunnerConfig mounts config.yaml into the runner container, points
// act_runner at it, and stamps its hash on the pod template so a change
// rolls the pods.
func applyRunnerConfig(runner *hyperv1.Runner, tmpl *corev1.PodTemplateSpec) error {
	cfg, ok, err := runnerConfigYAML(runner)
	if err != nil || !ok {
		return err
	}
	sum := sha256.Sum256([]byte(cfg))
	if tmpl.Annotations == nil {
		tmpl.Annotations = map[string]string{}
	}
	tmpl.Annotations[runnerConfigHash] = hex.EncodeToString(sum[:8])
	pod := &tmpl.Spec
	pod.Volumes = append(pod.Volumes, corev1.Volume{
		Name: runnerConfigVol,
		VolumeSource: corev1.VolumeSource{
			ConfigMap: &corev1.ConfigMapVolumeSource{
				LocalObjectReference: corev1.LocalObjectReference{Name: runnerConfigName(runner)},
			},
		},
	})
	c := &pod.Containers[0]
	c.VolumeMounts = append(c.VolumeMounts, corev1.VolumeMount{Name: runnerConfigVol, MountPath: runnerConfigDir, ReadOnly: true})
	// The images' run.sh passes CONFIG_FILE to both register and daemon.
	c.Env = append(c.Env, corev1.EnvVar{Name: "CONFIG_FILE", Value: runnerConfigDir + "/" + runnerConfigKey})
	return nil
}

// upsertRunnerConfig writes the ConfigMap holding config.yaml when the spec
// sets labels or config. It runs before the StatefulSet is updated, so the
// pods never mount a ConfigMap that doesn't exist yet; pruneRunnerConfig
// removes it afterwards.
func (r *RunnerReconciler) upsertRunnerConfig(ctx context.Context, runner *hyperv1.Runner) error {
	cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: runnerConfigName(runner), Namespace: runner.Namespace}}
	cfg, ok, err := runnerConfigYAML(runner)
	if err != nil || !ok {
		return err
	}
	_, err = controllerutil.CreateOrUpdate(ctx, r.Client, cm, func() error {
		cm.Labels = labels(runner.Name)
		cm.Data = map[string]string{runnerConfigKey: cfg}
		return controllerutil.SetControllerReference(runner, cm, r.Scheme)
	})
	return err
}

// pruneRunnerConfig removes the config.yaml ConfigMap once the spec sets no
// labels or config and every runner pod has rolled to a template without
// it. The StatefulSet is owned, so its rollout finishing requeues the
// Runner.
func (r *RunnerReconciler) pruneRunnerConfig(ctx context.Context, runner *hyperv1.Runner) error {
	if _, ok, err := runnerConfigYAML(runner); err != nil || ok {
		return err
	}
	return r.pruneRunnerObject(ctx, runner, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{
		Name: runnerConfigName(runner), Namespace: runner.Namespace}})
}

// runnerRolledOut reports whether every pod of the Runner's StatefulSet runs
// its current template; true when there is no StatefulSet.
func (r *RunnerReconciler) runnerRolledOut(ctx context.Context, runner *hyperv1.Runner) (bool, error) {
	sts := &appsv1.StatefulSet{}
	if err := r.Get(ctx, client.ObjectKey{Name: runner.Name, Namespace: runner.Namespace}, sts); err != nil {
		return errors.IsNotFound(err), client.IgnoreNotFound(err)
	}
	return statefulSetRolledOut(sts), nil
}

// statefulSetRolledOut reports whether every pod of sts runs its current
// template.
func statefulSetRolledOut(sts *appsv1.StatefulSet) bool {
	st := sts.Status
	replicas := int32(1)
	if sts.Spec.Replicas != nil {
		replicas = *sts.Spec.Replicas
	}
	return st.ObservedGeneration >= sts.Generation &&
		st.UpdateRevision != "" && st.CurrentRevision == st.UpdateRevision &&
		st.UpdatedReplicas >= replicas
}

// applyRunnerResources sets spec.resources on the runner container and
// spec.daemonResources on the Docker daemon sidecar, when there is one.
func applyRunnerResources(runner *hyperv1.Runner, pod *corev1.PodSpec) {
	for i := range pod.Containers {
		c := &pod.Containers[i]
		switch {
		case c.Name == "runner" && runner.Spec.Resources != nil:
			c.Resources = *runner.Spec.Resources.DeepCopy()
		case c.Name == "daemon" && runner.Spec.DaemonResources != nil:
			c.Resources = *runner.Spec.DaemonResources.DeepCopy()
		}
	}
}
