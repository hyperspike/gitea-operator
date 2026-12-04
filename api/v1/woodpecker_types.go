/*
Copyright 2026 Dan Molik.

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
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"
)

// WoodpeckerSpec is the desired state of a Woodpecker CI server.
// +kubebuilder:validation:XValidation:rule="has(self.instance) != has(self.org)",message="set exactly one of instance and org"
// +kubebuilder:validation:XValidation:rule="!has(self.grpc) || self.url.split('/')[2].split(':')[0].lowerAscii() != self.grpc.host",message="grpc.host must differ from url's host"
type WoodpeckerSpec struct {
	// instance is the Gitea whose users sign in to Woodpecker and whose
	// repositories it builds. It must be one the operator deploys, with the
	// cnpg Postgres provider: Woodpecker's database lives on its cluster.
	// +kubebuilder:validation:XValidation:rule="!has(self.connection)",message="Woodpecker needs a Gitea the operator deploys"
	// +kubebuilder:validation:XValidation:rule="has(self.name) && size(self.name) > 0",message="instance needs a name"
	// +optional
	Instance *InstanceType `json:"instance,omitempty"`

	// org limits Woodpecker to one Org: only its members can sign in, and
	// only its repositories can be activated. Woodpecker runs on the org's
	// Gitea, which must meet instance's requirements.
	// +optional
	Org *OrgRef `json:"org,omitempty"`

	// url is Woodpecker's public URL, which users and the forge's webhooks
	// reach it at, such as https://ci.example.com. The forge's OAuth2
	// application redirects to <url>/authorize.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=2048
	// +kubebuilder:validation:Pattern=`^https?://[^/]+/?$`
	// +required
	URL string `json:"url"`

	// image of the Woodpecker server. Defaults to the release the operator
	// is tested with.
	// +kubebuilder:validation:MaxLength=1024
	// +optional
	Image string `json:"image,omitempty"`

	// admins are forge logins that are made Woodpecker admins when they
	// sign in. Woodpecker only grants admin this way; removing a login
	// doesn't take it away.
	// +listType=set
	// +kubebuilder:validation:MaxItems=64
	// +kubebuilder:validation:items:MinLength=1
	// +kubebuilder:validation:items:MaxLength=255
	// +optional
	Admins []string `json:"admins,omitempty"`

	// open lets any forge user sign in and register, or with org, any of
	// its members. Closed, only users who already signed in and admins can.
	// +optional
	Open bool `json:"open,omitempty"`

	// ingress exposes the server's web UI and API at url's host. Unset, no
	// Ingress is created; expose the <name> Service's http port yourself.
	// +optional
	Ingress *WoodpeckerIngress `json:"ingress,omitempty"`

	// resources for the server container.
	// +optional
	Resources *corev1.ResourceRequirements `json:"resources,omitempty"`

	// grpc exposes the server's gRPC port, which agents connect to, outside
	// the cluster at host, port 443, over TLS, for agents in other
	// clusters. The server speaks plain gRPC, so TLS terminates on the
	// Ingress or the Gateway. Unset, agents reach it only in the cluster.
	// +optional
	GRPC *WoodpeckerGRPC `json:"grpc,omitempty"`
}

// WoodpeckerGRPC exposes a Woodpecker server's gRPC port through an Ingress
// or a Gateway API GRPCRoute.
// +kubebuilder:validation:XValidation:rule="has(self.ingress) != has(self.gateway)",message="set exactly one of ingress and gateway"
type WoodpeckerGRPC struct {
	// host is the name agents dial, on port 443 with TLS: set it as their
	// server address, host:443. It must differ from url's host, since gRPC
	// and the web UI are separate backends.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`
	// +kubebuilder:example:=grpc.ci.example.com
	// +required
	Host string `json:"host"`

	// ingress serves host through an Ingress with a gRPC backend. With the
	// nginx class (the default) the operator sets ingress-nginx's
	// backend-protocol annotation; other controllers need their own
	// annotations.
	// +optional
	Ingress *WoodpeckerGRPCIngress `json:"ingress,omitempty"`

	// gateway serves host through a GRPCRoute attached to Gateways that
	// already exist, on an HTTPS listener.
	// +optional
	Gateway *WoodpeckerGRPCGateway `json:"gateway,omitempty"`

	// certificate requests a cert-manager Certificate for host into the
	// Secret <name>-grpc-tls, which the Ingress serves; with gateway,
	// reference it from the listener (certificateRefs), and for Gateways in
	// other namespaces the operator creates a ReferenceGrant allowing it.
	// Unset, the Ingress's Secret, or the listener's certificate, is yours
	// to provide. The issuer defaults to the Gitea's; when it is a private
	// CA, give agents its ca.crt through their caSecretRef.
	// +optional
	Certificate *CertificateIssuerSpec `json:"certificate,omitempty"`
}

// WoodpeckerGRPCIngress is the Ingress for a Woodpecker server's gRPC port.
type WoodpeckerGRPCIngress struct {
	// className is the IngressClass that serves the Ingress. Defaults to
	// "nginx".
	// +kubebuilder:validation:MaxLength=253
	// +optional
	ClassName string `json:"className,omitempty"`

	// annotations added to the Ingress.
	// +optional
	Annotations map[string]string `json:"annotations,omitempty"`
}

// WoodpeckerGRPCGateway is the GRPCRoute for a Woodpecker server's gRPC
// port.
type WoodpeckerGRPCGateway struct {
	// parentRefs are the Gateways, or their HTTPS listeners
	// (sectionName), the GRPCRoute attaches to. A Gateway in another
	// namespace must allow routes from this one.
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=32
	// +listType=atomic
	// +required
	ParentRefs []gwv1.ParentReference `json:"parentRefs"`

	// annotations added to the GRPCRoute.
	// +optional
	Annotations map[string]string `json:"annotations,omitempty"`
}

// WoodpeckerIngress is the Ingress for a Woodpecker server.
type WoodpeckerIngress struct {
	// className is the IngressClass that serves the Ingress. Defaults to
	// "nginx".
	// +kubebuilder:validation:MaxLength=253
	// +optional
	ClassName string `json:"className,omitempty"`

	// annotations added to the Ingress.
	// +optional
	Annotations map[string]string `json:"annotations,omitempty"`

	// certificate requests a cert-manager Certificate for url's host into
	// the Secret <name>-ingress-tls, which the Ingress serves when url is
	// https. Unset, that Secret is yours to provide, for example through
	// cert-manager's ingress-shim annotations. The issuer defaults to the
	// Gitea's.
	// +optional
	Certificate *CertificateIssuerSpec `json:"certificate,omitempty"`
}

// WoodpeckerStatus is the observed state of a Woodpecker server.
type WoodpeckerStatus struct {
	// conditions report the server's state. "Ready" is True once its
	// OAuth2 application, database and Deployment are in place and the
	// server is available. With spec.grpc, "GRPCReady" is True once the
	// Ingress is in place, or the Gateways accepted the GRPCRoute, and the
	// certificate, if requested, is issued.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`

	// url is the server's public URL.
	// +kubebuilder:validation:MaxLength=2048
	// +optional
	URL string `json:"url,omitempty"`

	// grpcAddress is the in-cluster host:port agents connect to.
	// +kubebuilder:validation:MaxLength=512
	// +optional
	GRPCAddress string `json:"grpcAddress,omitempty"`

	// externalGRPCAddress is the host:port agents outside the cluster
	// connect to, over TLS, when spec.grpc is set.
	// +kubebuilder:validation:MaxLength=512
	// +optional
	ExternalGRPCAddress string `json:"externalGRPCAddress,omitempty"`

	// agentSecretName is the Secret, in the Woodpecker's namespace, whose
	// "secret" key holds the shared secret its agents register with.
	// +kubebuilder:validation:MaxLength=253
	// +optional
	AgentSecretName string `json:"agentSecretName,omitempty"`

	// oauthApplicationID is the id of the forge's OAuth2 application the
	// operator created for Woodpecker, which it deletes with it.
	// +optional
	OAuthApplicationID int64 `json:"oauthApplicationID,omitempty"`

	// database is the Postgres database Woodpecker uses on the Gitea's
	// CloudNativePG cluster.
	// +kubebuilder:validation:MaxLength=63
	// +optional
	Database string `json:"database,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status

// Woodpecker is a Woodpecker CI server signed in to and building a Gitea,
// or one of its Orgs, with its database on the Gitea's Postgres cluster.
// +kubebuilder:printcolumn:name="Ready",type="string",JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="URL",type="string",JSONPath=".status.url"
// +kubebuilder:printcolumn:name="Reason",type="string",priority=1,JSONPath=`.status.conditions[?(@.type=="Ready")].reason`
// +kubebuilder:printcolumn:name="Age",type="date",JSONPath=".metadata.creationTimestamp"
type Woodpecker struct {
	metav1.TypeMeta `json:",inline"`
	// metadata is the standard object metadata.
	// +optional
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// spec is the desired state of the Woodpecker server.
	// +optional
	Spec WoodpeckerSpec `json:"spec,omitempty"`
	// status is the observed state of the Woodpecker server.
	// +optional
	Status WoodpeckerStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// WoodpeckerList is a list of Woodpeckers.
type WoodpeckerList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	// items is the list of Woodpeckers.
	// +required
	Items []Woodpecker `json:"items"`
}

// WoodpeckerAgentSpec is the desired state of a set of Woodpecker agents.
// +kubebuilder:validation:XValidation:rule="has(self.woodpecker) != has(self.server)",message="set exactly one of woodpecker and server"
// +kubebuilder:validation:XValidation:rule="!has(self.server) || !has(self.replicas) || self.replicas <= 1",message="an agent token registers one agent, so server takes at most one replica"
type WoodpeckerAgentSpec struct {
	// woodpecker is the server, managed by the operator, to register with,
	// using its shared agent secret.
	// +optional
	Woodpecker *WoodpeckerRef `json:"woodpecker,omitempty"`

	// server is a Woodpecker server the operator doesn't manage, or one in
	// another cluster, to register with using an agent token created in its
	// admin settings. The agents only connect out to it.
	// +optional
	Server *WoodpeckerServer `json:"server,omitempty"`

	// replicas is the number of agents. Defaults to 1.
	// +kubebuilder:default:=1
	// +kubebuilder:validation:Minimum=0
	// +optional
	Replicas *int32 `json:"replicas,omitempty"`

	// image of the Woodpecker agent. Defaults to the release the operator is
	// tested with.
	// +kubebuilder:validation:MaxLength=1024
	// +optional
	Image string `json:"image,omitempty"`

	// labels the agents offer to workflows, which pick agents with their
	// labels section, such as cluster: b. They are added to Woodpecker's
	// defaults (platform, hostname, backend and repo).
	// +kubebuilder:validation:MaxProperties=64
	// +optional
	Labels map[string]string `json:"labels,omitempty"`

	// maxWorkflows is the number of workflows each agent runs at once.
	// Woodpecker defaults to 1.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=100
	// +optional
	MaxWorkflows *int32 `json:"maxWorkflows,omitempty"`

	// pipelines configures the pods the agents run workflow steps in.
	// +optional
	Pipelines *WoodpeckerPipelines `json:"pipelines,omitempty"`

	// resources for the agent container. The steps' pods are separate.
	// +optional
	Resources *corev1.ResourceRequirements `json:"resources,omitempty"`
}

// WoodpeckerRef refers to a Woodpecker.
type WoodpeckerRef struct {
	// name of the Woodpecker.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	// +required
	Name string `json:"name"`
	// namespace of the Woodpecker. Defaults to the agent's namespace.
	// +kubebuilder:validation:MaxLength=63
	// +optional
	Namespace string `json:"namespace,omitempty"`
}

// WoodpeckerServer is a Woodpecker server's gRPC endpoint and an agent
// token for it.
// +kubebuilder:validation:XValidation:rule="!has(self.caSecretRef) || self.secure",message="caSecretRef needs secure"
type WoodpeckerServer struct {
	// address is the server's gRPC host:port, such as
	// grpc.ci.example.com:443.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=512
	// +required
	Address string `json:"address"`

	// tokenSecretRef is the key of a Secret, in the agent's namespace,
	// holding an agent token from the server's admin settings.
	// +required
	TokenSecretRef corev1.SecretKeySelector `json:"tokenSecretRef"`

	// secure connects over TLS and verifies the server's certificate
	// against the public CAs and caSecretRef.
	// +optional
	Secure bool `json:"secure,omitempty"`

	// caSecretRef is the key of a Secret, in the agent's namespace, holding
	// the PEM CA certificates that signed the server's certificate, when
	// they aren't publicly trusted. Needs secure.
	// +optional
	CASecretRef *corev1.SecretKeySelector `json:"caSecretRef,omitempty"`
}

// WoodpeckerPipelines configures the pods workflow steps run in.
type WoodpeckerPipelines struct {
	// namespace the steps' pods run in. Defaults to the agent's namespace.
	// The operator grants the agents the rights to manage pods, services,
	// claims and Secrets there.
	// +kubebuilder:validation:MaxLength=63
	// +optional
	Namespace string `json:"namespace,omitempty"`

	// storageClassName of the volume each workflow shares between its
	// steps. Empty uses the cluster's default.
	// +kubebuilder:validation:MaxLength=253
	// +optional
	StorageClassName string `json:"storageClassName,omitempty"`

	// volumeSize of the workflow volume. Woodpecker defaults to 10G.
	// +optional
	VolumeSize *resource.Quantity `json:"volumeSize,omitempty"`

	// readWriteMany requests ReadWriteMany workflow volumes, so steps on
	// different nodes can share them. Woodpecker defaults to true; set it to
	// false for StorageClasses that only offer ReadWriteOnce.
	// +optional
	ReadWriteMany *bool `json:"readWriteMany,omitempty"`
}

// WoodpeckerAgentStatus is the observed state of Woodpecker agents.
type WoodpeckerAgentStatus struct {
	// conditions report the agents' state. "Ready" is True once their
	// secret, RBAC and StatefulSet are in place.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`

	// server is the gRPC address the agents connect to.
	// +kubebuilder:validation:MaxLength=512
	// +optional
	Server string `json:"server,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status

// WoodpeckerAgent is a set of Woodpecker agents that run workflows as
// Kubernetes pods, registered with a Woodpecker server.
// +kubebuilder:printcolumn:name="Ready",type="string",JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Server",type="string",JSONPath=".status.server"
// +kubebuilder:printcolumn:name="Reason",type="string",priority=1,JSONPath=`.status.conditions[?(@.type=="Ready")].reason`
// +kubebuilder:printcolumn:name="Age",type="date",JSONPath=".metadata.creationTimestamp"
type WoodpeckerAgent struct {
	metav1.TypeMeta `json:",inline"`
	// metadata is the standard object metadata.
	// +optional
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// spec is the desired state of the agents.
	// +optional
	Spec WoodpeckerAgentSpec `json:"spec,omitempty"`
	// status is the observed state of the agents.
	// +optional
	Status WoodpeckerAgentStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// WoodpeckerAgentList is a list of WoodpeckerAgents.
type WoodpeckerAgentList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	// items is the list of WoodpeckerAgents.
	// +required
	Items []WoodpeckerAgent `json:"items"`
}
