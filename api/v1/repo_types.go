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

// RepoSpec is the desired state of a repository and its settings.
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
	// Setting it back to false unarchives it. The repository's settings
	// (topics, collaborators, labels and the rest) are applied before it
	// is archived; while it stays archived, changes to them wait until it
	// is unarchived.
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
	// gitignores are the .gitignore templates to create the repository with,
	// comma-separated, such as Go. Only read when the repository is created
	// with auto_init.
	// +optional
	Gitignores string `json:"gitignores,omitempty"`
	// license is the license template to create the repository with, such
	// as Apache-2.0. Only read when the repository is created with
	// auto_init.
	// +optional
	License string `json:"license,omitempty"`
	// readme is the README template to create the repository with, such as
	// Default. Only read when the repository is created with auto_init.
	// +optional
	Readme string `json:"readme,omitempty"`
	// default_branch is the branch the repository is created with. Only read
	// when the repository is created.
	// +optional
	DefaultBranch string `json:"default_branch,omitempty"`
	// trust_model decides which signed commits the forge shows as verified:
	// default, collaborator, committer or collaboratorcommitter. Only read
	// when the repository is created.
	// +optional
	TrustModel string `json:"trust_model,omitempty"`
	// push_mirror pushes the repository to another remote.
	// +optional
	Mirror *MirrorSpec `json:"push_mirror,omitempty"`

	// topics of the repository. While the list is non-empty the
	// repository's topics are exactly these; emptying it removes the topics
	// the operator set.
	// +listType=set
	// +kubebuilder:validation:MaxItems=25
	// +kubebuilder:validation:items:MaxLength=35
	// +kubebuilder:validation:items:Pattern=`^[a-z0-9][a-z0-9-]*$`
	// +optional
	Topics []string `json:"topics,omitempty"`

	// collaborators are users given access to the repository. While the
	// list is non-empty the repository's collaborators are exactly these,
	// and others are removed; emptying it removes the ones the operator
	// added.
	// +listType=map
	// +listMapKey=user
	// +kubebuilder:validation:MaxItems=256
	// +optional
	Collaborators []RepoCollaborator `json:"collaborators,omitempty"`

	// branchProtections are branch protection rules. The operator removes
	// the rules it created once the spec drops them; a rule that was
	// already there is edited to match the spec and left in place. The
	// push allowlist only applies with enablePush, and teams only on a
	// repository an org owns.
	// +listType=map
	// +listMapKey=rule
	// +kubebuilder:validation:MaxItems=64
	// +optional
	BranchProtections []BranchProtection `json:"branchProtections,omitempty"`

	// deployKeys are SSH keys with access to this repository alone. A key
	// can't be edited in the forge, so changing one replaces it. The
	// operator removes the keys it created once the spec drops them; a
	// matching key that was already there is left in place.
	// +listType=map
	// +listMapKey=title
	// +kubebuilder:validation:MaxItems=64
	// +optional
	DeployKeys []DeployKey `json:"deployKeys,omitempty"`

	// webhooks deliver the repository's events. A hook with the same url
	// and type is adopted; other hooks are left alone.
	// +listType=map
	// +listMapKey=url
	// +kubebuilder:validation:MaxItems=64
	// +optional
	Webhooks []Webhook `json:"webhooks,omitempty"`

	// labels are issue and pull request labels. Labels are matched by name;
	// the operator removes the ones it created once the spec drops them. A
	// label that was already there, such as one from issue_labels, is
	// edited to match the spec and left in place.
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=256
	// +optional
	Labels []Label `json:"labels,omitempty"`

	// actions sets the repository's Actions secrets and variables.
	// +optional
	Actions *ActionsSpec `json:"actions,omitempty"`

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
	// interval between pushes, as a duration such as 8h0m0s.
	// +optional
	Interval string `json:"interval,omitempty"`
	// remote_url the mirror pushes to.
	// +optional
	RemoteURL string `json:"remote_url,omitempty"`
	// sync_on_commit also pushes after every commit.
	// +optional
	SyncOnCommit bool `json:"sync_on_commit,omitempty"`
	// user_name to authenticate to remote_url with.
	// +optional
	UserName string `json:"user_name,omitempty"`
	// password to authenticate to remote_url with, or a token. It is stored
	// in the Repo.
	// +optional
	Password string `json:"password,omitempty"`
}

// RepoCollaborator is a user with access to a repository.
type RepoCollaborator struct {
	// user is the forge username, which for a User is its metadata.name.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=40
	// +required
	User string `json:"user"`

	// permission the user has: read, write or admin.
	// +kubebuilder:validation:Enum=read;write;admin
	// +kubebuilder:default:=write
	// +optional
	Permission string `json:"permission,omitempty"`
}

