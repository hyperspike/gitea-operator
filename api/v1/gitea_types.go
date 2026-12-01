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

// EDIT THIS FILE!  THIS IS SCAFFOLDING FOR YOU TO OWN!
// NOTE: json tags are required.  Any new fields you add must have json tags for the fields to be serialized.

// GiteaSpec defines the desired state of Gitea
type GiteaSpec struct {
	// Important: Run "make" to regenerate code after modifying this file

	// Ingress for external access
	Ingress IngressSpec `json:"ingress,omitempty"`

	// Object Storage for Gitea
	ObjectStorage *ObjectSpec `json:"objectStorage,omitempty"`

	// Create a LoadBalancer Service named <name>-ssh exposing git-over-SSH on
	// port 22. SSH is always available in-cluster on the main Service.
	ExternalSSH bool `json:"externalSSH,omitempty"`

	// Hostname advertised in SSH clone URLs, when different from the ingress
	// host (e.g. a DNS name pointing at the SSH LoadBalancer).
	SSHHostname string `json:"sshHostname,omitempty"`

	// Settings for the SSH LoadBalancer Service created by externalSSH.
	// +optional
	SSHService *SSHServiceSpec `json:"sshService,omitempty"`

	// NodeSelector constrains the Gitea pod to nodes with these labels, e.g.
	// to pin an instance to nodes with public IPs.
	// +optional
	NodeSelector map[string]string `json:"nodeSelector,omitempty"`

	// Tolerations for the Gitea pod.
	// +optional
	Tolerations []corev1.Toleration `json:"tolerations,omitempty"`

	// Affinity for the Gitea pod.
	// +optional
	Affinity *corev1.Affinity `json:"affinity,omitempty"`

	// enable rootless mode, disable for minikube
	// +kubebuilder:default:=false
	Rootless bool `json:"rootless,omitempty"`

	// enable prometheus integrations
	// +kubebuilder:default:=false
	Prometheus bool `json:"prometheus,omitempty"`

	// Additional Prometheus Labels
	PrometheusLabels map[string]string `json:"prometheusLabels,omitempty"`

	// Override the operator set image
	// +kubebuilder:default:="gitea/gitea:1.26.2"
	Image string `json:"image,omitempty"`

	// Use Valkey
	// +kubebuilder:default:=false
	Valkey bool `json:"valkey,omitempty"`

	// Use TLS
	// +kubebuilder:default:=false
	TLS bool `json:"tls,omitempty"`

	// TLS Cert-manager Issuer
	CertIssuer string `json:"certIssuer,omitempty"`

	// Cert-Manger Cluster Issuer Kind
	// +kubebuilder:default:="ClusterIssuer"
	// +kubebuilder:validation:Enum=ClusterIssuer;Issuer
	CertIssuerType string `json:"certIssuerType,omitempty"`

	ClusterDomain string `json:"clusterDomain,omitempty"`

	// Postgres Configuration
	Postgres PostgresSpec `json:"postgres,omitempty"`
}

type PostgresSpec struct {
	// Postgres Provider
	// +kubebuilder:default:="zalando"
	// +kubebuilder:validation:Enum=zalando;cnpg
	Provider string `json:"provider,omitempty"`
}

type ObjectSpec struct {
	// Object Storage Type
	// +kubebuilder:default:="minio"
	// +kubebuilder:validation:Enum=minio;gcs;s3
	Type string `json:"type,omitempty"`

	// Object Storage Endpoint
	Endpoint string `json:"endpoint,omitempty"`

	// Object Cloud Provider Region
	Region string `json:"region,omitempty"`
}

// SSHServiceSpec configures the LoadBalancer Service that exposes SSH.
type SSHServiceSpec struct {
	// Annotations added to the Service, e.g. to request a specific address
	// from MetalLB or a cloud load balancer.
	// +optional
	Annotations map[string]string `json:"annotations,omitempty"`

	// LoadBalancerClass selects the load balancer implementation. It can only
	// be set when the Service is created.
	// +optional
	LoadBalancerClass *string `json:"loadBalancerClass,omitempty"`

	// LoadBalancerIP requests a specific IP from load balancers that support
	// it, giving the instance a stable public address.
	// +optional
	LoadBalancerIP string `json:"loadBalancerIP,omitempty"`

	// LoadBalancerSourceRanges restricts which client CIDRs can reach SSH.
	// +optional
	LoadBalancerSourceRanges []string `json:"loadBalancerSourceRanges,omitempty"`

	// ExternalTrafficPolicy of the Service. Local preserves client source IPs
	// and only routes to nodes running Gitea.
	// +kubebuilder:validation:Enum=Cluster;Local
	// +optional
	ExternalTrafficPolicy corev1.ServiceExternalTrafficPolicy `json:"externalTrafficPolicy,omitempty"`
}

type IngressSpec struct {
	// External Hostname of the instance
	// +kubebuilder:example:=git.local
	Host string `json:"host,omitempty"`

	// Ingress Annotations
	Annotations map[string]string `json:"annotations,omitempty"`
}

// GiteaStatus defines the observed state of Gitea
type GiteaStatus struct {
	// INSERT ADDITIONAL STATUS FIELD - define observed state of cluster
	// Important: Run "make" to regenerate code after modifying this file
	Conditions []metav1.Condition `json:"conditions,omitempty" patchStrategy:"merge" patchMergeKey:"type" protobuf:"bytes,1,rep,name=conditions"`
	Ready      bool               `json:"ready"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status

// Gitea is the Schema for the gitea API
// +kubebuilder:printcolumn:name="Ready",type="boolean",JSONPath=`.status.ready`
// +kubebuilder:printcolumn:name="Age",type="date",JSONPath=".metadata.creationTimestamp"
// +kubebuilder:printcolumn:name="Hostname",type="string",priority=1,JSONPath=".spec.hostname"
// +kubebuilder:printcolumn:name="Rootless",type="boolean",priority=1,JSONPath=".spec.rootless"
// +kubebuilder:printcolumn:name="Image",type="string",priority=1,JSONPath=".spec.image"
type Gitea struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   GiteaSpec   `json:"spec,omitempty"`
	Status GiteaStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// GiteaList contains a list of Gitea
type GiteaList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Gitea `json:"items"`
}
