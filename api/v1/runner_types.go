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
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// RunnerSpec is the desired state of a set of Actions runners.
// +kubebuilder:validation:XValidation:rule="!has(self.userNamespaces) || !self.userNamespaces || self.rootless",message="userNamespaces requires rootless"
// +kubebuilder:validation:XValidation:rule="(has(self.org) ? 1 : 0) + (has(self.instance) && ((has(self.instance.name) && size(self.instance.name) > 0) || has(self.instance.connection)) ? 1 : 0) + (has(self.remote) ? 1 : 0) == 1",message="set exactly one of org, instance and remote"
// +kubebuilder:validation:XValidation:rule="!has(self.mode) || self.mode != 'Ephemeral' || !has(self.remote)",message="Ephemeral runners need the forge's API: use org or instance, not remote"
// +kubebuilder:validation:XValidation:rule="!has(self.mode) || self.mode != 'Ephemeral' || (has(self.labels) && size(self.labels) > 0)",message="Ephemeral runners need labels, to match queued jobs to them"
// +kubebuilder:validation:XValidation:rule="!has(self.autoscaling) || (has(self.mode) && self.mode == 'Ephemeral')",message="autoscaling needs mode Ephemeral"
// +kubebuilder:validation:XValidation:rule="!has(self.backend) || self.backend != 'Kubernetes' || !self.rootless",message="the Kubernetes backend runs no Docker daemon, rootless or not"
// +kubebuilder:validation:XValidation:rule="!has(self.backend) || self.backend != 'Kubernetes' || (has(self.labels) && size(self.labels) > 0 && self.labels.all(l, l.contains(':kubernetes://') || l.endsWith(':host')))",message="the Kubernetes backend needs labels of the form name:kubernetes://image (or name:host)"
type RunnerSpec struct {
	// mode is how runners are run. Persistent, the default, keeps replicas
	// long-lived runners in a StatefulSet, each with its own volume.
	// Ephemeral starts a pod for each queued job that one of the Runner's
	// labels matches, which runs that one job and exits: the operator polls
	// the forge's job queue, and replicas and storage aren't used. It needs
	// Gitea 1.26.2+ or Forgejo 15+, and on Forgejo isn't rootless.
	// +kubebuilder:validation:Enum=Persistent;Ephemeral
	// +optional
	Mode RunnerMode `json:"mode,omitempty"`

	// autoscaling tunes Ephemeral runners.
	// +optional
	Autoscaling *RunnerAutoscaling `json:"autoscaling,omitempty"`

	// backend is where jobs run. Docker, the default, runs them in
	// containers of a Docker daemon in the runner pod, which needs
	// privileges (see rootless). Kubernetes runs each job as a pod in the
	// Runner's namespace, from labels such as
	// "ubuntu-latest:kubernetes://docker.gitea.com/runner-images:ubuntu-latest":
	// the runner pod is unprivileged and the operator grants its
	// ServiceAccount pods, pods/exec, pods/log and Secrets there. Jobs then
	// can't use Docker actions or docker:// steps. It needs Kubernetes
	// 1.30+, and isn't supported by Ephemeral runners on Forgejo, which run
	// forgejo-runner.
	// +kubebuilder:validation:Enum=Docker;Kubernetes
	// +optional
	Backend RunnerBackend `json:"backend,omitempty"`

	// replicas is the number of runners. Defaults to 1. Not read with mode
	// Ephemeral. It can be scaled through the scale subresource, by
	// kubectl scale or a HorizontalPodAutoscaler; a scaled-down runner
	// finishes its jobs first, but the StatefulSet stops its highest
	// ordinals, busy or not.
	// +kubebuilder:default:=1
	// +kubebuilder:validation:Minimum=0
	// +optional
	Replicas *int32 `json:"replicas,omitempty"`

	// rootless runs the Docker daemon as UID 1000 inside a user namespace
	// (the gitea-runner "dind-rootless" image) instead of as root in a separate
	// privileged sidecar, so a job that escapes its container lands as an
	// unprivileged user. On its own the pod is still privileged, which
	// rootless Docker needs to set up its namespaces; see userNamespaces.
	// +kubebuilder:default:=false
	// +optional
	Rootless bool `json:"rootless"`

	// userNamespaces runs the runner pod in its own user namespace
	// (hostUsers: false) and drops privileged mode: the pod gets an unmasked
	// /proc, unconfined seccomp and AppArmor profiles, the SETUID and SETGID
	// capabilities, and /dev/net/tun from the node. Requires rootless, and
	// nodes that support user namespaces (Kubernetes 1.33+, a Linux 6.3+
	// kernel and containerd 2.0+ or CRI-O 1.25+).
	// +optional
	UserNamespaces bool `json:"userNamespaces,omitempty"`

	// storage sets the size of each runner's volume.
	// +optional
	Storage *RunnerStorageSpec `json:"storage,omitempty"`

	// labels the runners offer to jobs' runs-on, each a name and how jobs
	// with it run, such as "ubuntu-latest:docker://node:20-bookworm" or
	// "linux:host". Empty uses gitea-runner's defaults. The runners declare
	// their labels to the forge each time they start, so a change applies
	// as the pods roll, without registering again.
	// +listType=set
	// +kubebuilder:validation:MaxItems=64
	// +kubebuilder:validation:items:MinLength=1
	// +kubebuilder:validation:items:MaxLength=255
	// +optional
	Labels []string `json:"labels,omitempty"`

	// resources for the runner container, which runs the jobs' Docker
	// daemon too when rootless.
	// +optional
	Resources *corev1.ResourceRequirements `json:"resources,omitempty"`

	// daemonResources for the privileged Docker daemon sidecar that runs
	// the jobs when the runner isn't rootless. Not read when rootless.
	// +optional
	DaemonResources *corev1.ResourceRequirements `json:"daemonResources,omitempty"`

	// config sets gitea-runner's config.yaml. A change rolls the runner pods.
	// +optional
	Config *RunnerConfig `json:"config,omitempty"`

	// org to register the runners in, on the org's Gitea. Exactly one of
	// org, instance and remote is set.
	// +optional
	Org *OrgRef `json:"org,omitempty"`

	// instance registers the runners instance-wide on a Gitea, so every
	// repository on it can use them. An instance with neither a name nor a
	// connection is treated as unset.
	// +optional
	Instance *InstanceType `json:"instance,omitempty"`

	// remote registers the runners with a forge the operator doesn't
	// manage, such as a Gitea in another cluster, using a registration token
	// minted there. The operator makes no API calls to that forge, so it
	// can't remove the runners' registrations when replicas are scaled away
	// or the Runner is deleted.
	// +optional
	Remote *RunnerRemote `json:"remote,omitempty"`
}

