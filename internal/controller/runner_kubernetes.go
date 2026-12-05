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

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	hyperv1 "hyperspike.io/forge-operator/api/v1"
)

// The Runner's job pods' Role grants these, which the operator must hold to
// grant.
// +kubebuilder:rbac:groups="",resources=pods/exec,verbs=create;get

// runnerDataDir is where runner pods keep their registration and caches.
const runnerDataDir = "/data"

func kubernetesBackend(runner *hyperv1.Runner) bool {
	return runner.Spec.Backend == hyperv1.RunnerBackendKubernetes
}

// runnerJobsName names the Role and RoleBinding that let a Runner's
// runners start job pods.
func runnerJobsName(runner *hyperv1.Runner) string {
	return runner.Name + "-jobs"
}

// runnerJobRules are what gitea-runner's Kubernetes backend needs in the
// namespace it runs jobs in: job pods, exec into them to run steps, their
// logs, and the Secrets it passes to them.
func runnerJobRules() []rbacv1.PolicyRule {
	return []rbacv1.PolicyRule{
		{APIGroups: []string{""}, Resources: []string{"pods"}, Verbs: []string{verbCreate, verbGet, verbList, verbDelete}},
		{APIGroups: []string{""}, Resources: []string{"pods/exec"}, Verbs: []string{verbCreate, verbGet}},
		{APIGroups: []string{""}, Resources: []string{"pods/log"}, Verbs: []string{verbGet}},
		{APIGroups: []string{""}, Resources: []string{"secrets"}, Verbs: []string{verbCreate, verbDelete}},
	}
}

// upsertRunnerJobRBAC grants the runners' ServiceAccount the job pod Role
// in the Runner's namespace, which is where the backend runs jobs, or
// removes it with the Docker backend.
func (r *RunnerReconciler) upsertRunnerJobRBAC(ctx context.Context, runner *hyperv1.Runner) error {
	meta := metav1.ObjectMeta{Name: runnerJobsName(runner), Namespace: runner.Namespace}
	role := &rbacv1.Role{ObjectMeta: meta}
	binding := &rbacv1.RoleBinding{ObjectMeta: meta}
	if !kubernetesBackend(runner) {
		if err := r.pruneRunnerObject(ctx, runner, binding); err != nil {
			return err
		}
		return r.pruneRunnerObject(ctx, runner, role)
	}
	if _, err := controllerutil.CreateOrUpdate(ctx, r.Client, role, func() error {
		role.Labels = labels(runner.Name)
		role.Rules = runnerJobRules()
		return controllerutil.SetControllerReference(runner, role, r.Scheme)
	}); err != nil {
		return fmt.Errorf("job pod Role: %w", err)
	}
	if _, err := controllerutil.CreateOrUpdate(ctx, r.Client, binding, func() error {
		binding.Labels = labels(runner.Name)
		binding.RoleRef = rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "Role", Name: role.Name}
		binding.Subjects = []rbacv1.Subject{{Kind: rbacv1.ServiceAccountKind, Name: runner.Name, Namespace: runner.Namespace}}
		return controllerutil.SetControllerReference(runner, binding, r.Scheme)
	}); err != nil {
		return fmt.Errorf("job pod RoleBinding: %w", err)
	}
	return nil
}

// kubernetesRunnerPod runs gitea-runner alone, unprivileged, as UID 1000:
// it starts each job as a pod through the API server instead of in a
// Docker daemon, with its ServiceAccount's token.
func kubernetesRunnerPod(common []corev1.EnvVar) corev1.PodSpec {
	pod := corev1.PodSpec{
		AutomountServiceAccountToken: new(true),
		Volumes: []corev1.Volume{
			{Name: "tmp", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
		},
		Containers: []corev1.Container{
			{
				// The image's entrypoint, tini and run.sh, execs
				// gitea-runner, so it gets the kubelet's SIGTERM.
				Name:  "runner",
				Image: defaultImage(runnerImage),
				// gitea-runner keeps its cache and the actions it fetches
				// under $HOME; the root filesystem is read-only.
				Env: append([]corev1.EnvVar{{Name: "HOME", Value: runnerDataDir}}, common...),
				VolumeMounts: []corev1.VolumeMount{
					{Name: dataVolume, MountPath: runnerDataDir},
					{Name: "tmp", MountPath: "/tmp"},
				},
			},
		},
	}
	applyRestricted(&pod, false)
	return pod
}
