package v1

import (
	corev1 "k8s.io/api/core/v1"
)

// InstanceType refers to a Gitea.
type InstanceType struct {
	// name of the Gitea.
	// +required
	Name string `json:"name"`
	// namespace of the Gitea. Defaults to the referring object's namespace.
	// +optional
	Namespace string `json:"namespace,omitempty"`
	// labels is not read.
	// +optional
	Labels map[string]string `json:"labels,omitempty"`
}

// UserRef refers to a User.
type UserRef struct {
	// name of the User.
	// +required
	Name string `json:"name"`
	// namespace of the User. Defaults to the referring object's namespace.
	// +optional
	Namespace string `json:"namespace,omitempty"`
	// labels is not read.
	// +optional
	Labels map[string]string `json:"labels,omitempty"`
}

// OrgRef refers to an Org.
type OrgRef struct {
	// name of the Org.
	// +required
	Name string `json:"name"`
	// namespace of the Org. Defaults to the referring object's namespace.
	// +optional
	Namespace string `json:"namespace,omitempty"`
	// labels is not read.
	// +optional
	Labels map[string]string `json:"labels,omitempty"`
}

// ActionsSpec sets the Actions secrets and variables of a repository, org or
// user. The operator removes the secrets it wrote and the variables it
// created once the spec drops them. A variable that was already there is
// updated to the spec's value but left in place once the spec drops it.
type ActionsSpec struct {
	// secrets are Actions secrets, each read from a key of a Secret in the
	// same namespace. The forge never returns a secret's value, so the
	// operator writes it again whenever the Kubernetes Secret changes.
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=100
	// +optional
	Secrets []ActionsSecret `json:"secrets,omitempty"`

	// variables are Actions variables.
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=100
	// +optional
	Variables []ActionsVariable `json:"variables,omitempty"`
}

// ActionsSecret is an Actions secret whose value comes from a Kubernetes
// Secret.
type ActionsSecret struct {
	// name of the secret in the forge. Letters, digits and underscores, not
	// starting with a digit, GITEA_ or GITHUB_.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=255
	// +kubebuilder:validation:Pattern=`^[a-zA-Z_][a-zA-Z0-9_]*$`
	// +kubebuilder:validation:XValidation:rule="!self.upperAscii().startsWith('GITEA_') && !self.upperAscii().startsWith('GITHUB_')",message="names starting with GITEA_ or GITHUB_ are reserved"
	// +required
	Name string `json:"name"`

	// secretKeyRef is the key of a Secret, in the same namespace, holding
	// the value.
	// +required
	SecretKeyRef corev1.SecretKeySelector `json:"secretKeyRef"`
}

// ActionsVariable is an Actions variable.
type ActionsVariable struct {
	// name of the variable in the forge. Letters, digits and underscores,
	// not starting with a digit, GITEA_ or GITHUB_.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=255
	// +kubebuilder:validation:Pattern=`^[a-zA-Z_][a-zA-Z0-9_]*$`
	// +kubebuilder:validation:XValidation:rule="!self.upperAscii().startsWith('GITEA_') && !self.upperAscii().startsWith('GITHUB_')",message="names starting with GITEA_ or GITHUB_ are reserved"
	// +required
	Name string `json:"name"`

	// value of the variable. The forge doesn't accept an empty one.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=65536
	// +required
	Value string `json:"value"`
}

// ActionsStatus records the Actions secrets and variables the operator
// created, so it can remove the ones the spec drops.
type ActionsStatus struct {
	// secrets the operator wrote, with the version of the Kubernetes Secret
	// each was written from.
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=100
	// +optional
	Secrets []ActionsSecretStatus `json:"secrets,omitempty"`

	// variables the operator created.
	// +listType=set
	// +kubebuilder:validation:MaxItems=100
	// +kubebuilder:validation:items:MaxLength=255
	// +optional
	Variables []string `json:"variables,omitempty"`
}

// ActionsSecretStatus is an Actions secret the operator wrote.
type ActionsSecretStatus struct {
	// name of the secret in the forge.
	// +kubebuilder:validation:MaxLength=255
	// +required
	Name string `json:"name"`

	// source identifies the Kubernetes Secret, its resourceVersion and the
	// key the value was written from. The secret is written again when it
	// changes. It holds nothing derived from the value.
	// +kubebuilder:validation:MaxLength=512
	// +optional
	Source string `json:"source,omitempty"`
}

// Webhook is a forge webhook. The operator matches it to the forge's hooks
// by url. A hook already there with the same url and type is adopted, so a
// lost status doesn't duplicate hooks, and from then on is treated as one
// the operator created. The operator removes the hooks it created or
// adopted once the spec drops them; other hooks, such as a CI system's, are
// left alone.
type Webhook struct {
	// url the forge delivers events to.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=2048
	// +kubebuilder:validation:Pattern=`^https?://`
	// +required
	URL string `json:"url"`

	// type of the webhook: the payload format the receiver expects. forgejo
	// is Forgejo's own. Types that need settings beyond the url, such as
	// slack and matrix, aren't offered. Changing it replaces the hook.
	// +kubebuilder:validation:Enum=gitea;forgejo;gogs;discord;dingtalk;telegram;msteams;feishu;wechatwork
	// +kubebuilder:default:=gitea
	// +optional
	Type string `json:"type,omitempty"`

	// contentType of the payload for gitea, forgejo and gogs hooks.
	// +kubebuilder:validation:Enum=json;form
	// +kubebuilder:default:=json
	// +optional
	ContentType string `json:"contentType,omitempty"`

	// events that trigger the hook, such as push, pull_request, issues,
	// release or create. Defaults to push.
	// +listType=set
	// +kubebuilder:validation:MaxItems=64
	// +kubebuilder:validation:items:MaxLength=64
	// +optional
	Events []string `json:"events,omitempty"`

	// branchFilter is a glob of the branches whose push, create and delete
	// events trigger the hook. Empty means every branch.
	// +kubebuilder:validation:MaxLength=1024
	// +optional
	BranchFilter string `json:"branchFilter,omitempty"`

	// active delivers events. Defaults to true.
	// +optional
	Active *bool `json:"active,omitempty"`

	// secretRef is the key of a Secret, in the same namespace, holding the
	// secret the forge signs payloads with. A change to it is written to
	// the hook.
	// +optional
	SecretRef *corev1.SecretKeySelector `json:"secretRef,omitempty"`
}

// WebhookStatus is a webhook the operator created.
type WebhookStatus struct {
	// url of the webhook, as in the spec.
	// +kubebuilder:validation:MaxLength=2048
	// +required
	URL string `json:"url"`

	// id of the hook in the forge.
	// +required
	ID int64 `json:"id"`

	// applied identifies the spec and secret version last written to the
	// hook. It holds nothing derived from the secret.
	// +kubebuilder:validation:MaxLength=512
	// +optional
	Applied string `json:"applied,omitempty"`
}