// RunnerBackend is where a Runner's jobs run.
type RunnerBackend string

const (
	// RunnerBackendDocker runs jobs in a Docker daemon in the runner pod.
	RunnerBackendDocker RunnerBackend = "Docker"
	// RunnerBackendKubernetes runs each job as a pod.
	RunnerBackendKubernetes RunnerBackend = "Kubernetes"
)

// RunnerMode is how a Runner runs its runners.
type RunnerMode string

const (
	// RunnerModePersistent keeps long-lived runners in a StatefulSet.
	RunnerModePersistent RunnerMode = "Persistent"
	// RunnerModeEphemeral starts a one-job runner pod per queued job.
	RunnerModeEphemeral RunnerMode = "Ephemeral"
)

// RunnerAutoscaling tunes how an Ephemeral Runner follows the job queue.
type RunnerAutoscaling struct {
	// maxRunners caps the runner pods the Runner has at once, busy or not.
	// Defaults to 10.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=1000
	// +optional
	MaxRunners *int32 `json:"maxRunners,omitempty"`

	// minIdle keeps this many runners registered and waiting for a job,
	// so a job starts without waiting for a pod. Gitea only: a Forgejo
	// runner is started for one job, which must be queued first. Defaults
	// to 0.
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=100
	// +optional
	MinIdle *int32 `json:"minIdle,omitempty"`

	// pollIntervalSeconds is how often the operator reads the forge's job
	// queue. Defaults to 20.
	// +kubebuilder:validation:Minimum=5
	// +kubebuilder:validation:Maximum=600
	// +optional
	PollIntervalSeconds *int32 `json:"pollIntervalSeconds,omitempty"`

	// idleTimeoutMinutes is how long a runner pod may wait without a job
	// before the operator removes it, when the queue no longer needs it,
	// and how long it may take to start before the operator replaces it.
	// Defaults to 5.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=1440
	// +optional
	IdleTimeoutMinutes *int32 `json:"idleTimeoutMinutes,omitempty"`
}

