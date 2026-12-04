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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:deprecatedversion:warning="hyperspike.io/v1 Gitea is deprecated; use hyperspike.io/v1 Forge, which the operator has created from it"

// Gitea is the deprecated name of Forge, kept so existing instances move to
// Forge without downtime. The operator creates a Forge of the same name from
// each Gitea, moves the objects the Gitea owns to it, and copies the Gitea's
// spec to the Forge and the Forge's status back, adding a Migrated
// condition. Once anything other than the operator writes the Forge's spec,
// such as kubectl apply or Argo CD, the Forge is managed directly and the
// Gitea is no longer read. Deleting a Gitea deletes its Forge unless the
// Forge is managed directly.
// +kubebuilder:printcolumn:name="Ready",type="string",JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Migrated",type="string",JSONPath=`.status.conditions[?(@.type=="Migrated")].reason`
// +kubebuilder:printcolumn:name="Age",type="date",JSONPath=".metadata.creationTimestamp"
type Gitea struct {
	metav1.TypeMeta `json:",inline"`
	// metadata is the standard object metadata.
	// +optional
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// spec is copied to the Forge of the same name until the Forge is
	// managed directly.
	// +optional
	Spec ForgeSpec `json:"spec,omitempty"`
	// status is the Forge's status, with a Migrated condition.
	// +optional
	Status ForgeStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// GiteaList is a list of Gitea instances.
type GiteaList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	// items is the list of Gitea instances.
	// +required
	Items []Gitea `json:"items"`
}
