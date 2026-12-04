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

package v1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// OAuthAppSpec is an OAuth2 application in a forge, which other tools, such
// as Argo CD, Grafana or Vault, sign their users in through.
type OAuthAppSpec struct {
	// instance is the Gitea the application is registered in. The
	// application belongs to the admin account the operator uses.
	// +required
	// +kubebuilder:validation:XValidation:rule="has(self.connection) || has(self.name)",message="set name or connection"
	Instance InstanceType `json:"instance"`

	// name of the application in the forge, which the forge shows users
	// when it asks them to authorize it. Defaults to metadata.name.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=255
	// +optional
	Name string `json:"name,omitempty"`

	// redirectURIs are the URIs the forge may send users back to after they
	// sign in, such as https://argocd.example.com/auth/callback.
	// +listType=set
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=32
	// +kubebuilder:validation:items:MinLength=1
	// +kubebuilder:validation:items:MaxLength=2048
	// +required
	RedirectURIs []string `json:"redirectURIs"`

	// confidential makes the application a confidential client, which
	// authenticates with its client secret. Set it to false for a public
	// client, such as a CLI or a single-page app, which can't keep a secret
	// and uses PKCE instead. Defaults to true.
	// +kubebuilder:default:=true
	// +optional
	Confidential *bool `json:"confidential,omitempty"`

	// skipSecondaryAuthorization signs users in without asking them to
	// authorize the application, for a tool the forge's users trust. Only
	// Gitea 1.23 and later have it; Forgejo and older Gitea ignore it.
	// +optional
	SkipSecondaryAuthorization bool `json:"skipSecondaryAuthorization,omitempty"`

	// secretName is the Secret the application's credentials are written
	// to. It holds clientID and clientSecret; issuer, discoveryURL,
	// authorizationURL, tokenURL and userinfoURL from the forge's OpenID
	// Connect discovery document; and ca.crt when the forge is served with
	// a private CA the operator knows. The Secret belongs to the OAuthApp.
	// Defaults to "<name>-oauth-client". Deleting it, or changing the
	// application, regenerates the client secret; the client ID stays the
	// same.
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`
	// +optional
	SecretName string `json:"secretName,omitempty"`

	// secretLabels are labels put on the Secret, such as
	// app.kubernetes.io/part-of: argocd for Argo CD to read it. They are set
	// again whenever the Secret is written, including when it is created
	// again after being deleted, and removed once the spec drops them.
	// Other labels on the Secret are left alone.
	// +kubebuilder:validation:MaxProperties=32
	// +optional
	SecretLabels map[string]string `json:"secretLabels,omitempty"`
}

// OAuthAppStatus is the observed state of an OAuthApp.
type OAuthAppStatus struct {
	// applicationID is the id of the application in the forge.
	// +optional
	ApplicationID int64 `json:"applicationID,omitempty"`

	// clientID is the application's client ID.
	// +kubebuilder:validation:MaxLength=255
	// +optional
	ClientID string `json:"clientID,omitempty"`

	// issuer is the forge's OpenID Connect issuer URL.
	// +kubebuilder:validation:MaxLength=2048
	// +optional
	Issuer string `json:"issuer,omitempty"`

	// secretName is the Secret the credentials were written to.
	// +kubebuilder:validation:MaxLength=253
	// +optional
	SecretName string `json:"secretName,omitempty"`

	// conditions report the application's state. "Ready" is True once the
	// application exists in the forge, matches the spec and its credentials
	// are in the Secret, and False, with a reason, while it waits for its
	// Gitea instance or the last attempt failed.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status

// OAuthApp is an OAuth2 and OpenID Connect application in a Gitea instance,
// with its credentials and the forge's endpoints written to a Secret.
// Deleting it deletes the application.
// +kubebuilder:printcolumn:name="Ready",type="string",JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Client ID",type="string",JSONPath=`.status.clientID`
// +kubebuilder:printcolumn:name="Secret",type="string",priority=1,JSONPath=`.status.secretName`
// +kubebuilder:printcolumn:name="Reason",type="string",priority=1,JSONPath=`.status.conditions[?(@.type=="Ready")].reason`
// +kubebuilder:printcolumn:name="Age",type="date",JSONPath=".metadata.creationTimestamp"
type OAuthApp struct {
	metav1.TypeMeta `json:",inline"`

	// metadata is the standard object metadata.
	// +optional
	metav1.ObjectMeta `json:"metadata,omitempty,omitzero"`

	// spec is the desired state of the OAuthApp.
	// +required
	Spec OAuthAppSpec `json:"spec"`

	// status is the observed state of the OAuthApp.
	// +optional
	Status OAuthAppStatus `json:"status,omitempty,omitzero"`
}

// +kubebuilder:object:root=true

// OAuthAppList is a list of OAuthApps.
type OAuthAppList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	// items is the list of OAuthApps.
	// +required
	Items []OAuthApp `json:"items"`
}
