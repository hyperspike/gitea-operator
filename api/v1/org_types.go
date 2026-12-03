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

// OrgSpec is the desired state of an organization and its teams.
type OrgSpec struct {
	// name is the organization's name in Gitea. It defaults to
	// metadata.name; set it when the Gitea name isn't a valid Kubernetes name
	// (for example, it has capital letters). It can't change after creation.
	// +kubebuilder:validation:MaxLength=40
	// +kubebuilder:validation:Pattern=`^[a-zA-Z0-9_.-]+$`
	// +optional
	Name string `json:"name,omitempty"`

	// fullname is the organization's display name.
	// +optional
	FullName string `json:"fullname,omitempty"`

	// description of the organization.
	// +optional
	Description string `json:"description,omitempty"`

	// website of the organization.
	// +optional
	Website string `json:"website,omitempty"`

	// location of the organization.
	// +optional
	Location string `json:"location,omitempty"`

	// teams in the organization. Removing a team from the list deletes it;
	// teams created in the forge, outside the spec, are left alone.
	// +listType=atomic
	// +optional
	Teams []Team `json:"teams,omitempty"`

	// webhooks deliver the events of every repository in the org. A hook
	// with the same url and type is adopted; other hooks are left alone.
	// +listType=map
	// +listMapKey=url
	// +kubebuilder:validation:MaxItems=64
	// +optional
	Webhooks []Webhook `json:"webhooks,omitempty"`

	// actions sets the org's Actions secrets and variables, which every
	// repository in the org can use.
	// +optional
	Actions *ActionsSpec `json:"actions,omitempty"`

	// visibility of the organization: public, limited or private. Anything
	// else is private.
	// +optional
	Visibility string `json:"visibility,omitempty"`
	// instance is the Gitea to create the organization in.
	// +required
	// +kubebuilder:validation:XValidation:rule="has(self.connection) || has(self.name)",message="set name or connection"
	Instance InstanceType `json:"instance"`
}

// OrgStatus is the observed state of an Org.
type OrgStatus struct {
	// provisioned is true once the org exists in the forge.
	// It is deprecated in favour of the Ready condition: it is still set,
	// and will be removed in a later release.
	// +optional
	Provisioned bool `json:"provisioned,omitempty"`

	// teams the operator manages: the ones spec.teams declares, including
	// any that already existed in the forge. A team is deleted once the spec
	// drops it; teams created in the forge are left alone.
	// +listType=set
	// +kubebuilder:validation:MaxItems=256
	// +kubebuilder:validation:items:MaxLength=255
	// +optional
	Teams []string `json:"teams,omitempty"`

	// webhooks the operator created.
	// +listType=map
	// +listMapKey=url
	// +kubebuilder:validation:MaxItems=64
	// +optional
	Webhooks []WebhookStatus `json:"webhooks,omitempty"`

	// actions records the Actions secrets and variables the operator
	// created.
	// +optional
	Actions *ActionsStatus `json:"actions,omitempty"`

	// conditions report the state of the org in Gitea. "Ready" is True once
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
	// name of the team.
	// +kubebuilder:validation:MinLength=1
	// +required
	Name string `json:"name"`
	// description of the team.
	// +optional
	Description string `json:"description,omitempty"`

	// permission the team has on the organization's repositories.
	// +kubebuilder:validation:Enum=none;read;write;admin;owner
	// +optional
	Permission string `json:"permission,omitempty"`
	// createOrgRepo lets the team's members create repositories in the
	// organization.
	// +optional
	CreateOrgRepo bool `json:"createOrgRepo,omitempty"`
	// includeAllRepos gives the team access to every repository in the
	// organization, including ones created later.
	// +optional
	IncludeAllRepos bool `json:"includeAllRepos,omitempty"`
	// members are the usernames in the team.
	// +listType=atomic
	// +optional
	Members []string `json:"members,omitempty"`
	// units is not read: use unitsMap.
	// +listType=atomic
	// +optional
	Units []string `json:"units,omitempty"`

	// unitsMap sets the access to each repository unit, as the web UI's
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

	// memberPolicy says how members are managed. Exact makes the team's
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

// Org is an organization in a Gitea instance, with its teams, webhooks and
// Actions settings. Deleting it deletes the organization.
type Org struct {
	metav1.TypeMeta `json:",inline"`
	// metadata is the standard object metadata.
	// +optional
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// spec is the desired state of the Org.
	// +optional
	Spec OrgSpec `json:"spec,omitempty"`
	// status is the observed state of the Org.
	// +optional
	Status OrgStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// OrgList is a list of Orgs.
type OrgList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	// items is the list of Orgs.
	// +required
	Items []Org `json:"items"`
}

// GiteaName is the organization's name in Gitea: spec.name, or metadata.name
// when unset.
func (o *Org) GiteaName() string {
	if o.Spec.Name != "" {
		return o.Spec.Name
	}
	return o.Name
}
