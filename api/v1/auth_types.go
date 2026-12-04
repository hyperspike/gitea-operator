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

// AuthSpec is an OAuth2 or OpenID Connect login source and its
// group-to-team mapping.
// +kubebuilder:validation:XValidation:rule="!has(self.requiredClaimValue) || size(self.requiredClaimValue) == 0 || (has(self.requiredClaimName) && size(self.requiredClaimName) > 0)",message="requiredClaimValue needs requiredClaimName"
// +kubebuilder:validation:XValidation:rule="((!has(self.adminGroup) || size(self.adminGroup) == 0) && (!has(self.restrictedGroup) || size(self.restrictedGroup) == 0) && (!has(self.groupTeamMap) || size(self.groupTeamMap) == 0)) || (has(self.groupClaimName) && size(self.groupClaimName) > 0)",message="adminGroup, restrictedGroup and groupTeamMap need groupClaimName"
// +kubebuilder:validation:XValidation:rule="!(self.provider in ['openidConnect', 'aws-cognito']) || (has(self.autoDiscoveryURL) && size(self.autoDiscoveryURL) > 0)",message="an OpenID Connect provider needs autoDiscoveryURL"
type AuthSpec struct {
	// provider is the forge's OAuth2 provider name: openidConnect for any
	// OpenID Connect provider, or a built-in one such as github, gitlab,
	// gitea, azureadv2, bitbucket, discord or gplus. An Auth with an empty
	// provider is ignored.
	// +required
	Provider string `json:"provider"`

	// clientID is the Secret key holding the OAuth2 client ID.
	// +required
	ClientID corev1.SecretKeySelector `json:"clientID"`
	// clientSecret is the Secret key holding the OAuth2 client secret.
	// +required
	ClientSecret corev1.SecretKeySelector `json:"clientSecret"`

	// autoDiscoveryURL is the provider's OpenID discovery URL, e.g.
	// https://oidc.example.com/.well-known/openid-configuration. Required
	// for openidConnect and aws-cognito, unused by the other providers. A
	// change restarts the forge.
	// +optional
	AutoDiscoveryURL string `json:"autoDiscoveryURL,omitempty"`

	// customURLs override the endpoints of a built-in provider: GitHub
	// Enterprise Server, a self-managed GitLab, another Gitea, Nextcloud or
	// Mastodon, or the Entra ID tenant for azureadv2. Each provider uses
	// only the URLs it supports. A change restarts the forge.
	// +optional
	CustomURLs *AuthCustomURLs `json:"customURLs,omitempty"`

	// iconURL is the image shown on the sign-in button instead of the
	// provider's icon.
	// +optional
	IconURL string `json:"iconURL,omitempty"`

	// scopes requested from the provider, e.g. openid, email, profile and
	// the scope that adds the group claim, on top of the provider's
	// defaults. A change restarts the forge.
	// +listType=atomic
	// +optional
	Scopes []string `json:"scopes,omitempty"`

	// requiredClaimName is a claim the user's ID token or profile must
	// carry to sign in, e.g. hd for a Google Workspace domain.
	// +optional
	RequiredClaimName string `json:"requiredClaimName,omitempty"`
	// requiredClaimValue is the value requiredClaimName must have, when
	// set. A claim that's a list must contain it.
	// +optional
	RequiredClaimValue string `json:"requiredClaimValue,omitempty"`

	// groupClaimName is the ID token or userinfo claim that lists the
	// user's groups, for groupTeamMap, adminGroup and restrictedGroup, which
	// all need it.
	// +optional
	GroupClaimName string `json:"groupClaimName,omitempty"`

	// adminGroup makes members of this group site administrators, and
	// removes the role from those who leave it, at each sign-in.
	// Needs groupClaimName.
	// +optional
	AdminGroup string `json:"adminGroup,omitempty"`
	// restrictedGroup makes members of this group restricted users, who
	// see only the orgs and repos they're explicitly added to, at each
	// sign-in. Needs groupClaimName.
	// +optional
	RestrictedGroup string `json:"restrictedGroup,omitempty"`

	// groupTeamMap adds users to Gitea teams from their identity provider
	// groups when they sign in: group -> Gitea org name -> team names, for
	// example {"platform-eng": {"hyperspike": ["platform"]}}. Needs
	// groupClaimName. Teams it maps
	// are left to group sync: an Org team on the same instance without an
	// explicit memberPolicy defaults to Ignore.
	// +optional
	GroupTeamMap map[string]map[string][]string `json:"groupTeamMap,omitempty"`

	// groupTeamMapRemoval also removes users from mapped teams when they are
	// no longer in the group.
	// +optional
	GroupTeamMapRemoval bool `json:"groupTeamMapRemoval,omitempty"`

	// externalIDClaim is the claim that identifies the user at the
	// provider, instead of sub, e.g. oid for Entra ID. Gitea only: Forgejo
	// reports the Auth as Unsupported when it's set. A change restarts the
	// forge.
	// +optional
	ExternalIDClaim string `json:"externalIDClaim,omitempty"`

	// sshPublicKeyClaim is a claim holding a list of the user's SSH public
	// keys. At each sign-in the user's keys from this source are replaced
	// with the claim's, so people can push over SSH without adding keys.
	// +optional
	SSHPublicKeyClaim string `json:"sshPublicKeyClaim,omitempty"`

	// skipLocalTwoFactor skips the forge's own second-factor prompt for
	// users signing in through this source, leaving MFA to the provider.
	// +optional
	SkipLocalTwoFactor bool `json:"skipLocalTwoFactor,omitempty"`

	// instance is the Gitea to add the login source to.
	// +required
	// +kubebuilder:validation:XValidation:rule="!has(self.connection)",message="Auth login sources are managed inside the forge's pod, so need a Gitea the operator deploys"
	// +kubebuilder:validation:XValidation:rule="has(self.name)",message="instance needs a name"
	Instance InstanceType `json:"instance"`
}

// AuthCustomURLs are the endpoints of a built-in OAuth2 provider that runs
// somewhere other than its public default.
type AuthCustomURLs struct {
	// authURL is the authorization endpoint, or for mastodon the
	// instance's URL. Used by github, gitlab, gitea, nextcloud and mastodon.
	// +optional
	AuthURL string `json:"authURL,omitempty"`
	// tokenURL is the token endpoint. Used by github, gitlab, gitea and
	// nextcloud.
	// +optional
	TokenURL string `json:"tokenURL,omitempty"`
	// profileURL is the endpoint that returns the signed-in user. Used by
	// github, gitlab, gitea and nextcloud.
	// +optional
	ProfileURL string `json:"profileURL,omitempty"`
	// emailURL is the endpoint that returns the user's email addresses.
	// Used by github.
	// +optional
	EmailURL string `json:"emailURL,omitempty"`
	// tenant is the Entra ID tenant ID or domain for azureadv2. Without it
	// azureadv2 accepts accounts from any tenant.
	// +optional
	Tenant string `json:"tenant,omitempty"`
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
