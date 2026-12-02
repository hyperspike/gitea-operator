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

// OrgSpec defines the desired state of Org
type OrgSpec struct {
	// INSERT ADDITIONAL SPEC FIELDS - desired state of cluster
	// Important: Run "make" to regenerate code after modifying this file

	// Name is the organization's name in Gitea. It defaults to
	// metadata.name; set it when the Gitea name isn't a valid Kubernetes name
	// (for example, it has capital letters). It can't change after creation.
	// +kubebuilder:validation:MaxLength=40
	// +kubebuilder:validation:Pattern=`^[a-zA-Z0-9_.-]+$`
	// +optional
	Name string `json:"name,omitempty"`

	// The human readable name of the organization.
	FullName string `json:"fullname,omitempty"`

	// A brief explanation of the organization.
	Description string `json:"description,omitempty"`

	// The url of the website associated with this org.
	Website string `json:"website,omitempty"`

	// The physical location of the org, if any
	Location string `json:"location,omitempty"`

	// users list to
	Teams []Team `json:"teams,omitempty"`

	// The ACL name of the org. public, private, etc.
	Visibility string `json:"visibility,omitempty"`
	// the gitea instance to build the org in
	Instance InstanceType `json:"instance"`
}

// OrgStatus defines the observed state of Org
type OrgStatus struct {
	// INSERT ADDITIONAL STATUS FIELD - define observed state of cluster
	// Important: Run "make" to regenerate code after modifying this file

	Provisioned bool `json:"provisioned"`

	// Conditions report the state of the org in Gitea. "Ready" is True once
	// the org exists and matches the spec; "TeamsSynced" is True once every
	// team and its members are applied. A team member that doesn't exist in
	// Gitea leaves TeamsSynced False with reason MemberNotFound until the
	// user is created.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:validation:XValidation:rule="!has(self.unitsMap) || !has(self.permission) || self.permission in ['none', 'read', 'write']",message="unitsMap needs a permission of none, read or write; admin and owner teams get every unit"
type Team struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`

	// +kubebuilder:validation:Enum=none;read;write;admin;owner
	Permission      string   `json:"permission,omitempty"`
	CreateOrgRepo   bool     `json:"createOrgRepo,omitempty"`
	IncludeAllRepos bool     `json:"includeAllRepos,omitempty"`
	Members         []string `json:"members,omitempty"`
	Units           []string `json:"units,omitempty"`

	// UnitsMap sets the access to each repository unit, as the web UI's
	// per-unit table does, for example {"repo.code": "write", "repo.wiki":
	// "read"}. Units it leaves out get no access. When unset, the team gets
	// its permission on every unit. Units are repo.code, repo.issues,
	// repo.pulls, repo.ext_issues, repo.wiki, repo.ext_wiki, repo.releases,
	// repo.projects, repo.packages and repo.actions. A team with an unknown
	// unit is left unchanged, and TeamsSynced is False with reason
	// UnknownUnit.
	// +kubebuilder:validation:MaxProperties=10
	// +optional
	UnitsMap map[string]TeamUnitAccess `json:"unitsMap,omitempty"`

	// MemberPolicy says how members are managed. Exact makes the team's
	// members match members, removing anyone else. Additive adds the listed
	// members and never removes one, so members added in Gitea or by an
	// identity provider's group sync stay. Ignore leaves membership alone.
	// When unset, it is Ignore for a team that an Auth on the same instance
	// maps a group to (spec.groupTeamMap), since group sync owns that team's
	// members, and Exact otherwise.
	// +kubebuilder:validation:Enum=Exact;Additive;Ignore
	// +optional
	MemberPolicy TeamMemberPolicy `json:"memberPolicy,omitempty"`
}

// TeamUnitAccess is a team's access to one repository unit.
// +kubebuilder:validation:Enum=none;read;write
type TeamUnitAccess string

// TeamMemberPolicy says how the operator manages a team's members.
type TeamMemberPolicy string

const (
	// TeamMembersExact makes the members match the spec.
	TeamMembersExact TeamMemberPolicy = "Exact"
	// TeamMembersAdditive adds listed members and never removes any.
	TeamMembersAdditive TeamMemberPolicy = "Additive"
	// TeamMembersIgnore leaves membership alone.
	TeamMembersIgnore TeamMemberPolicy = "Ignore"
)

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Ready",type="string",JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Teams",type="string",JSONPath=`.status.conditions[?(@.type=="TeamsSynced")].status`
// +kubebuilder:printcolumn:name="Reason",type="string",priority=1,JSONPath=`.status.conditions[?(@.type=="TeamsSynced")].reason`
// +kubebuilder:printcolumn:name="Age",type="date",JSONPath=".metadata.creationTimestamp"
// +kubebuilder:validation:XValidation:rule="(has(self.spec) && has(self.spec.name) && self.spec.name != '' ? self.spec.name : self.metadata.name) == (has(oldSelf.spec) && has(oldSelf.spec.name) && oldSelf.spec.name != '' ? oldSelf.spec.name : oldSelf.metadata.name)",message="the Gitea name (spec.name, or metadata.name when unset) is immutable"

// Org is the Schema for the orgs API
// +kubebuilder:printcolumn:name="Ready",type="boolean",JSONPath=`.status.provisioned`
// +kubebuilder:printcolumn:name="Age",type="date",JSONPath=".metadata.creationTimestamp"
type Org struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   OrgSpec   `json:"spec,omitempty"`
	Status OrgStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// OrgList contains a list of Org
type OrgList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Org `json:"items"`
}

// GiteaName is the organization's name in Gitea: spec.name, or metadata.name
// when unset.
func (o *Org) GiteaName() string {
	if o.Spec.Name != "" {
		return o.Spec.Name
	}
	return o.Name
}
