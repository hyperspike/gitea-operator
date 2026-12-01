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
	"slices"
	"sort"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"

	hyperv1 "hyperspike.io/gitea-operator/api/v1"
)

// managedAnnotationsKey records which annotations on the SSH Service came
// from spec.sshService.annotations, so ones removed from the spec can be
// removed from the Service without touching annotations other controllers
// (e.g. a cloud load balancer controller) add.
const managedAnnotationsKey = "hyperspike.io/managed-annotations"

// sshDomain is the hostname Gitea advertises in SSH clone URLs.
func sshDomain(gitea *hyperv1.Gitea, fallback string) string {
	if gitea.Spec.SSHHostname != "" {
		return gitea.Spec.SSHHostname
	}
	return fallback
}

// giteaServicePorts are the ports of the in-cluster Gitea Service.
func giteaServicePorts(gitea *hyperv1.Gitea) []corev1.ServicePort {
	http := corev1.ServicePort{Name: "http", Port: 80, TargetPort: intstr.FromString("http")}
	if gitea.Spec.TLS {
		http.Port = 443
	}
	return []corev1.ServicePort{
		http,
		{Name: "ssh", Port: 22, TargetPort: intstr.FromString("ssh")},
	}
}

// portsMatch compares the fields the operator sets, ignoring values the API
// server fills in (protocol, node ports).
func portsMatch(have, want []corev1.ServicePort) bool {
	if len(have) != len(want) {
		return false
	}
	for i := range want {
		if have[i].Name != want[i].Name || have[i].Port != want[i].Port || have[i].TargetPort != want[i].TargetPort {
			return false
		}
	}
	return true
}

func (r *GiteaReconciler) upsertGiteaSvc(ctx context.Context, gitea *hyperv1.Gitea) error {
	logger := log.FromContext(ctx)
	want := giteaServicePorts(gitea)

	svc := &corev1.Service{}
	err := r.Get(ctx, types.NamespacedName{Name: gitea.Name, Namespace: gitea.Namespace}, svc)
	if apierrors.IsNotFound(err) {
		svc = &corev1.Service{
			ObjectMeta: metav1.ObjectMeta{
				Name:      gitea.Name,
				Namespace: gitea.Namespace,
				Labels:    labels(gitea.Name),
			},
			Spec: corev1.ServiceSpec{
				Type:     corev1.ServiceTypeClusterIP,
				Selector: labels(gitea.Name),
				Ports:    want,
			},
		}
		if err := controllerutil.SetControllerReference(gitea, svc, r.Scheme); err != nil {
			return err
		}
		r.Recorder.Eventf(gitea, nil, corev1.EventTypeNormal, "Creating",
			"ServiceCreate", "Service %s is being created", gitea.Name)
		if err := r.Create(ctx, svc); err != nil {
			logger.Error(err, "failed to create service")
			return err
		}
		logger.Info("created gitea service", "ServiceName", gitea.Name)
		return nil
	}
	if err != nil {
		return err
	}
	// Services created before SSH was exposed only have the http port.
	if portsMatch(svc.Spec.Ports, want) {
		return nil
	}
	svc.Spec.Ports = want
	if err := r.Update(ctx, svc); err != nil {
		return err
	}
	r.Recorder.Eventf(gitea, nil, corev1.EventTypeNormal, "Updated",
		"ServiceUpdate", "Service %s ports updated", gitea.Name)
	return nil
}

func sshServiceName(gitea *hyperv1.Gitea) string {
	return gitea.Name + "-ssh"
}

// upsertSSHService creates, updates or removes the LoadBalancer Service that
// exposes SSH outside the cluster, according to spec.externalSSH.
func (r *GiteaReconciler) upsertSSHService(ctx context.Context, gitea *hyperv1.Gitea) error {
	svc := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: sshServiceName(gitea), Namespace: gitea.Namespace}}

	if !gitea.Spec.ExternalSSH {
		err := r.Get(ctx, types.NamespacedName{Name: svc.Name, Namespace: svc.Namespace}, svc)
		if apierrors.IsNotFound(err) {
			return nil
		}
		if err != nil {
			return err
		}
		// Never delete a Service with this name that the operator didn't create.
		if !metav1.IsControlledBy(svc, gitea) {
			return nil
		}
		if err := r.Delete(ctx, svc); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
		r.Recorder.Eventf(gitea, nil, corev1.EventTypeNormal, "Deleted",
			"SSHServiceDelete", "Service %s deleted, externalSSH is disabled", svc.Name)
		return nil
	}

	op, err := controllerutil.CreateOrUpdate(ctx, r.Client, svc, func() error {
		mutateSSHService(gitea, svc)
		return controllerutil.SetControllerReference(gitea, svc, r.Scheme)
	})
	if err != nil {
		return err
	}
	if op != controllerutil.OperationResultNone {
		r.Recorder.Eventf(gitea, nil, corev1.EventTypeNormal, string(op),
			"SSHServiceUpsert", "Service %s %s", svc.Name, op)
	}
	return nil
}

