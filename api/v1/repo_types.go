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

// EDIT THIS FILE!  THIS IS SCAFFOLDING FOR YOU TO OWN!
// NOTE: json tags are required.  Any new fields you add must have json tags for the fields to be serialized.

// RepoSpec defines the desired state of Repo
type RepoSpec struct {
	// INSERT ADDITIONAL SPEC FIELDS - desired state of cluster
	// Important: Run "make" to regenerate code after modifying this file

	// Name is the repository's name in Gitea. It defaults to metadata.name,
	// so metadata.name can be unique in the namespace (for example
	// "<org>-<repo>") while repositories in different orgs share a name. It
	// can't change after creation.
	// +kubebuilder:validation:MaxLength=100
	// +kubebuilder:validation:Pattern=`^[a-zA-Z0-9_.-]+$`
	// +optional
	Name string `json:"name,omitempty"`

	// Archived archives the repository in Gitea, making it read-only.
	// Setting it back to false unarchives it.
	// +optional
	Archived bool `json:"archived,omitempty"`

	// a brief explanation of the repo
	Description string `json:"description,omitempty"`
	// Whether the repository is private
	Private bool `json:"private,omitempty"`
	// Issue Label set to use
	IssueLabels string `json:"issue_labels,omitempty"`
	// Whether the repository should be auto-intialized?
	AutoInit bool `json:"auto_init,omitempty"`
	// Whether the repository is template
	Template bool `json:"template,omitempty"`
	// Gitignores to use
	Gitignores string `json:"gitignores,omitempty"`
	// License to use
	License string `json:"license,omitempty"`
	// Readme of the repository to create
	Readme string `json:"readme,omitempty"`
	// DefaultBranch of the repository (used when initializes and in template)
	DefaultBranch string `json:"default_branch,omitempty"`
	// TrustModel of the repository
	TrustModel string `json:"trust_model,omitempty"`
	// Mirror settings
	Mirror *MirrorSpec `json:"push_mirror,omitempty"`

	User *UserRef `json:"user,omitempty"`
	Org  *OrgRef  `json:"org,omitempty"`
}

// MirrorSpec is a push mirror: the forge pushes the repository to
// remote_url. The mirror is added when the repository is created, or later
// when it is added to the spec. Removing it from the spec, or changing its
// settings other than remote_url, leaves the forge's mirror as it is.
type MirrorSpec struct {
	// Enable is not read: a push mirror is set up whenever remote_url is set.
	Enable bool `json:"enable,omitempty"`
	// Interval for mirroring the repository
	Interval string `json:"interval,omitempty"`
	// Remote URL for the mirror
	RemoteURL string `json:"remote_url,omitempty"`
	// SyncOnCommit indicates whether to sync on every commit
	SyncOnCommit bool `json:"sync_on_commit,omitempty"`
	// UserName for authentication
	UserName string `json:"user_name,omitempty"`
	// Password for authentication
	Password string `json:"password,omitempty"`
}

// RepoStatus defines the observed state of Repo
type RepoStatus struct {
	// Provisioned is true once the repository exists in the forge.
	// It is deprecated in favour of the Ready condition: it is still set,
	// and will be removed in a later release.
	// +optional
	Provisioned bool `json:"provisioned,omitempty"`

	// Conditions report the repository's state. "Ready" is True once it exists in the forge and matches the spec,
	// and False, with a reason, while it waits for its Gitea instance or
	// the last attempt failed.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:validation:XValidation:rule="(has(self.spec) && has(self.spec.name) && self.spec.name != '' ? self.spec.name : self.metadata.name) == (has(oldSelf.spec) && has(oldSelf.spec.name) && oldSelf.spec.name != '' ? oldSelf.spec.name : oldSelf.metadata.name)",message="the Gitea name (spec.name, or metadata.name when unset) is immutable"

// Repo is the Schema for the repoes API
// +kubebuilder:printcolumn:name="Ready",type="string",JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Reason",type="string",priority=1,JSONPath=`.status.conditions[?(@.type=="Ready")].reason`
// +kubebuilder:printcolumn:name="Age",type="date",JSONPath=".metadata.creationTimestamp"
type Repo struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   RepoSpec   `json:"spec,omitempty"`
	Status RepoStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// RepoList contains a list of Repo
type RepoList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Repo `json:"items"`
}

// GiteaName is the repository's name in Gitea: spec.name, or metadata.name
// when unset.
func (r *Repo) GiteaName() string {
	if r.Spec.Name != "" {
		return r.Spec.Name
	}
	return r.Name
}
