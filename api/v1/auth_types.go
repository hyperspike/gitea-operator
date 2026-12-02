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
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// EDIT THIS FILE!  THIS IS SCAFFOLDING FOR YOU TO OWN!
// NOTE: json tags are required.  Any new fields you add must have json tags for the fields to be serialized.

// AuthSpec defines the desired state of Auth
type AuthSpec struct {
	// +kubebuilder:validation:Required
	Provider string `json:"provider"`

	// The client ID for the OIDC provider
	// +kubebuilder:validation:Required
	ClientID corev1.SecretKeySelector `json:"clientID"`
	// The client secret for the OIDC provider
	// +kubebuilder:validation:Required
	ClientSecret corev1.SecretKeySelector `json:"clientSecret"`

	// The URL to the OIDC provider (e.g. https://oidc.example.com)
	AutoDiscoveryURL string `json:"autoDiscoveryURL"`

	// Scopes to request from the OIDC provider
	Scopes []string `json:"scopes"`

	// Group Claim name to use for group membership
	GroupClaimName string `json:"groupClaimName"`

	// GroupTeamMap adds users to Gitea teams from their identity provider
	// groups when they sign in: group -> Gitea org name -> team names, for
	// example {"platform-eng": {"hyperspike": ["platform"]}}. Teams it maps
	// are left to group sync: an Org team on the same instance without an
	// explicit memberPolicy defaults to Ignore.
	// +optional
	GroupTeamMap map[string]map[string][]string `json:"groupTeamMap,omitempty"`

	// GroupTeamMapRemoval also removes users from mapped teams when they are
	// no longer in the group.
	// +optional
	GroupTeamMapRemoval bool `json:"groupTeamMapRemoval,omitempty"`

	// The Gitea instance to add the OIDC authentication to
	// +kubebuilder:validation:Required
	Instance InstanceType `json:"instance"`
}

// AuthStatus defines the observed state of Auth
type AuthStatus struct {
	// SourceID is the ID of the login source in Gitea. The source is matched
	// by name (the Auth's name); the ID is recorded for reference.
	// +optional
	SourceID int64 `json:"sourceID,omitempty"`

	// Conditions report the state of the login source in Gitea. "Ready" is
	// True once the source exists and matches the spec. "RestartPending" is
	// True while Gitea restarts to load changed provider settings (client
	// ID, client secret, discovery URL or scopes), which it reads only at
	// startup; it's removed once Gitea has restarted.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Ready",type="string",JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Reason",type="string",priority=1,JSONPath=`.status.conditions[?(@.type=="Ready")].reason`
// +kubebuilder:printcolumn:name="Age",type="date",JSONPath=".metadata.creationTimestamp"

// Auth is the Schema for the auths API
type Auth struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   AuthSpec   `json:"spec,omitempty"`
	Status AuthStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// AuthList contains a list of Auth
type AuthList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Auth `json:"items"`
}
