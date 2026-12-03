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

// UserSpec defines the desired state of User
type UserSpec struct {
	// email is the user's email address.
	// +kubebuilder:validation:MinLength=3
	// +kubebuilder:validation:MaxLength=254
	// +kubebuilder:validation:Pattern=`^[^@\s]+@[^@\s]+$`
	// +required
	Email string `json:"email"`

	// fullName is the user's display name.
	// +kubebuilder:validation:MaxLength=100
	// +optional
	FullName string `json:"fullName,omitempty"`

	// sendNotify emails the user when the account is created.
	// +kubebuilder:default:=false
	// +optional
	SendNotify bool `json:"sendNotify,omitempty"`

	// sourceId is the ID of the login source the user signs in with, when
	// not the forge's own passwords.
	// +kubebuilder:validation:Minimum=0
	// +optional
	SourceId int64 `json:"sourceId,omitempty"`

	// loginName is the user's name at the login source. Defaults to
	// metadata.name.
	// +kubebuilder:validation:MaxLength=255
	// +optional
	LoginName string `json:"loginName,omitempty"`

	// visibility is not read.
	// +optional
	Visibility string `json:"visibility,omitempty"`

	// admin makes the user a site administrator.
	// +optional
	Admin bool `json:"admin,omitempty"`

	// password is the Secret key holding the user's password, read when the
	// account is created. If the Secret doesn't exist the operator creates it
	// with a random password. The name defaults to "<user>-password" and the
	// key to "password".
	// +optional
	Password corev1.SecretKeySelector `json:"password,omitempty"`

	// sshkeys are public SSH keys added to the account.
	// +listType=atomic
	// +optional
	SSHkeys []string `json:"sshkeys,omitempty"`

	// instance is the Gitea to create the user in.
	// +required
	Instance InstanceType `json:"instance"`
}

// UserStatus defines the observed state of User
type UserStatus struct {
	// provisioned is true once the user exists in the forge.
	// It is deprecated in favour of the Ready condition: it is still set,
	// and will be removed in a later release.
	// +optional
	Provisioned bool `json:"provisioned,omitempty"`

	// conditions report the user's state. "Ready" is True once the account exists in the forge and matches the spec,
	// and False, with a reason, while it waits for its Gitea instance or
	// the last attempt failed.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status

// User is the Schema for the users API
// +kubebuilder:printcolumn:name="Ready",type="string",JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Reason",type="string",priority=1,JSONPath=`.status.conditions[?(@.type=="Ready")].reason`
// +kubebuilder:printcolumn:name="Age",type="date",JSONPath=".metadata.creationTimestamp"
type User struct {
	metav1.TypeMeta `json:",inline"`
	// metadata is the standard object metadata.
	// +optional
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// spec is the desired state of the User.
	// +optional
	Spec UserSpec `json:"spec,omitempty"`
	// status is the observed state of the User.
	// +optional
	Status UserStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// UserList contains a list of User
type UserList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	// items is the list of Users.
	// +required
	Items []User `json:"items"`
}
