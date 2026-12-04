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
// +kubebuilder:validation:XValidation:rule="!has(self.teams) || size(self.teams) == 0 || has(self.org)",message="teams need an org to own the repository"
// +kubebuilder:validation:XValidation:rule="!has(self.user) || !has(self.branchProtections) || self.branchProtections.all(b, !has(b.pushAllowlistTeams) && !has(b.mergeAllowlistTeams) && !has(b.approvalsAllowlistTeams) && !has(b.forcePushAllowlistTeams) && !has(b.bypassAllowlistTeams))",message="branch protection teams need an org to own the repository"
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
	// push allowlist only applies with enablePush, the force-push
	// allowlist with enableForcePush, and teams only on a repository an
	// org owns.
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

	// settings are the repository's units and pull request merge settings.
	// A setting left unset is left as the forge has it.
	// +optional
	Settings *RepoSettings `json:"settings,omitempty"`

	// teams of the owning org given access to the repository, each with
	// the permission and units the Org gives it. The operator adds the teams the
	// repository doesn't have and removes the ones it added once the spec
	// drops them; teams the forge gave access otherwise, such as ones with
	// includeAllRepos, are left alone. A team that doesn't exist yet
	// leaves Ready False with reason TeamNotFound until the Org creates
	// it. Needs org.
	// +listType=set
	// +kubebuilder:validation:MaxItems=64
	// +kubebuilder:validation:items:MinLength=1
	// +kubebuilder:validation:items:MaxLength=255
	// +optional
	Teams []string `json:"teams,omitempty"`

	// user owns the repository. Set user or org.
	// +optional
	User *UserRef `json:"user,omitempty"`
	// org owns the repository. Set user or org.
	// +optional
	Org *OrgRef `json:"org,omitempty"`
}