// RunnerRemote is a forge the runners register with using a registration
// token from its Actions settings.
type RunnerRemote struct {
	// url of the forge as the runner pods reach it, such as
	// https://git.example.com.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=2048
	// +kubebuilder:validation:Pattern=`^https?://`
	// +required
	URL string `json:"url"`

	// registrationTokenSecretRef is the key of a Secret, in the Runner's
	// namespace, holding a runner registration token from the forge: the
	// instance's, an org's or a repository's, which decides where the
	// runners are registered. The token is read only when a runner first
	// registers; it keeps its own credentials on its volume after that.
	// +required
	RegistrationTokenSecretRef corev1.SecretKeySelector `json:"registrationTokenSecretRef"`

	// caSecretRef is the key of a Secret, in the Runner's namespace,
	// holding the PEM CA certificates that signed the forge's certificate,
	// when they aren't publicly trusted. The runners trust them on top of
	// the public CAs. A change rolls the runner pods.
	// +optional
	CASecretRef *corev1.SecretKeySelector `json:"caSecretRef,omitempty"`
}

// RunnerStorageSpec sets the runner volume size. It can grow after creation
// when the volume's StorageClass allows expansion; it can't shrink.
type RunnerStorageSpec struct {
	// size of each runner's volume (Docker images, build caches). Defaults
	// to 10Gi.
	// +optional
	Size *resource.Quantity `json:"size,omitempty"`
}

// RunnerConfig is the part of gitea-runner's config.yaml the operator sets.
// Settings left out keep gitea-runner's defaults.
type RunnerConfig struct {
	// capacity is the number of jobs each runner runs at once. gitea-runner
	// defaults to 1.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=100
	// +optional
	Capacity *int32 `json:"capacity,omitempty"`

	// timeoutMinutes is how long a job may run. gitea-runner defaults to 180.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=10080
	// +optional
	TimeoutMinutes *int32 `json:"timeoutMinutes,omitempty"`

	// shutdownTimeoutMinutes is how long a runner pod that is stopping,
	// because it is scaled down, rolled or evicted from a draining node,
	// lets its running jobs finish before it cancels them. The runner takes
	// no new jobs meanwhile, and the pod's termination grace period is a
	// minute longer, so a node drain waits up to this long for each busy
	// runner. 0 cancels running jobs at once. Defaults to 60.
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=10080
	// +optional
	ShutdownTimeoutMinutes *int32 `json:"shutdownTimeoutMinutes,omitempty"`

	// network is the Docker network job containers join. Empty creates a
	// network for each job; "host" shares the Docker daemon's.
	// +kubebuilder:validation:MaxLength=255
	// +optional
	Network string `json:"network,omitempty"`

	// cache configures gitea-runner's cache server for actions/cache.
	// +optional
	Cache *RunnerCacheConfig `json:"cache,omitempty"`
}

// RunnerCacheConfig configures gitea-runner's built-in cache server.
type RunnerCacheConfig struct {
	// enabled runs the cache server. gitea-runner enables it by default.
	// +optional
	Enabled *bool `json:"enabled,omitempty"`

	// dir is where the cache is stored, on the runner's volume by default.
	// +kubebuilder:validation:MaxLength=4096
	// +optional
	Dir string `json:"dir,omitempty"`

	// host is the address job containers reach the cache server at. Empty
	// detects it.
	// +kubebuilder:validation:MaxLength=253
	// +optional
	Host string `json:"host,omitempty"`

	// port the cache server listens on. 0 picks a free one.
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=65535
	// +optional
	Port *int32 `json:"port,omitempty"`
}

