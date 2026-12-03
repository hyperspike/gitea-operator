package v1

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