// mutateSSHService brings svc in line with spec.sshService. svc may be a new
// object or the live Service.
func mutateSSHService(gitea *hyperv1.Gitea, svc *corev1.Service) {
	spec := gitea.Spec.SSHService
	if spec == nil {
		spec = &hyperv1.SSHServiceSpec{}
	}

	if svc.Labels == nil {
		svc.Labels = map[string]string{}
	}
	for k, v := range labels(gitea.Name) {
		svc.Labels[k] = v
	}
	applyManagedAnnotations(svc, spec.Annotations)

	svc.Spec.Type = corev1.ServiceTypeLoadBalancer
	svc.Spec.Selector = labels(gitea.Name)

	port := corev1.ServicePort{Name: "ssh", Port: 22, TargetPort: intstr.FromString("ssh"), Protocol: corev1.ProtocolTCP}
	// Keep the allocated node port so updates don't churn it.
	for _, p := range svc.Spec.Ports {
		if p.Name == port.Name {
			port.NodePort = p.NodePort
		}
	}
	svc.Spec.Ports = []corev1.ServicePort{port}

	//nolint:staticcheck // deprecated upstream, but still how many load balancers take a requested IP
	svc.Spec.LoadBalancerIP = spec.LoadBalancerIP
	svc.Spec.LoadBalancerSourceRanges = spec.LoadBalancerSourceRanges
	svc.Spec.ExternalTrafficPolicy = spec.ExternalTrafficPolicy
	if svc.Spec.ExternalTrafficPolicy == "" {
		svc.Spec.ExternalTrafficPolicy = corev1.ServiceExternalTrafficPolicyCluster
	}
	// loadBalancerClass is immutable once the Service exists.
	if svc.CreationTimestamp.IsZero() {
		svc.Spec.LoadBalancerClass = spec.LoadBalancerClass
	}
}

// applyManagedAnnotations sets want on svc, and removes annotations a
// previous spec set that are no longer wanted.
func applyManagedAnnotations(svc *corev1.Service, want map[string]string) {
	if svc.Annotations == nil {
		svc.Annotations = map[string]string{}
	}
	if prev, ok := svc.Annotations[managedAnnotationsKey]; ok && prev != "" {
		for _, k := range strings.Split(prev, ",") {
			if _, keep := want[k]; !keep {
				delete(svc.Annotations, k)
			}
		}
	}
	keys := make([]string, 0, len(want))
	for k, v := range want {
		svc.Annotations[k] = v
		keys = append(keys, k)
	}
	if len(keys) == 0 {
		delete(svc.Annotations, managedAnnotationsKey)
		return
	}
	sort.Strings(keys)
	svc.Annotations[managedAnnotationsKey] = strings.Join(keys, ",")
}

// applyScheduling copies the scheduling settings from the Gitea spec onto a
// pod spec.
func applyScheduling(gitea *hyperv1.Gitea, pod *corev1.PodSpec) {
	pod.NodeSelector = gitea.Spec.NodeSelector
	pod.Tolerations = gitea.Spec.Tolerations
	pod.Affinity = gitea.Spec.Affinity
}

// schedulingMatches compares scheduling settings, treating nil and empty as
// equal since the API server drops empty values.
func schedulingMatches(gitea *hyperv1.Gitea, pod *corev1.PodSpec) bool {
	if len(gitea.Spec.NodeSelector) != 0 || len(pod.NodeSelector) != 0 {
		if !equality.Semantic.DeepEqual(gitea.Spec.NodeSelector, pod.NodeSelector) {
			return false
		}
	}
	if len(gitea.Spec.Tolerations) != 0 || len(pod.Tolerations) != 0 {
		if !slices.EqualFunc(gitea.Spec.Tolerations, pod.Tolerations, func(a, b corev1.Toleration) bool {
			return equality.Semantic.DeepEqual(a, b)
		}) {
			return false
		}
	}
	return equality.Semantic.DeepEqual(gitea.Spec.Affinity, pod.Affinity)
}

// syncScheduling updates the scheduling settings of an existing Gitea
// StatefulSet. Changing them rolls the Gitea pod. With a node-local volume,
// moving the pod to a node that can't reach its volume leaves it Pending.
func (r *GiteaReconciler) syncScheduling(ctx context.Context, gitea *hyperv1.Gitea, sts *appsv1.StatefulSet) error {
	if schedulingMatches(gitea, &sts.Spec.Template.Spec) {
		return nil
	}
	applyScheduling(gitea, &sts.Spec.Template.Spec)
	if err := r.Update(ctx, sts); err != nil {
		return err
	}
	r.Recorder.Eventf(gitea, nil, corev1.EventTypeNormal, "Updated",
		"StatefulSetUpdate", "StatefulSet %s scheduling updated", sts.Name)
	return nil
}