// RunnerStatus is the observed state of a Runner.
type RunnerStatus struct {
	// tls is true when the runners connect to their forge over TLS.
	// +optional
	TLS bool `json:"tls,omitempty"`

	// url the runners connect to their forge at.
	// +kubebuilder:validation:MaxLength=2048
	// +optional
	URL string `json:"url,omitempty"`

	// queuedJobs is, for an Ephemeral Runner, the number of the forge's
	// queued jobs assigned to it: each queued job goes to the Runner with
	// the fewest labels that match it.
	// +optional
	QueuedJobs int32 `json:"queuedJobs,omitempty"`

	// activeRunners is, for an Ephemeral Runner, the number of its runner
	// pods running a job.
	// +optional
	ActiveRunners int32 `json:"activeRunners,omitempty"`

	// idleRunners is, for an Ephemeral Runner, the number of its runner
	// pods starting or waiting for a job.
	// +optional
	IdleRunners int32 `json:"idleRunners,omitempty"`

	// replicas is the number of runner pods: the StatefulSet's, or an
	// Ephemeral Runner's live pods. It backs the scale subresource.
	// +optional
	Replicas int32 `json:"replicas,omitempty"`

	// selector selects the runner pods, for the scale subresource and so
	// for HorizontalPodAutoscalers.
	// +kubebuilder:validation:MaxLength=1024
	// +optional
	Selector string `json:"selector,omitempty"`

	// webhookID is the id of the org webhook the operator created so the
	// forge tells it when a job is queued, for an Ephemeral Runner of an
	// org when the operator's runner webhook is enabled.
	// +optional
	WebhookID int64 `json:"webhookID,omitempty"`

	// provisioned is true once the runner StatefulSet has been created.
	// It is deprecated in favour of the Ready condition: it is still set,
	// and will be removed in a later release.
	// +optional
	Provisioned bool `json:"provisioned,omitempty"`

	// conditions report the runner's state. "Ready" is True once its
	// registration token, ServiceAccount and StatefulSet, or for an
	// Ephemeral Runner its runner pods, are in place,
	// and False, with a reason, while it waits for its Gitea instance or
	// the last attempt failed. An Ephemeral Runner is not Ready, with reason
	// RunnerPodsNotStarting, after its pods didn't start within
	// idleTimeoutMinutes, until a pod starts. For an Ephemeral Runner, "JobsUnmatched" is
	// True while queued jobs in its org or instance match no Ephemeral
	// Runner's labels there.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:subresource:scale:specpath=.spec.replicas,statuspath=.status.replicas,selectorpath=.status.selector

// Runner is a set of gitea-runner pods that run Actions jobs in Docker,
// registered to an Org, to a whole Gitea instance, or to a forge the
// operator doesn't manage.
// +kubebuilder:printcolumn:name="Ready",type="string",JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Reason",type="string",priority=1,JSONPath=`.status.conditions[?(@.type=="Ready")].reason`
// +kubebuilder:printcolumn:name="URL",type="string",priority=1,JSONPath=".status.url"
// +kubebuilder:printcolumn:name="Rootless",type="boolean",priority=1,JSONPath=".spec.rootless"
// +kubebuilder:printcolumn:name="Mode",type="string",priority=1,JSONPath=".spec.mode"
// +kubebuilder:printcolumn:name="Queued",type="integer",priority=1,JSONPath=".status.queuedJobs"
// +kubebuilder:printcolumn:name="Active",type="integer",priority=1,JSONPath=".status.activeRunners"
// +kubebuilder:printcolumn:name="Age",type="date",JSONPath=".metadata.creationTimestamp"
type Runner struct {
	metav1.TypeMeta `json:",inline"`
	// metadata is the standard object metadata.
	// +optional
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// spec is the desired state of the Runner.
	// +optional
	Spec RunnerSpec `json:"spec,omitempty"`
	// status is the observed state of the Runner.
	// +optional
	Status RunnerStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// RunnerList is a list of Runners.
type RunnerList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	// items is the list of Runners.
	// +required
	Items []Runner `json:"items"`
}
