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

package v1

import (
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// RunnerSpec defines the desired state of Runner
// +kubebuilder:validation:XValidation:rule="!has(self.userNamespaces) || !self.userNamespaces || self.rootless",message="userNamespaces requires rootless"
type RunnerSpec struct {
	// replicas is the number of runners. Defaults to 1.
	// +kubebuilder:default:=1
	// +kubebuilder:validation:Minimum=0
	// +optional
	Replicas *int32 `json:"replicas,omitempty"`

	// rootless runs the Docker daemon as UID 1000 inside a user namespace
	// (the act_runner "dind-rootless" image) instead of as root in a separate
	// privileged sidecar, so a job that escapes its container lands as an
	// unprivileged user. On its own the pod is still privileged, which
	// rootless Docker needs to set up its namespaces; see userNamespaces.
	// +kubebuilder:default:=false
	// +optional
	Rootless bool `json:"rootless"`

	// userNamespaces runs the runner pod in its own user namespace
	// (hostUsers: false) and drops privileged mode: the pod gets an unmasked
	// /proc, unconfined seccomp and AppArmor profiles, the SETUID and SETGID
	// capabilities, and /dev/net/tun from the node. Requires rootless, and
	// nodes that support user namespaces (Kubernetes 1.33+, a Linux 6.3+
	// kernel and containerd 2.0+ or CRI-O 1.25+).
	// +optional
	UserNamespaces bool `json:"userNamespaces,omitempty"`

	// storage sets the size of each runner's volume.
	// +optional
	Storage *RunnerStorageSpec `json:"storage,omitempty"`

	// org to register the runners in.
	// +optional
	Org *OrgRef `json:"org,omitempty"`
	// instance is not read: runners are registered in org, on its Gitea.
	// +optional
	Instance InstanceType `json:"instance,omitempty"`
}

// RunnerStorageSpec sets the runner volume size. It can grow after creation
// when the volume's StorageClass allows expansion; it can't shrink.
type RunnerStorageSpec struct {
	// size of each runner's volume (Docker images, build caches). Defaults
	// to 10Gi.
	// +optional
	Size *resource.Quantity `json:"size,omitempty"`
}

// RunnerStatus defines the observed state of Runner
type RunnerStatus struct {
	// tls is true when the runner's Gitea instance serves TLS.
	// +optional
	TLS bool `json:"tls,omitempty"`

	// provisioned is true once the runner StatefulSet has been created.
	// It is deprecated in favour of the Ready condition: it is still set,
	// and will be removed in a later release.
	// +optional
	Provisioned bool `json:"provisioned,omitempty"`

	// conditions report the runner's state. "Ready" is True once its registration token, ServiceAccount and StatefulSet are in place,
	// and False, with a reason, while it waits for its Gitea instance or
	// the last attempt failed.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status

// Runner is the Schema for the runners API
// +kubebuilder:printcolumn:name="Ready",type="string",JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Reason",type="string",priority=1,JSONPath=`.status.conditions[?(@.type=="Ready")].reason`
// +kubebuilder:printcolumn:name="Rootless",type="boolean",priority=1,JSONPath=".spec.rootless"
// +kubebuilder:printcolumn:name="Age",type="date",JSONPath=".metadata.creationTimestamp"
type Runner struct {
	metav1.TypeMeta `json:",inline"`
	// metadata is the standard object metadata.
	// +optional
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// spec is the desired state of the Runner.
	// +optional
	Spec RunnerSpec `json:"spec,omitempty"`
	// status is the observed state of the Runner.
	// +optional
	Status RunnerStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// RunnerList contains a list of Runner
type RunnerList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	// items is the list of Runners.
	// +required
	Items []Runner `json:"items"`
}
