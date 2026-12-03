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

// AuthSpec is an OpenID Connect login source and its group-to-team mapping.
type AuthSpec struct {
	// provider is the forge's OAuth2 provider name, e.g. openidConnect. An
	// Auth with an empty provider is ignored.
	// +required
	Provider string `json:"provider"`

	// clientID is the Secret key holding the OIDC client ID.
	// +required
	ClientID corev1.SecretKeySelector `json:"clientID"`
	// clientSecret is the Secret key holding the OIDC client secret.
	// +required
	ClientSecret corev1.SecretKeySelector `json:"clientSecret"`

	// autoDiscoveryURL is the provider's OpenID discovery URL, e.g.
	// https://oidc.example.com/.well-known/openid-configuration.
	// +required
	AutoDiscoveryURL string `json:"autoDiscoveryURL"`

	// scopes requested from the provider, e.g. openid, email, profile and
	// the scope that adds the group claim. A change restarts the forge.
	// +listType=atomic
	// +required
	Scopes []string `json:"scopes"`

	// groupClaimName is the ID token claim that lists the user's groups.
	// +required
	GroupClaimName string `json:"groupClaimName"`

	// groupTeamMap adds users to Gitea teams from their identity provider
	// groups when they sign in: group -> Gitea org name -> team names, for
	// example {"platform-eng": {"hyperspike": ["platform"]}}. Teams it maps
	// are left to group sync: an Org team on the same instance without an
	// explicit memberPolicy defaults to Ignore.
	// +optional
	GroupTeamMap map[string]map[string][]string `json:"groupTeamMap,omitempty"`

	// groupTeamMapRemoval also removes users from mapped teams when they are
	// no longer in the group.
	// +optional
	GroupTeamMapRemoval bool `json:"groupTeamMapRemoval,omitempty"`

	// instance is the Gitea to add the login source to.
	// +required
	// +kubebuilder:validation:XValidation:rule="!has(self.connection)",message="Auth login sources are managed inside the forge's pod, so need a Gitea the operator deploys"
	// +kubebuilder:validation:XValidation:rule="has(self.name)",message="instance needs a name"
	Instance InstanceType `json:"instance"`
}

// AuthStatus is the observed state of an Auth, written by the anvil sidecar
// of its instance.
type AuthStatus struct {
	// sourceID is the ID of the login source in Gitea. The source is matched
	// by name (the Auth's name); the ID is recorded for reference.
	// +optional
	SourceID int64 `json:"sourceID,omitempty"`

	// conditions report the state of the login source in Gitea. "Ready" is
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

// Auth is an OpenID Connect login source in a Gitea instance. The anvil
// sidecar in the instance's pod writes it into the forge's database, so it
// must be in the Gitea's namespace. Deleting it deletes the login source.
type Auth struct {
	metav1.TypeMeta `json:",inline"`
	// metadata is the standard object metadata.
	// +optional
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// spec is the desired state of the Auth.
	// +optional
	Spec AuthSpec `json:"spec,omitempty"`
	// status is the observed state of the Auth.
	// +optional
	Status AuthStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// AuthList is a list of Auths.
type AuthList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	// items is the list of Auths.
	// +required
	Items []Auth `json:"items"`
}
