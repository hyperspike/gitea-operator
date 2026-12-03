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

// RepoSpec defines the desired state of Repo
type RepoSpec struct {
	// name is the repository's name in Gitea. It defaults to metadata.name,
	// so metadata.name can be unique in the namespace (for example
	// "<org>-<repo>") while repositories in different orgs share a name. It
	// can't change after creation.
	// +kubebuilder:validation:MaxLength=100
	// +kubebuilder:validation:Pattern=`^[a-zA-Z0-9_.-]+$`
	// +optional
	Name string `json:"name,omitempty"`

	// archived archives the repository in Gitea, making it read-only.
	// Setting it back to false unarchives it.
	// +optional
	Archived bool `json:"archived,omitempty"`

	// description of the repository.
	// +optional
	Description string `json:"description,omitempty"`
	// private makes the repository private.
	// +optional
	Private bool `json:"private,omitempty"`
	// issue_labels is the issue label set to create the repository with.
	// +optional
	IssueLabels string `json:"issue_labels,omitempty"`
	// auto_init creates the repository with an initial commit.
	// +optional
	AutoInit bool `json:"auto_init,omitempty"`
	// template makes the repository a template.
	// +optional
	Template bool `json:"template,omitempty"`
	// gitignores to use
	// +optional
	Gitignores string `json:"gitignores,omitempty"`
	// license to use
	// +optional
	License string `json:"license,omitempty"`
	// readme of the repository to create
	// +optional
	Readme string `json:"readme,omitempty"`
	// default_branch of the repository (used when initializes and in template)
	// +optional
	DefaultBranch string `json:"default_branch,omitempty"`
	// trust_model of the repository
	// +optional
	TrustModel string `json:"trust_model,omitempty"`
	// push_mirror settings
	// +optional
	Mirror *MirrorSpec `json:"push_mirror,omitempty"`

	// user owns the repository. Set user or org.
	// +optional
	User *UserRef `json:"user,omitempty"`
	// org owns the repository. Set user or org.
	// +optional
	Org *OrgRef `json:"org,omitempty"`
}

// MirrorSpec is a push mirror: the forge pushes the repository to
// remote_url. The mirror is added when the repository is created, or later
// when it is added to the spec. Removing it from the spec, or changing its
// settings other than remote_url, leaves the forge's mirror as it is.
type MirrorSpec struct {
	// enable is not read: a push mirror is set up whenever remote_url is set.
	// +optional
	Enable bool `json:"enable,omitempty"`
	// interval for mirroring the repository
	// +optional
	Interval string `json:"interval,omitempty"`
	// remote_url the mirror pushes to.
	// +optional
	RemoteURL string `json:"remote_url,omitempty"`
	// sync_on_commit indicates whether to sync on every commit
	// +optional
	SyncOnCommit bool `json:"sync_on_commit,omitempty"`
	// user_name for authentication
	// +optional
	UserName string `json:"user_name,omitempty"`
	// password for authentication
	// +optional
	Password string `json:"password,omitempty"`
}

// RepoStatus defines the observed state of Repo
type RepoStatus struct {
	// provisioned is true once the repository exists in the forge.
	// It is deprecated in favour of the Ready condition: it is still set,
	// and will be removed in a later release.
	// +optional
	Provisioned bool `json:"provisioned,omitempty"`

	// conditions report the repository's state. "Ready" is True once it exists in the forge and matches the spec,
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
	metav1.TypeMeta `json:",inline"`
	// metadata is the standard object metadata.
	// +optional
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// spec is the desired state of the Repo.
	// +optional
	Spec RepoSpec `json:"spec,omitempty"`
	// status is the observed state of the Repo.
	// +optional
	Status RepoStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// RepoList contains a list of Repo
type RepoList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	// items is the list of Repos.
	// +required
	Items []Repo `json:"items"`
}

// GiteaName is the repository's name in Gitea: spec.name, or metadata.name
// when unset.
func (r *Repo) GiteaName() string {
	if r.Spec.Name != "" {
		return r.Spec.Name
	}
	return r.Name
}
