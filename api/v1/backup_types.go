/*
Copyright 2026.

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

// BackupSpec names the instance to back up.
type BackupSpec struct {
	// instance is the Gitea to back up. It must be in the Backup's namespace
	// and have spec.backup set.
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="instance is immutable"
	// +required
	// +kubebuilder:validation:XValidation:rule="!has(self.connection)",message="Backups are managed inside the forge's pod, so need a Gitea the operator deploys"
	// +kubebuilder:validation:XValidation:rule="has(self.name)",message="instance needs a name"
	Instance InstanceType `json:"instance"`
}

// BackupPhase is where a Backup is in its life.
// +kubebuilder:validation:Enum=Pending;Running;Completed;Failed
type BackupPhase string

const (
	// BackupPending: the destination is chosen and the instance's anvil
	// sidecar hasn't started writing.
	BackupPending BackupPhase = "Pending"
	// BackupRunning: anvil is writing the backup.
	BackupRunning BackupPhase = "Running"
	// BackupCompleted: every part and the manifest are written.
	BackupCompleted BackupPhase = "Completed"
	// BackupFailed: the backup can't be or wasn't finished; message says why.
	BackupFailed BackupPhase = "Failed"
)

// BackupDestination is where a backup's files are. It holds everything needed
// to find them again, so a Backup can be restored or deleted after its Gitea
// is gone.
type BackupDestination struct {
	// type of object storage: s3, gcs or azure.
	// +required
	Type string `json:"type"`
	// endpoint of the object storage. For azure it is the URL of the bucket's
	// blob container, derived from bucket when empty.
	// +optional
	Endpoint string `json:"endpoint,omitempty"`
	// region of the bucket.
	// +optional
	Region string `json:"region,omitempty"`
	// bucket the backup is written to.
	// +required
	Bucket string `json:"bucket"`
	// path is the prefix of the backup's files in the bucket, ending in "/".
	// +required
	Path string `json:"path"`
}

// BackupStatus is the progress and result of a Backup.
type BackupStatus struct {
	// phase is Pending, Running, Completed or Failed.
	// +optional
	Phase BackupPhase `json:"phase,omitempty"`

	// message explains the phase, e.g. why the backup failed.
	// +optional
	Message string `json:"message,omitempty"`

	// destination is where the backup is written, set when the Backup is
	// accepted.
	// +optional
	Destination *BackupDestination `json:"destination,omitempty"`

	// forge is the image of the forge the backup was taken from, e.g.
	// "gitea/gitea:1.27.3". A backup restores into the same forge, at that
	// version or newer.
	// +optional
	Forge string `json:"forge,omitempty"`

	// startedAt is when anvil started writing the backup.
	// +optional
	StartedAt *metav1.Time `json:"startedAt,omitempty"`

	// completedAt is when the backup completed or failed.
	// +optional
	CompletedAt *metav1.Time `json:"completedAt,omitempty"`

	// size is the total size of the backup's files, in bytes, compressed.
	// +optional
	Size int64 `json:"size,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status

// Backup is one backup of a Gitea instance: its database, configuration, data
// directory, repositories and object storage, written by the instance's anvil
// sidecar to the instance's backup bucket. The operator creates them on
// spec.backup.schedule; create one yourself for an on-demand backup.
// Deleting a Backup deletes its files.
// +kubebuilder:printcolumn:name="Instance",type="string",JSONPath=`.spec.instance.name`
// +kubebuilder:printcolumn:name="Phase",type="string",JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="Size",type="integer",JSONPath=`.status.size`
// +kubebuilder:printcolumn:name="Completed",type="date",JSONPath=`.status.completedAt`
// +kubebuilder:printcolumn:name="Age",type="date",JSONPath=".metadata.creationTimestamp"
// +kubebuilder:printcolumn:name="Forge",type="string",priority=1,JSONPath=`.status.forge`
type Backup struct {
	metav1.TypeMeta `json:",inline"`

	// metadata is the standard object metadata.
	// +optional
	metav1.ObjectMeta `json:"metadata,omitempty,omitzero"`

	// spec names the instance to back up.
	// +required
	Spec BackupSpec `json:"spec"`

	// status is the observed state of the Backup.
	// +optional
	Status BackupStatus `json:"status,omitempty,omitzero"`
}

// +kubebuilder:object:root=true

// BackupList is a list of Backups.
type BackupList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	// items is the list of Backups.
	// +required
	Items []Backup `json:"items"`
}
