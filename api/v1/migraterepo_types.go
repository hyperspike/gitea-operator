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

// MigrateRepoSpec is the repository to migrate and where it goes. The
// migrated repository is named after the MigrateRepo.
// +kubebuilder:validation:XValidation:rule="!has(self.service) || self.service == 'git' || has(self.authToken)",message="authToken is required for the github, gitlab, gitea and gogs services"
type MigrateRepoSpec struct {
	// user owns the migrated repository. Set user or org.
	// +optional
	User *UserRef `json:"user,omitempty"`
	// org owns the migrated repository. Set user or org.
	// +optional
	Org *OrgRef `json:"org,omitempty"`
	// url is the source URL of the repository to migrate. Both forges refuse
	// a source on a local or private network, such as an in-cluster Service,
	// unless [migrations] ALLOW_LOCALNETWORKS is set, and Forgejo refuses
	// http:// and git:// sources unless [migrations] ALLOW_UNENCRYPTED is.
	// +required
	URL string `json:"url"`
	// description of the migrated repository. It is kept in sync after the
	// migration.
	// +optional
	Description string `json:"description,omitempty"`
	// private makes the migrated repository private. It is kept in sync
	// after the migration.
	// +optional
	Private bool `json:"private,omitempty"`
	// service is the kind of server the repository is migrated from.
	// +kubebuilder:validation:Enum=git;github;gitlab;gogs;gitea
	// +optional
	Service string `json:"service,omitempty"`
	// mirror makes the repository a pull mirror that keeps syncing from url,
	// instead of a one-time import. It can't change after the migration.
	// +optional
	Mirror bool `json:"mirror,omitempty"`
	// authToken references a Secret key holding an access token for the
	// source. Required for every service except git, since those migrate
	// through the service's API.
	// +optional
	AuthToken *corev1.SecretKeySelector `json:"authToken,omitempty"`
}

// MigrateRepoStatus is the observed state of a MigrateRepo.
type MigrateRepoStatus struct {
	// conditions report the migration's state. "Ready" is True once the
	// repository exists in the forge, and False, with a reason such as
	// OwnerNotReady or MigrationFailed, until then. "Synced" is True while
	// the repository matches the spec, and False with reason
	// ImmutableFieldChanged when url or mirror changed after the migration.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status

// MigrateRepo imports a repository from another forge or a git URL into a
// User or Org, once or as a pull mirror. Deleting it deletes the repository.
type MigrateRepo struct {
	metav1.TypeMeta `json:",inline"`

	// metadata is the standard object metadata.
	// +optional
	metav1.ObjectMeta `json:"metadata,omitempty,omitzero"`

	// spec is the repository to migrate.
	// +required
	Spec MigrateRepoSpec `json:"spec"`

	// status is the observed state of the MigrateRepo.
	// +optional
	Status MigrateRepoStatus `json:"status,omitempty,omitzero"`
}

// +kubebuilder:object:root=true

// MigrateRepoList is a list of MigrateRepos.
type MigrateRepoList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	// items is the list of MigrateRepos.
	// +required
	Items []MigrateRepo `json:"items"`
}