// BranchProtection is a branch protection rule.
type BranchProtection struct {
	// rule is the branch name, or a glob such as release/*, the rule
	// protects. It can't change: a new rule is a new entry.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=255
	// +required
	Rule string `json:"rule"`

	// enablePush allows pushing to matching branches. Without it changes
	// land only through pull requests.
	// +optional
	EnablePush bool `json:"enablePush,omitempty"`

	// pushAllowlistUsers limits pushing, when enablePush is set, to these
	// users.
	// +listType=set
	// +kubebuilder:validation:MaxItems=256
	// +kubebuilder:validation:items:MaxLength=40
	// +optional
	PushAllowlistUsers []string `json:"pushAllowlistUsers,omitempty"`

	// pushAllowlistTeams limits pushing, when enablePush is set, to members
	// of these teams of the owning org.
	// +listType=set
	// +kubebuilder:validation:MaxItems=256
	// +kubebuilder:validation:items:MaxLength=255
	// +optional
	PushAllowlistTeams []string `json:"pushAllowlistTeams,omitempty"`

	// requiredApprovals is the number of approving reviews a pull request
	// needs to merge.
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=100
	// +optional
	RequiredApprovals int64 `json:"requiredApprovals,omitempty"`

	// enableStatusCheck requires statusCheckContexts to pass before merging.
	// +optional
	EnableStatusCheck bool `json:"enableStatusCheck,omitempty"`

	// statusCheckContexts are the commit status contexts, or globs, that
	// must pass.
	// +listType=set
	// +kubebuilder:validation:MaxItems=64
	// +kubebuilder:validation:items:MaxLength=255
	// +optional
	StatusCheckContexts []string `json:"statusCheckContexts,omitempty"`

	// dismissStaleApprovals dismisses approvals when new commits are pushed.
	// +optional
	DismissStaleApprovals bool `json:"dismissStaleApprovals,omitempty"`

	// blockOnRejectedReviews blocks merging while a review requests changes.
	// +optional
	BlockOnRejectedReviews bool `json:"blockOnRejectedReviews,omitempty"`

	// blockOnOutdatedBranch blocks merging a pull request behind its base.
	// +optional
	BlockOnOutdatedBranch bool `json:"blockOnOutdatedBranch,omitempty"`

	// requireSignedCommits rejects unsigned or unverified commits.
	// +optional
	RequireSignedCommits bool `json:"requireSignedCommits,omitempty"`

	// protectedFilePatterns are semicolon-separated globs of files that
	// can't be changed by a push, even when pushing is allowed.
	// +kubebuilder:validation:MaxLength=1024
	// +optional
	ProtectedFilePatterns string `json:"protectedFilePatterns,omitempty"`
}

// DeployKey is an SSH key with access to one repository.
// +kubebuilder:validation:XValidation:rule="has(self.publicKey) != has(self.publicKeySecretRef)",message="set one of publicKey and publicKeySecretRef"
type DeployKey struct {
	// title of the key in the forge.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=50
	// +required
	Title string `json:"title"`

	// readOnly keeps the key from pushing. Defaults to true.
	// +optional
	ReadOnly *bool `json:"readOnly,omitempty"`

	// publicKey is the key in OpenSSH authorized_keys format.
	// +kubebuilder:validation:MaxLength=16384
	// +optional
	PublicKey string `json:"publicKey,omitempty"`

	// publicKeySecretRef is the key of a Secret, in the same namespace,
	// holding the public key, such as one written next to its private key.
	// +optional
	PublicKeySecretRef *corev1.SecretKeySelector `json:"publicKeySecretRef,omitempty"`
}

// Label is an issue and pull request label.
type Label struct {
	// name of the label.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=50
	// +required
	Name string `json:"name"`

	// color of the label, as a hex RGB value such as #ee0701.
	// +kubebuilder:validation:Pattern=`^#?[0-9a-fA-F]{6}$`
	// +kubebuilder:validation:MaxLength=7
	// +required
	Color string `json:"color"`

	// description of the label.
	// +kubebuilder:validation:MaxLength=200
	// +optional
	Description string `json:"description,omitempty"`

	// exclusive makes the label exclusive within its scope: an issue can
	// have one label named scope/*.
	// +optional
	Exclusive bool `json:"exclusive,omitempty"`
}

// RepoManagedStatus records what the operator created in the forge for a
// repository, so it can remove what the spec drops.
type RepoManagedStatus struct {
	// topics the operator set.
	// +listType=set
	// +kubebuilder:validation:MaxItems=25
	// +kubebuilder:validation:items:MaxLength=35
	// +optional
	Topics []string `json:"topics,omitempty"`

	// collaborators the operator added.
	// +listType=set
	// +kubebuilder:validation:MaxItems=256
	// +kubebuilder:validation:items:MaxLength=40
	// +optional
	Collaborators []string `json:"collaborators,omitempty"`

	// branchProtections are the rules the operator created.
	// +listType=set
	// +kubebuilder:validation:MaxItems=64
	// +kubebuilder:validation:items:MaxLength=255
	// +optional
	BranchProtections []string `json:"branchProtections,omitempty"`

	// deployKeys are the titles of the keys the operator created.
	// +listType=set
	// +kubebuilder:validation:MaxItems=64
	// +kubebuilder:validation:items:MaxLength=50
	// +optional
	DeployKeys []string `json:"deployKeys,omitempty"`

	// webhooks the operator created.
	// +listType=map
	// +listMapKey=url
	// +kubebuilder:validation:MaxItems=64
	// +optional
	Webhooks []WebhookStatus `json:"webhooks,omitempty"`

	// labels the operator created.
	// +listType=set
	// +kubebuilder:validation:MaxItems=256
	// +kubebuilder:validation:items:MaxLength=50
	// +optional
	Labels []string `json:"labels,omitempty"`
}

// RepoStatus is the observed state of a Repo.
type RepoStatus struct {
	// provisioned is true once the repository exists in the forge.
	// It is deprecated in favour of the Ready condition: it is still set,
	// and will be removed in a later release.
	// +optional
	Provisioned bool `json:"provisioned,omitempty"`

	// managed records the topics, collaborators, branch protections,
	// deploy keys, webhooks and labels the operator created.
	// +optional
	Managed *RepoManagedStatus `json:"managed,omitempty"`

	// actions records the Actions secrets and variables the operator
	// created.
	// +optional
	Actions *ActionsStatus `json:"actions,omitempty"`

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

// Repo is a repository owned by a User or Org. Deleting it deletes the
// repository.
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

// RepoList is a list of Repos.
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