// RepoSettings are a repository's units and pull request merge settings.
// The operator compares each one it sets with what the forge reports and
// edits only those that differ. The pull request settings apply while
// pull requests are enabled, and projectsMode while projects are.
// +kubebuilder:validation:XValidation:rule="!has(self.hasPullRequests) || self.hasPullRequests || !(has(self.allowMergeCommits) || has(self.allowRebase) || has(self.allowRebaseExplicit) || has(self.allowSquashMerge) || has(self.allowFastForwardOnlyMerge) || has(self.allowManualMerge) || has(self.autodetectManualMerge) || has(self.allowRebaseUpdate) || has(self.defaultMergeStyle) || has(self.defaultUpdateStyle) || has(self.defaultDeleteBranchAfterMerge) || has(self.defaultAllowMaintainerEdit) || has(self.ignoreWhitespaceConflicts))",message="pull request settings need hasPullRequests"
// +kubebuilder:validation:XValidation:rule="!has(self.hasProjects) || self.hasProjects || !has(self.projectsMode)",message="projectsMode needs hasProjects"
// +kubebuilder:validation:XValidation:rule="!has(self.defaultMergeStyle) || !((self.defaultMergeStyle == 'merge' && has(self.allowMergeCommits) && !self.allowMergeCommits) || (self.defaultMergeStyle == 'rebase' && has(self.allowRebase) && !self.allowRebase) || (self.defaultMergeStyle == 'rebase-merge' && has(self.allowRebaseExplicit) && !self.allowRebaseExplicit) || (self.defaultMergeStyle == 'squash' && has(self.allowSquashMerge) && !self.allowSquashMerge) || (self.defaultMergeStyle == 'fast-forward-only' && has(self.allowFastForwardOnlyMerge) && !self.allowFastForwardOnlyMerge) || (self.defaultMergeStyle == 'manually-merged' && has(self.allowManualMerge) && !self.allowManualMerge))",message="defaultMergeStyle must be a merge style the settings allow"
// +kubebuilder:validation:XValidation:rule="!has(self.defaultUpdateStyle) || self.defaultUpdateStyle != 'rebase' || !has(self.allowRebaseUpdate) || self.allowRebaseUpdate",message="defaultUpdateStyle rebase needs allowRebaseUpdate"
type RepoSettings struct {
	// hasIssues enables the issue tracker.
	// +optional
	HasIssues *bool `json:"hasIssues,omitempty"`
	// hasWiki enables the wiki.
	// +optional
	HasWiki *bool `json:"hasWiki,omitempty"`
	// hasPullRequests enables pull requests.
	// +optional
	HasPullRequests *bool `json:"hasPullRequests,omitempty"`
	// hasProjects enables projects.
	// +optional
	HasProjects *bool `json:"hasProjects,omitempty"`
	// hasReleases enables releases.
	// +optional
	HasReleases *bool `json:"hasReleases,omitempty"`
	// hasPackages enables packages.
	// +optional
	HasPackages *bool `json:"hasPackages,omitempty"`
	// hasActions enables Actions.
	// +optional
	HasActions *bool `json:"hasActions,omitempty"`

	// projectsMode is which projects the repository shows: all, repo
	// (the repository's own) or owner (its owner's). Gitea only: Forgejo
	// has no such setting, and setting it there leaves Ready False.
	// +kubebuilder:validation:Enum=all;repo;owner
	// +optional
	ProjectsMode string `json:"projectsMode,omitempty"`

	// allowMergeCommits allows merging pull requests with a merge commit.
	// +optional
	AllowMergeCommits *bool `json:"allowMergeCommits,omitempty"`
	// allowRebase allows rebasing pull requests onto the base branch.
	// +optional
	AllowRebase *bool `json:"allowRebase,omitempty"`
	// allowRebaseExplicit allows rebasing then creating a merge commit.
	// +optional
	AllowRebaseExplicit *bool `json:"allowRebaseExplicit,omitempty"`
	// allowSquashMerge allows squashing pull requests into one commit.
	// +optional
	AllowSquashMerge *bool `json:"allowSquashMerge,omitempty"`
	// allowFastForwardOnlyMerge allows merging only by fast-forwarding.
	// +optional
	AllowFastForwardOnlyMerge *bool `json:"allowFastForwardOnlyMerge,omitempty"`
	// allowManualMerge allows marking a pull request as merged by hand.
	// Forgejo doesn't report it, so there it is sent only when the spec
	// changes it.
	// +optional
	AllowManualMerge *bool `json:"allowManualMerge,omitempty"`
	// autodetectManualMerge marks a pull request merged once its commits
	// reach the base branch. Forgejo doesn't report it, so there it is sent
	// only when the spec changes it.
	// +optional
	AutodetectManualMerge *bool `json:"autodetectManualMerge,omitempty"`
	// allowRebaseUpdate allows updating a pull request's branch by
	// rebasing it.
	// +optional
	AllowRebaseUpdate *bool `json:"allowRebaseUpdate,omitempty"`

	// defaultMergeStyle is the merge style offered first. It must be one
	// the settings allow.
	// +kubebuilder:validation:Enum=merge;rebase;rebase-merge;squash;fast-forward-only;manually-merged
	// +optional
	DefaultMergeStyle string `json:"defaultMergeStyle,omitempty"`
	// defaultUpdateStyle is how a pull request's branch is updated by
	// default: merge or rebase.
	// +kubebuilder:validation:Enum=merge;rebase
	// +optional
	DefaultUpdateStyle string `json:"defaultUpdateStyle,omitempty"`
	// defaultDeleteBranchAfterMerge deletes a pull request's branch once it
	// is merged, by default.
	// +optional
	DefaultDeleteBranchAfterMerge *bool `json:"defaultDeleteBranchAfterMerge,omitempty"`
	// defaultAllowMaintainerEdit lets maintainers edit new pull requests'
	// branches, by default.
	// +optional
	DefaultAllowMaintainerEdit *bool `json:"defaultAllowMaintainerEdit,omitempty"`
	// ignoreWhitespaceConflicts ignores whitespace when checking pull
	// requests for conflicts.
	// +optional
	IgnoreWhitespaceConflicts *bool `json:"ignoreWhitespaceConflicts,omitempty"`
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
// +kubebuilder:validation:XValidation:rule="!has(self.enableForcePush) || !self.enableForcePush || (has(self.enablePush) && self.enablePush)",message="enableForcePush needs enablePush"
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

	// pushAllowlistDeployKeys also lets deploy keys with write access
	// push, when enablePush is set. With no allowlisted users or teams,
	// only deploy keys can push.
	// +optional
	PushAllowlistDeployKeys bool `json:"pushAllowlistDeployKeys,omitempty"`

	// enableForcePush allows force-pushing to matching branches, for those
	// who may push. It needs enablePush. Gitea only, like the force-push
	// allowlist: setting them on Forgejo leaves Ready False.
	// +optional
	EnableForcePush bool `json:"enableForcePush,omitempty"`

	// forcePushAllowlistUsers limits force-pushing, when enableForcePush is
	// set, to these users.
	// +listType=set
	// +kubebuilder:validation:MaxItems=256
	// +kubebuilder:validation:items:MaxLength=40
	// +optional
	ForcePushAllowlistUsers []string `json:"forcePushAllowlistUsers,omitempty"`

	// forcePushAllowlistTeams limits force-pushing, when enableForcePush is
	// set, to members of these teams of the owning org.
	// +listType=set
	// +kubebuilder:validation:MaxItems=256
	// +kubebuilder:validation:items:MaxLength=255
	// +optional
	ForcePushAllowlistTeams []string `json:"forcePushAllowlistTeams,omitempty"`

	// forcePushAllowlistDeployKeys also lets deploy keys with write access
	// force-push, when enableForcePush is set.
	// +optional
	ForcePushAllowlistDeployKeys bool `json:"forcePushAllowlistDeployKeys,omitempty"`

	// mergeAllowlistUsers limits merging pull requests to these users.
	// The merge allowlist is on while it or mergeAllowlistTeams lists
	// anyone.
	// +listType=set
	// +kubebuilder:validation:MaxItems=256
	// +kubebuilder:validation:items:MaxLength=40
	// +optional
	MergeAllowlistUsers []string `json:"mergeAllowlistUsers,omitempty"`

	// mergeAllowlistTeams limits merging pull requests to members of these
	// teams of the owning org.
	// +listType=set
	// +kubebuilder:validation:MaxItems=256
	// +kubebuilder:validation:items:MaxLength=255
	// +optional
	MergeAllowlistTeams []string `json:"mergeAllowlistTeams,omitempty"`

	// bypassAllowlistUsers can merge and push past the rule's status
	// checks, required approvals and protected files. Gitea only, like
	// bypassAllowlistTeams: setting them on Forgejo leaves Ready False.
	// +listType=set
	// +kubebuilder:validation:MaxItems=256
	// +kubebuilder:validation:items:MaxLength=40
	// +optional
	BypassAllowlistUsers []string `json:"bypassAllowlistUsers,omitempty"`

	// bypassAllowlistTeams are teams of the owning org whose members can
	// bypass the rule, as bypassAllowlistUsers can.
	// +listType=set
	// +kubebuilder:validation:MaxItems=256
	// +kubebuilder:validation:items:MaxLength=255
	// +optional
	BypassAllowlistTeams []string `json:"bypassAllowlistTeams,omitempty"`

	// requiredApprovals is the number of approving reviews a pull request
	// needs to merge.
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=100
	// +optional
	RequiredApprovals int64 `json:"requiredApprovals,omitempty"`

	// approvalsAllowlistUsers limits the approvals that count towards
	// requiredApprovals to these users'. Approvals count from anyone with
	// write access while neither it nor approvalsAllowlistTeams lists
	// anyone.
	// +listType=set
	// +kubebuilder:validation:MaxItems=256
	// +kubebuilder:validation:items:MaxLength=40
	// +optional
	ApprovalsAllowlistUsers []string `json:"approvalsAllowlistUsers,omitempty"`

	// approvalsAllowlistTeams limits the approvals that count towards
	// requiredApprovals to members of these teams of the owning org.
	// +listType=set
	// +kubebuilder:validation:MaxItems=256
	// +kubebuilder:validation:items:MaxLength=255
	// +optional
	ApprovalsAllowlistTeams []string `json:"approvalsAllowlistTeams,omitempty"`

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

	// blockOnOfficialReviewRequests blocks merging while a review is
	// requested from an official reviewer.
	// +optional
	BlockOnOfficialReviewRequests bool `json:"blockOnOfficialReviewRequests,omitempty"`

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

	// unprotectedFilePatterns are semicolon-separated globs of files that
	// may be changed by a push even when pushing is otherwise refused.
	// +kubebuilder:validation:MaxLength=1024
	// +optional
	UnprotectedFilePatterns string `json:"unprotectedFilePatterns,omitempty"`

	// priority orders the rules that match a branch: the one with the
	// lowest priority applies. Unset leaves the forge's order. Gitea only:
	// setting it on Forgejo leaves Ready False.
	// +kubebuilder:validation:Minimum=0
	// +optional
	Priority *int64 `json:"priority,omitempty"`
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

	// teams the operator gave access to the repository.
	// +listType=set
	// +kubebuilder:validation:MaxItems=64
	// +kubebuilder:validation:items:MaxLength=255
	// +optional
	Teams []string `json:"teams,omitempty"`

	// unreportedSettings is a hash of the settings the forge accepts but
	// doesn't report back, such as Forgejo's allowManualMerge, as last
	// sent; they are sent again when it changes.
	// +kubebuilder:validation:MaxLength=64
	// +optional
	UnreportedSettings string `json:"unreportedSettings,omitempty"`
}

// RepoStatus is the observed state of a Repo.
type RepoStatus struct {
	// provisioned is true once the repository exists in the forge.
	// It is deprecated in favour of the Ready condition: it is still set,
	// and will be removed in a later release.
	// +optional
	Provisioned bool `json:"provisioned,omitempty"`

	// managed records the topics, collaborators, branch protections,
	// deploy keys, webhooks, labels and teams the operator created.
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
