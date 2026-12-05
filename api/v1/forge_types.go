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
	netv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"
)

// ForgeSpec is the desired state of a Gitea or Forgejo instance.
// +kubebuilder:validation:XValidation:rule="!has(self.gateway) || !has(self.ingress) || (!has(self.ingress.host) && !has(self.ingress.className) && !has(self.ingress.annotations) && !has(self.ingress.certificate))",message="ingress and gateway are mutually exclusive"
// +kubebuilder:validation:XValidation:rule="!has(self.gateway) || !has(self.gateway.certificate) || has(self.gateway.certificate.issuer) || has(self.certIssuer)",message="gateway.certificate needs an issuer, or spec.certIssuer to default to"
// +kubebuilder:validation:XValidation:rule="!has(self.ingress) || !has(self.ingress.certificate) || has(self.ingress.certificate.issuer) || has(self.certIssuer)",message="ingress.certificate needs an issuer, or spec.certIssuer to default to"
// +kubebuilder:validation:XValidation:rule="!has(self.backup) || (has(self.objectStorage) && has(self.objectStorage.type) && self.objectStorage.type in ['s3', 'gcs', 'azure'])",message="backup needs objectStorage of type s3, gcs or azure"
// +kubebuilder:validation:XValidation:rule="!has(self.restore) || (has(self.objectStorage) && has(self.objectStorage.type) && self.objectStorage.type in ['s3', 'gcs', 'azure'])",message="restore needs objectStorage of type s3, gcs or azure"
// +kubebuilder:validation:XValidation:rule="!has(self.restore) || !has(self.restore.source) || (has(self.objectStorage) && self.restore.source.type == self.objectStorage.type)",message="restore.source must be in the instance's objectStorage type"
// +kubebuilder:validation:XValidation:rule="!has(self.restore) || (has(oldSelf.restore) && self.restore == oldSelf.restore)",message="restore can only be set when the Gitea is created, and can't change"
// +kubebuilder:validation:XValidation:rule="!has(self.smtp) || ((!has(self.config) || self.config.all(c, c.section.lowerAscii() != 'mailer' && (c.section.lowerAscii() != 'service' || c.settings.all(k, k.upperAscii() != 'ENABLE_NOTIFY_MAIL')))) && (!has(self.configFrom) || self.configFrom.all(e, e.section.lowerAscii() != 'mailer' && (e.section.lowerAscii() != 'service' || e.key.upperAscii() != 'ENABLE_NOTIFY_MAIL'))))",message="with smtp set, the operator owns [mailer] and [service] ENABLE_NOTIFY_MAIL"
// +kubebuilder:validation:XValidation:rule="!has(self.prometheus) || !self.prometheus || ((!has(self.config) || self.config.all(c, c.section.lowerAscii() != 'metrics' || c.settings.all(k, !(k.upperAscii() in ['ENABLED', 'TOKEN'])))) && (!has(self.configFrom) || self.configFrom.all(e, e.section.lowerAscii() != 'metrics' || !(e.key.upperAscii() in ['ENABLED', 'TOKEN']))))",message="with prometheus set, the operator owns [metrics] ENABLED and TOKEN"
// +kubebuilder:validation:XValidation:rule="!has(self.objectStorage) || !has(self.objectStorage.type) || self.objectStorage.type != 'azure' || !has(self.image) || !self.image.lowerAscii().matches('^([^@]*forgejo[^@]*/|([^@]*/)?[^@:/]*forgejo)')",message="Forgejo can't use objectStorage of type azure"
type ForgeSpec struct {
	// ingress for external access. Leave it unset when using gateway.
	// +optional
	Ingress IngressSpec `json:"ingress,omitempty"`

	// gateway exposes Gitea through the Gateway API instead of an Ingress:
	// the operator creates an HTTPRoute, and optionally a TCPRoute for SSH,
	// attached to existing Gateways. No Ingress is created while it is set.
	// Mutually exclusive with ingress.
	// +optional
	Gateway *GatewaySpec `json:"gateway,omitempty"`

	// objectStorage puts Gitea's attachments, LFS objects and packages in a bucket.
	// +optional
	ObjectStorage *ObjectSpec `json:"objectStorage,omitempty"`

	// smtp configures outgoing mail, used for notifications, password resets
	// and registration confirmation. Changing it restarts Gitea.
	// +optional
	SMTP *SMTPSpec `json:"smtp,omitempty"`

	// config sets app.ini values the operator doesn't model, one entry per
	// section, e.g. {section: service, settings: {DISABLE_REGISTRATION:
	// "true"}}. The root section, before any [section], is DEFAULT. Keys
	// are upper-cased and passed to the forge unchanged, so Gitea and
	// Forgejo each take their own; a value here replaces the operator's
	// default for that key. Keys the operator owns can't be set: [database],
	// [storage] and [storage.*], STORAGE_TYPE, MINIO_* and AZURE_BLOB_* in
	// any section, [server]'s URLs, listen addresses, ports, SSH and TLS
	// settings, the secrets in [security], [oauth2] and [server],
	// [repository] ROOT, the cache, session and queue backends (including
	// [queue.*]), the indexer
	// settings spec.indexer sets, [mailer] and [service] ENABLE_NOTIFY_MAIL
	// with spec.smtp, and [metrics] ENABLED and TOKEN with spec.prometheus.
	// Section and key names are letters and digits joined by single
	// underscores (sections also by . and -), and can't hold _0X.._
	// escapes. Changing it rolls the Gitea pod; while a setting can't be
	// applied the pod keeps the ones it runs with.
	// +listType=map
	// +listMapKey=section
	// +kubebuilder:validation:MaxItems=64
	// +optional
	Config []ConfigSection `json:"config,omitempty"`

	// configFrom sets app.ini values from Secrets, for values that are
	// credentials. The same keys as config are reserved, and a key can't be
	// set in both. The Secrets are watched: changing one rolls the Gitea
	// pod. Until every referenced Secret and key that isn't optional exists,
	// the pod keeps the settings it runs with and ConfigReady is False.
	// +listType=map
	// +listMapKey=section
	// +listMapKey=key
	// +kubebuilder:validation:MaxItems=64
	// +optional
	ConfigFrom []ConfigFromSource `json:"configFrom,omitempty"`

	// indexer picks the issue and code search backends. Unset, issues are
	// searched in the database and code search is off.
	// +optional
	Indexer *IndexerSpec `json:"indexer,omitempty"`

	// externalSSH creates a LoadBalancer Service named <name>-ssh exposing git-over-SSH on
	// port 22. SSH is always available in-cluster on the main Service.
	// +optional
	ExternalSSH bool `json:"externalSSH,omitempty"`

	// sshHostname is advertised in SSH clone URLs, when different from the ingress
	// or gateway host (e.g. a DNS name pointing at the SSH LoadBalancer).
	// +optional
	SSHHostname string `json:"sshHostname,omitempty"`

	// sshService configures the SSH LoadBalancer Service created by externalSSH.
	// +optional
	SSHService *SSHServiceSpec `json:"sshService,omitempty"`

	// nodeSelector constrains the Gitea pod to nodes with these labels, e.g.
	// to pin an instance to nodes with public IPs.
	// +optional
	NodeSelector map[string]string `json:"nodeSelector,omitempty"`

	// tolerations for the Gitea pod.
	// +listType=atomic
	// +optional
	Tolerations []corev1.Toleration `json:"tolerations,omitempty"`

	// affinity for the Gitea pod.
	// +optional
	Affinity *corev1.Affinity `json:"affinity,omitempty"`

	// topologySpreadConstraints for the Gitea pod. Its labelSelector can
	// match app.kubernetes.io/instance=<name>, which every Gitea pod has.
	// +listType=atomic
	// +optional
	TopologySpreadConstraints []corev1.TopologySpreadConstraint `json:"topologySpreadConstraints,omitempty"`

	// priorityClassName is the PriorityClass of the Gitea pod.
	// +kubebuilder:validation:MaxLength=253
	// +optional
	PriorityClassName string `json:"priorityClassName,omitempty"`

	// resources for the forge container, and for the migrate init container
	// that runs the forge's binary. Unset, the containers have no requests
	// or limits.
	// +kubebuilder:validation:XValidation:rule="!has(self.claims)",message="resource claims are not supported"
	// +optional
	Resources *corev1.ResourceRequirements `json:"resources,omitempty"`

	// anvilResources for the anvil sidecar and the init containers that run
	// anvil's image. Unset, they have no requests or limits.
	// +kubebuilder:validation:XValidation:rule="!has(self.claims)",message="resource claims are not supported"
	// +optional
	AnvilResources *corev1.ResourceRequirements `json:"anvilResources,omitempty"`

	// podAnnotations are added to the Gitea pod. The operator's own
	// annotations, such as hyperspike.io/config-hash, take precedence.
	// Changing them rolls the pod.
	// +optional
	PodAnnotations map[string]string `json:"podAnnotations,omitempty"`

	// podLabels are added to the Gitea pod. The operator's
	// app.kubernetes.io labels, which select the pod, take precedence.
	// Changing them rolls the pod.
	// +optional
	PodLabels map[string]string `json:"podLabels,omitempty"`

	// imagePullSecrets name Secrets in the Gitea's namespace with
	// credentials for pulling the forge and anvil images, e.g. from a
	// private or mirrored registry.
	// +listType=atomic
	// +optional
	ImagePullSecrets []corev1.LocalObjectReference `json:"imagePullSecrets,omitempty"`

	// serviceAccountAnnotations are added to Gitea's ServiceAccount, e.g. to
	// bind a workload identity on GKE or AKS. Keys under hyperspike.io/ are
	// ignored, as is eks.amazonaws.com/role-arn while objectStorage uses irsa
	// or podIdentity; the operator sets those.
	// +optional
	ServiceAccountAnnotations map[string]string `json:"serviceAccountAnnotations,omitempty"`

	// rootless runs Gitea from the rootless image variant (spec.image with a
	// "-rootless" tag suffix) with every container as UID 1000, no added
	// capabilities and a read-only root filesystem, so the pod meets the
	// "restricted" Pod Security Standard. Turning it on or off rolls the
	// Gitea pod; the data volume is already owned by UID 1000 either way.
	// +kubebuilder:default:=false
	// +optional
	Rootless bool `json:"rootless,omitempty"`

	// prometheus creates ServiceMonitors for Gitea and its database and cache.
	// Gitea's /metrics then requires a bearer token, generated into the
	// Secret <name>-metrics-token, which its ServiceMonitor sends.
	// +kubebuilder:default:=false
	// +optional
	Prometheus bool `json:"prometheus,omitempty"`

	// prometheusLabels are added to the ServiceMonitors.
	// +optional
	PrometheusLabels map[string]string `json:"prometheusLabels,omitempty"`

	// image is the Gitea or Forgejo image to run. Unset, the forge runs the
	// Gitea release the operator version is tested with (gitea/gitea:1.27.3
	// for this one), pulled from the manager's --image-registry when that is
	// set, and upgrading the operator upgrades it. Set it to pin a release.
	// Changing it, or the default changing, is guarded (see upgrade): the
	// pod keeps the image it last ran while the change is a downgrade, an
	// upgrade path the forge doesn't support, or waiting for its pre-upgrade
	// backup; the ImageApplied condition says which. Pin a versioned tag: a
	// tag without a version (latest) can't be checked.
	// +optional
	Image string `json:"image,omitempty"`

	// valkey runs a Valkey cache for Gitea.
	// +kubebuilder:default:=false
	// +optional
	Valkey bool `json:"valkey,omitempty"`

	// tls serves Gitea over HTTPS with a certificate from cert-manager.
	// +kubebuilder:default:=false
	// +optional
	TLS bool `json:"tls,omitempty"`

	// certIssuer is the cert-manager issuer for the TLS certificate.
	// +optional
	CertIssuer string `json:"certIssuer,omitempty"`

	// certIssuerType is the kind of certIssuer.
	// +kubebuilder:default:="ClusterIssuer"
	// +kubebuilder:validation:Enum=ClusterIssuer;Issuer
	// +optional
	CertIssuerType string `json:"certIssuerType,omitempty"`

	// clusterDomain is the cluster's DNS domain. When empty the operator
	// detects it, falling back to cluster.local.
	// +optional
	ClusterDomain string `json:"clusterDomain,omitempty"`

	// networkPolicy creates NetworkPolicies that only let expected clients
	// reach Gitea, its database and its cache.
	// +optional
	NetworkPolicy *NetworkPolicySpec `json:"networkPolicy,omitempty"`

	// storage sets the size of the Gitea and database volumes.
	// +optional
	Storage *GiteaStorageSpec `json:"storage,omitempty"`

	// postgres configures the Postgres operator that runs the database.
	// +optional
	Postgres PostgresSpec `json:"postgres,omitempty"`

	// restore creates the instance from a backup, before the forge first
	// starts: its database, data directory (keeping this instance's app.ini
	// but the backup's secret keys), repositories and object storage. It can
	// only be set when the Gitea is created, and the instance's database must
	// be empty. Once restored the Gitea reports the Restored condition, and
	// removing restore has no effect. Needs objectStorage of type s3, gcs or azure,
	// with the backup in the same provider.
	// +optional
	Restore *GiteaRestoreSpec `json:"restore,omitempty"`

	// backup enables backups: the operator creates a backup bucket next to
	// the instance's bucket, lets Gitea write to it, and creates a Backup on
	// schedule. Needs objectStorage of type s3, gcs or azure.
	// +optional
	Backup *GiteaBackupSpec `json:"backup,omitempty"`

	// upgrade configures how a change to image is applied.
	// +optional
	Upgrade *ForgeUpgradeSpec `json:"upgrade,omitempty"`
}

// ForgeUpgradeSpec configures how a change to a forge's image is applied.
// Forges migrate their database when they start, and can't migrate it back,
// so the operator holds the pod on the image it last ran (status.image)
// when the new image is an older release of the same forge, or a change
// the forge can't migrate: Forgejo to Gitea, or Gitea to a Forgejo that
// doesn't read its database. Annotating the forge with
// hyperspike.io/allow-image set to the new image lets that image through
// on purpose.
type ForgeUpgradeSpec struct {
	// backup takes a Backup, named <name>-pre-upgrade-<version>, of the
	// forge as it runs before rolling the pod onto a new image, and waits
	// for it to complete. It is only taken when spec.backup is set, and,
	// like Backups you create, isn't counted or deleted by
	// spec.backup.keep. false rolls the pod without one.
	// +kubebuilder:default:=true
	// +optional
	Backup *bool `json:"backup,omitempty"`
}

// GiteaRestoreSpec names the backup a new Gitea is restored from.
// +kubebuilder:validation:XValidation:rule="has(self.backup) != has(self.source)",message="set one of backup or source"
type GiteaRestoreSpec struct {
	// backup is a completed Backup in this namespace. Restoring into the
	// same forge (Gitea or Forgejo) at the backup's version or newer is
	// supported; the forge migrates the database when it starts.
	// +optional
	Backup string `json:"backup,omitempty"`

	// source is where a backup's files are, for restoring when its Backup no
	// longer exists, e.g. into a new cluster: a Backup's
	// status.destination. The path is the Backup's name followed by "/".
	// +optional
	Source *BackupDestination `json:"source,omitempty"`
}

// GiteaBackupSpec configures backups of a Gitea instance. A backup holds what
// "gitea dump" and "forgejo dump" do (the database, app.ini, the data
// directory, repositories, LFS, attachments and packages) plus the avatars
// and Actions logs and artifacts kept in object storage, which the dump
// commands leave out. Logs, indexers, queues, sessions and repository
// archives aren't backed up; Gitea rebuilds them.
//
// Backups go to the bucket forge-operator-backup-<name>-<namespace>-<uid>
// (gitea-operator-backup-... for a Gitea whose storage predates the rename
// to forge-operator), encrypted like the instance's bucket. Gitea can write and read it but not
// delete from it; the operator deletes the files of Backups past keep. The
// bucket and its backups are kept when the Gitea is deleted.
type GiteaBackupSpec struct {
	// schedule is a cron expression for when to take backups, in UTC unless
	// it starts with CRON_TZ=<zone>, e.g. "0 3 * * *". Empty means backups
	// are only taken when you create a Backup.
	// +optional
	Schedule string `json:"schedule,omitempty"`

	// keep is how many scheduled backups to keep, counting completed ones:
	// older scheduled Backups, and their files, are deleted. Backups you
	// create yourself aren't counted or deleted.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:default:=7
	// +optional
	Keep int32 `json:"keep,omitempty"`

	// suspend stops scheduling backups, leaving existing ones in place.
	// +optional
	Suspend bool `json:"suspend,omitempty"`
}

// NetworkPolicySpec configures the NetworkPolicies for a Gitea instance. They
// restrict ingress only: Gitea keeps its egress for mirrors, migrations and
// webhooks. Policies select pods; the cluster's CNI must enforce them.
//
// With them enabled:
//   - Gitea's HTTP port accepts the ingress controller or Gateway
//     (ingressFrom), runners (pods labeled hyperspike.io/role: runner, in
//     any namespace), this operator's namespace and clientsFrom.
//   - Gitea's SSH port accepts runners and clientsFrom, plus ingressFrom
//     with spec.gateway.ssh, or everyone when externalSSH is set (the
//     LoadBalancer's clients are outside the cluster).
//   - Postgres and Valkey accept Gitea, their own cluster's pods (replication)
//     and the operators that manage them (operatorsFrom).
//   - With prometheus set, metrics ports accept metricsFrom.
type NetworkPolicySpec struct {
	// enabled creates the policies; disabling it deletes them.
	// +required
	Enabled bool `json:"enabled"`

	// ingressFrom selects the ingress controller, or the Gateway
	// implementation's proxies with spec.gateway, which reach Gitea's HTTP
	// port (and its SSH port with spec.gateway.ssh). Defaults by
	// spec.ingress.className: the ingress-nginx namespace for nginx, and
	// namespaces labeled network.openshift.io/policy-group: ingress for
	// openshift-default. Other classes and spec.gateway have no default; set
	// it, or the Ingress or Gateway can't reach Gitea.
	// +listType=atomic
	// +optional
	IngressFrom []netv1.NetworkPolicyPeer `json:"ingressFrom,omitempty"`

	// clientsFrom selects other in-cluster clients of Gitea's HTTP and SSH
	// ports, such as CI systems.
	// +listType=atomic
	// +optional
	ClientsFrom []netv1.NetworkPolicyPeer `json:"clientsFrom,omitempty"`

	// operatorsFrom selects the operators that manage the database and cache,
	// which connect to the pods they manage. Defaults to the postgres-operator
	// (Zalando) or cnpg-system (CNPG) namespace, and valkey-operator-system.
	// +listType=atomic
	// +optional
	OperatorsFrom []netv1.NetworkPolicyPeer `json:"operatorsFrom,omitempty"`

	// metricsFrom selects Prometheus, which scrapes metrics when
	// spec.prometheus is set. Defaults to every namespace, for the metrics
	// ports only.
	// +listType=atomic
	// +optional
	MetricsFrom []netv1.NetworkPolicyPeer `json:"metricsFrom,omitempty"`
}

// GiteaStorageSpec sets volume sizes. A size can grow after creation when the
// volume's StorageClass allows expansion; it can't shrink. A size that can't
// be applied is reported as a Warning event on the Gitea.
type GiteaStorageSpec struct {
	// giteaSize is the size of the Gitea data volume (repositories,
	// attachments, LFS). Defaults to 50Gi.
	// +optional
	GiteaSize *resource.Quantity `json:"giteaSize,omitempty"`

	// databaseSize is the size of each Postgres instance's volume. Defaults
	// to 15Gi.
	// +optional
	DatabaseSize *resource.Quantity `json:"databaseSize,omitempty"`

	// whenDeleted says what happens to the Gitea data volume, which holds the
	// repositories, when the Gitea is deleted. Retain (the default) keeps the
	// PersistentVolumeClaim, data-<name>-0, for you to delete or reuse: a
	// Gitea of the same name in the namespace picks it up again. Delete
	// deletes it with the instance. The database's volumes go with the
	// database either way.
	// +kubebuilder:validation:Enum=Retain;Delete
	// +optional
	WhenDeleted VolumeDeletePolicy `json:"whenDeleted,omitempty"`
}

// VolumeDeletePolicy says whether a volume is kept or deleted with its owner.
type VolumeDeletePolicy string

const (
	// VolumeRetain keeps the volume.
	VolumeRetain VolumeDeletePolicy = "Retain"
	// VolumeDelete deletes the volume.
	VolumeDelete VolumeDeletePolicy = "Delete"
)

// Counting the keys zalando takes keeps the rules within CEL's cost budget,
// which iterating the unbounded resource maps exceeds.
// +kubebuilder:validation:XValidation:rule="!has(self.resources) || (has(self.provider) && self.provider == 'cnpg') || !has(self.resources.requests) || size(self.resources.requests) == ('cpu' in self.resources.requests ? 1 : 0) + ('memory' in self.resources.requests ? 1 : 0) + ('hugepages-2Mi' in self.resources.requests ? 1 : 0) + ('hugepages-1Gi' in self.resources.requests ? 1 : 0)",message="the zalando provider takes cpu, memory, hugepages-2Mi and hugepages-1Gi requests only"
// +kubebuilder:validation:XValidation:rule="!has(self.resources) || (has(self.provider) && self.provider == 'cnpg') || !has(self.resources.limits) || size(self.resources.limits) == ('cpu' in self.resources.limits ? 1 : 0) + ('memory' in self.resources.limits ? 1 : 0) + ('hugepages-2Mi' in self.resources.limits ? 1 : 0) + ('hugepages-1Gi' in self.resources.limits ? 1 : 0)",message="the zalando provider takes cpu, memory, hugepages-2Mi and hugepages-1Gi limits only"
type PostgresSpec struct {
	// provider is the Postgres operator that runs the database.
	// +kubebuilder:default:="zalando"
	// +kubebuilder:validation:Enum=zalando;cnpg
	// +optional
	Provider string `json:"provider,omitempty"`

	// resources for each Postgres instance. Unset, an instance requests 10m
	// CPU and 128Mi memory and is limited to 1500m CPU and 1280Mi memory.
	// The zalando provider takes cpu, memory and hugepages only; a cpu or
	// memory request or limit left out there is the default above, raised
	// to the request or lowered to the limit given. Changing them rolls the
	// database's pods.
	// +kubebuilder:validation:XValidation:rule="!has(self.claims)",message="resource claims are not supported"
	// +optional
	Resources *corev1.ResourceRequirements `json:"resources,omitempty"`
}

// +kubebuilder:validation:XValidation:rule="!has(self.credentials) || self.credentials == 'accessKey' || self.type == 's3'",message="irsa and podIdentity need type s3"
// +kubebuilder:validation:XValidation:rule="!has(self.roleArn) || (has(self.credentials) && self.credentials != 'accessKey')",message="roleArn needs credentials irsa or podIdentity"
// +kubebuilder:validation:XValidation:rule="!has(self.type) || self.type != 'azure' || has(self.region)",message="azure needs a region"
type ObjectSpec struct {
	// type of object storage. azure is Azure Blob Storage, which only Gitea
	// supports, not Forgejo.
	// +kubebuilder:default:="minio"
	// +kubebuilder:validation:Enum=minio;gcs;s3;azure
	// +optional
	Type string `json:"type,omitempty"`

	// endpoint of the object storage, when not the provider's default. For
	// azure it is the storage account's full blob endpoint URL, for clouds
	// other than Azure's public one.
	// +optional
	Endpoint string `json:"endpoint,omitempty"`

	// region of the bucket. For azure it is the storage account's location,
	// such as westeurope, and is required.
	// +optional
	Region string `json:"region,omitempty"`

	// kmsKey is the customer-managed key that encrypts the bucket the operator
	// creates: for s3 a KMS key ID, ARN or alias in the bucket's region, for gcs
	// a Cloud KMS key name (projects/P/locations/L/keyRings/R/cryptoKeys/K) in
	// the bucket's location, for azure a Key Vault key identifier
	// (https://V.vault.azure.net/keys/K, optionally with a version to pin).
	// When empty the operator creates a key for the bucket, and schedules it
	// for deletion when the bucket is deleted. A gcs key you supply must grant
	// the project's Cloud Storage service agent
	// roles/cloudkms.cryptoKeyEncrypterDecrypter; an azure key's vault must
	// grant the operator's encryption identity Key Vault Crypto Service
	// Encryption User. It applies to buckets created after it is set; minio
	// ignores it.
	// +optional
	KMSKey string `json:"kmsKey,omitempty"`

	// credentials is how Gitea authenticates to the bucket. accessKey gives it
	// an IAM user (s3), a service account (gcs) or a storage account key
	// (azure) in the <name>-object Secret, rotated weekly. irsa and
	// podIdentity (s3 only)
	// instead let Gitea's ServiceAccount assume an IAM role, through IRSA or
	// EKS Pod Identity, so no key exists; podIdentity needs the operator's
	// --eks-cluster-name.
	// +kubebuilder:validation:Enum=accessKey;irsa;podIdentity
	// +kubebuilder:default:=accessKey
	// +optional
	Credentials string `json:"credentials,omitempty"`

	// roleArn is an existing IAM role for irsa or podIdentity. When empty the
	// operator creates a role that can use only this Gitea's bucket and key,
	// and deletes it with the bucket. A role you supply must trust Gitea's
	// ServiceAccount and grant the bucket itself.
	// +kubebuilder:validation:Pattern=`^arn:aws[a-z-]*:iam::[0-9]{12}:role/.+$`
	// +optional
	RoleARN string `json:"roleArn,omitempty"`
}

// ConfigSection holds settings for one app.ini section.
// +kubebuilder:validation:XValidation:rule="!self.section.matches('(?i)_0x[0-9a-f]+_') && self.settings.all(k, k.matches('^[A-Za-z0-9]+(_[A-Za-z0-9]+)*$') && !k.matches('(?i)_0x[0-9a-f]+_'))",message="sections and keys are letters, digits and single inner underscores, without _0X.._ escapes"
// +kubebuilder:validation:XValidation:rule="!self.section.lowerAscii().startsWith('queue.') || self.settings.all(k, !(k.upperAscii() in ['TYPE', 'CONN_STR']))",message="the operator owns TYPE and CONN_STR in [queue.*]"
// +kubebuilder:validation:XValidation:rule="!(self.section.lowerAscii() in ['database', 'storage']) && !self.section.lowerAscii().startsWith('storage.')",message="the operator owns [database], [storage] and [storage.*]"
// +kubebuilder:validation:XValidation:rule="self.settings.all(k, k.upperAscii() != 'STORAGE_TYPE' && !k.upperAscii().startsWith('MINIO_') && !k.upperAscii().startsWith('AZURE_BLOB_'))",message="the operator owns STORAGE_TYPE, MINIO_* and AZURE_BLOB_* settings; use spec.objectStorage"
// +kubebuilder:validation:XValidation:rule="!(self.section.lowerAscii() in ['default', 'server', 'security', 'oauth2', 'repository', 'cache', 'session', 'queue', 'indexer']) || self.settings.all(k, !(k.upperAscii() in {'default': ['RUN_USER', 'WORK_PATH'], 'server': ['APP_DATA_PATH', 'DOMAIN', 'ROOT_URL', 'LOCAL_ROOT_URL', 'HTTP_ADDR', 'HTTP_PORT', 'PROTOCOL', 'REDIRECT_OTHER_PORT', 'SSH_DOMAIN', 'SSH_PORT', 'SSH_LISTEN_HOST', 'SSH_LISTEN_PORT', 'START_SSH_SERVER', 'DISABLE_SSH', 'CERT_FILE', 'KEY_FILE', 'LFS_JWT_SECRET', 'LFS_JWT_SECRET_URI'], 'security': ['INSTALL_LOCK', 'SECRET_KEY', 'SECRET_KEY_URI', 'INTERNAL_TOKEN', 'INTERNAL_TOKEN_URI'], 'oauth2': ['JWT_SECRET', 'JWT_SECRET_URI'], 'repository': ['ROOT'], 'cache': ['ADAPTER', 'HOST'], 'session': ['PROVIDER', 'PROVIDER_CONFIG'], 'queue': ['TYPE', 'CONN_STR'], 'indexer': ['ISSUE_INDEXER_TYPE', 'ISSUE_INDEXER_CONN_STR', 'ISSUE_INDEXER_HOST', 'ISSUE_INDEXER_PROTOCOL', 'ISSUE_INDEXER_USER', 'ISSUE_INDEXER_PASSWD', 'ISSUE_INDEXER_PASSWD_URI', 'REPO_INDEXER_ENABLED', 'REPO_INDEXER_TYPE', 'REPO_INDEXER_CONN_STR']}[self.section.lowerAscii()]))",message="config sets a key the operator owns"
type ConfigSection struct {
	// section of app.ini, e.g. service or cron.update_checker; DEFAULT is
	// the root section.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=128
	// +kubebuilder:validation:Pattern=`^[A-Za-z0-9]+(_[A-Za-z0-9]+)*([.-][A-Za-z0-9]+(_[A-Za-z0-9]+)*)*$`
	// +required
	Section string `json:"section"`

	// settings maps keys in the section to their values. Values can't
	// contain a line break or start or end with whitespace.
	// +kubebuilder:validation:MinProperties=1
	// +kubebuilder:validation:MaxProperties=128
	// +required
	Settings map[string]string `json:"settings"`
}

// ConfigFromSource sets one app.ini value from a Secret.
// +kubebuilder:validation:XValidation:rule="!self.section.matches('(?i)_0x[0-9a-f]+_') && !self.key.matches('(?i)_0x[0-9a-f]+_')",message="sections and keys can't hold _0X.._ escapes"
// +kubebuilder:validation:XValidation:rule="!self.section.lowerAscii().startsWith('queue.') || !(self.key.upperAscii() in ['TYPE', 'CONN_STR'])",message="the operator owns TYPE and CONN_STR in [queue.*]"
// +kubebuilder:validation:XValidation:rule="!(self.section.lowerAscii() in ['database', 'storage']) && !self.section.lowerAscii().startsWith('storage.')",message="the operator owns [database], [storage] and [storage.*]"
// +kubebuilder:validation:XValidation:rule="self.key.upperAscii() != 'STORAGE_TYPE' && !self.key.upperAscii().startsWith('MINIO_') && !self.key.upperAscii().startsWith('AZURE_BLOB_')",message="the operator owns STORAGE_TYPE, MINIO_* and AZURE_BLOB_* settings; use spec.objectStorage"
// +kubebuilder:validation:XValidation:rule="!(self.section.lowerAscii() in ['default', 'server', 'security', 'oauth2', 'repository', 'cache', 'session', 'queue', 'indexer']) || !(self.key.upperAscii() in {'default': ['RUN_USER', 'WORK_PATH'], 'server': ['APP_DATA_PATH', 'DOMAIN', 'ROOT_URL', 'LOCAL_ROOT_URL', 'HTTP_ADDR', 'HTTP_PORT', 'PROTOCOL', 'REDIRECT_OTHER_PORT', 'SSH_DOMAIN', 'SSH_PORT', 'SSH_LISTEN_HOST', 'SSH_LISTEN_PORT', 'START_SSH_SERVER', 'DISABLE_SSH', 'CERT_FILE', 'KEY_FILE', 'LFS_JWT_SECRET', 'LFS_JWT_SECRET_URI'], 'security': ['INSTALL_LOCK', 'SECRET_KEY', 'SECRET_KEY_URI', 'INTERNAL_TOKEN', 'INTERNAL_TOKEN_URI'], 'oauth2': ['JWT_SECRET', 'JWT_SECRET_URI'], 'repository': ['ROOT'], 'cache': ['ADAPTER', 'HOST'], 'session': ['PROVIDER', 'PROVIDER_CONFIG'], 'queue': ['TYPE', 'CONN_STR'], 'indexer': ['ISSUE_INDEXER_TYPE', 'ISSUE_INDEXER_CONN_STR', 'ISSUE_INDEXER_HOST', 'ISSUE_INDEXER_PROTOCOL', 'ISSUE_INDEXER_USER', 'ISSUE_INDEXER_PASSWD', 'ISSUE_INDEXER_PASSWD_URI', 'REPO_INDEXER_ENABLED', 'REPO_INDEXER_TYPE', 'REPO_INDEXER_CONN_STR']}[self.section.lowerAscii()])",message="configFrom sets a key the operator owns"
type ConfigFromSource struct {
	// section of app.ini, e.g. mailer or cron.update_checker; DEFAULT is
	// the root section.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=128
	// +kubebuilder:validation:Pattern=`^[A-Za-z0-9]+(_[A-Za-z0-9]+)*([.-][A-Za-z0-9]+(_[A-Za-z0-9]+)*)*$`
	// +required
	Section string `json:"section"`

	// key within the section, e.g. PASSWD. It is upper-cased.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=128
	// +kubebuilder:validation:Pattern=`^[A-Za-z0-9]+(_[A-Za-z0-9]+)*$`
	// +required
	Key string `json:"key"`

	// secretKeyRef selects the Secret key in the Gitea's namespace that
	// holds the value. The value can't contain a line break or start or end
	// with whitespace. When optional and missing, the key is left unset.
	// +required
	SecretKeyRef corev1.SecretKeySelector `json:"secretKeyRef"`
}

// IndexerSpec picks Gitea's search backends. Meilisearch and Elasticsearch
// are external services the user runs; their address is read from url.
// bleve keeps its index on the data volume. Indexes aren't backed up: the
// forge rebuilds them.
// +kubebuilder:validation:XValidation:rule="has(self.url) == ((has(self.issues) && self.issues in ['meilisearch', 'elasticsearch']) || (has(self.code) && self.code == 'elasticsearch'))",message="url is needed, and only allowed, when issues is meilisearch or elasticsearch, or code is elasticsearch"
// +kubebuilder:validation:XValidation:rule="!has(self.issues) || !has(self.code) || self.issues != 'meilisearch' || self.code != 'elasticsearch'",message="issues on meilisearch and code on elasticsearch need two services, but url names one"
// +kubebuilder:validation:XValidation:rule="!has(self.url) || !has(self.url.optional) || !self.url.optional",message="url can't be optional: the backends need it"
type IndexerSpec struct {
	// issues is the issue search backend: db (searching the database),
	// bleve, meilisearch or elasticsearch.
	// +kubebuilder:validation:Enum=db;bleve;meilisearch;elasticsearch
	// +kubebuilder:default:="db"
	// +optional
	Issues string `json:"issues,omitempty"`

	// code is the code search backend: off, bleve or elasticsearch.
	// +kubebuilder:validation:Enum=off;bleve;elasticsearch
	// +kubebuilder:default:="off"
	// +optional
	Code string `json:"code,omitempty"`

	// url references a Secret key holding the search service's URL, e.g.
	// http://elastic:password@elasticsearch.search.svc:9200 or
	// http://:masterkey@meilisearch.search.svc:7700. It can carry
	// credentials, so it's read from a Secret, which is watched: changing it
	// rolls the Gitea pod.
	// +optional
	URL *corev1.SecretKeySelector `json:"url,omitempty"`
}

// SMTPSpec configures Gitea's mailer.
// +kubebuilder:validation:XValidation:rule="has(self.user) == has(self.password)",message="user and password must be set together"
type SMTPSpec struct {
	// host of the SMTP server, without a port.
	// +kubebuilder:validation:MinLength=1
	// +required
	Host string `json:"host"`

	// port of the SMTP server. Defaults to 465 for smtps, 587 for
	// smtp+starttls and 25 for smtp.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=65535
	// +optional
	Port int32 `json:"port,omitempty"`

	// protocol used to talk to the server: smtps (implicit TLS),
	// smtp+starttls, or smtp (unencrypted).
	// +kubebuilder:validation:Enum=smtp;smtps;smtp+starttls
	// +kubebuilder:default:="smtp+starttls"
	// +optional
	Protocol string `json:"protocol,omitempty"`

	// from address of outgoing mail, e.g. "Gitea <gitea@example.com>".
	// +kubebuilder:validation:MinLength=1
	// +required
	From string `json:"from"`

	// user references a Secret key holding the SMTP username. Omit both user
	// and password for servers that don't require authentication.
	// +optional
	User *corev1.SecretKeySelector `json:"user,omitempty"`

	// password references a Secret key holding the SMTP password.
	// +optional
	Password *corev1.SecretKeySelector `json:"password,omitempty"`

	// skipVerify disables verification of the server's TLS certificate.
	// +optional
	SkipVerify bool `json:"skipVerify,omitempty"`

	// notifyMail enables email notifications to users (watched repos,
	// mentions, reviews). Defaults to true.
	// +optional
	NotifyMail *bool `json:"notifyMail,omitempty"`
}

// SSHServiceSpec configures the LoadBalancer Service that exposes SSH.
type SSHServiceSpec struct {
	// annotations added to the Service, e.g. to request a specific address
	// from MetalLB or a cloud load balancer.
	// +optional
	Annotations map[string]string `json:"annotations,omitempty"`

	// loadBalancerClass selects the load balancer implementation. It can only
	// be set when the Service is created.
	// +optional
	LoadBalancerClass *string `json:"loadBalancerClass,omitempty"`

	// loadBalancerIP requests a specific IP from load balancers that support
	// it, giving the instance a stable public address.
	// +optional
	LoadBalancerIP string `json:"loadBalancerIP,omitempty"`

	// loadBalancerSourceRanges restricts which client CIDRs can reach SSH.
	// +listType=atomic
	// +optional
	LoadBalancerSourceRanges []string `json:"loadBalancerSourceRanges,omitempty"`

	// externalTrafficPolicy of the Service. Local preserves client source IPs
	// and only routes to nodes running Gitea.
	// +kubebuilder:validation:Enum=Cluster;Local
	// +optional
	ExternalTrafficPolicy corev1.ServiceExternalTrafficPolicy `json:"externalTrafficPolicy,omitempty"`
}

// GatewaySpec routes external traffic to Gitea through Gateway API Gateways
// that already exist; the operator creates the routes, not the Gateways. TLS
// terminates on the Gateway's listener: its certificate is the Gateway
// owner's to provide, or the operator's to request with certificate. With
// spec.tls, Gitea serves HTTPS on its Service, and the operator creates a
// BackendTLSPolicy (Gateway API v1.4+) so the Gateway verifies Gitea's
// certificate against the issuer's CA. The routes' and policy's acceptance
// is reported in the GatewayReady condition.
type GatewaySpec struct {
	// parentRefs are the Gateways, or Gateway listeners (sectionName), the
	// HTTPRoute attaches to. A Gateway in another namespace must allow
	// routes from this one in its listener's allowedRoutes.
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=32
	// +listType=atomic
	// +required
	ParentRefs []gwv1.ParentReference `json:"parentRefs"`

	// host is the external hostname of the instance. It sets the HTTPRoute's
	// hostname and Gitea's ROOT_URL, DOMAIN and (unless sshHostname is set)
	// SSH_DOMAIN.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:example:=git.example.com
	// +required
	Host string `json:"host"`

	// annotations added to the routes.
	// +optional
	Annotations map[string]string `json:"annotations,omitempty"`

	// certificate requests a cert-manager Certificate for host, stored in the
	// Secret <name>-gateway-tls in this namespace. Reference that Secret from
	// the Gateways' HTTPS listener (certificateRefs); for Gateways in other
	// namespaces the operator creates a ReferenceGrant allowing it. Unset,
	// the listener's certificate is the Gateway owner's to provide.
	// +optional
	Certificate *CertificateIssuerSpec `json:"certificate,omitempty"`

	// ssh exposes git-over-SSH through a TCPRoute, an alternative to
	// externalSSH. It needs the TCPRoute CRD (standard channel from Gateway
	// API v1.5, experimental before) and a TCP listener on the Gateways.
	// +optional
	SSH *GatewaySSHSpec `json:"ssh,omitempty"`
}

// CertificateIssuerSpec selects the cert-manager issuer of the public
// certificate for spec.ingress or the Gateway listener. It is usually a
// public issuer such as ACME, unlike spec.certIssuer, which signs Gitea's
// in-cluster certificate.
type CertificateIssuerSpec struct {
	// issuer is the name of the cert-manager Issuer or ClusterIssuer.
	// Defaults to spec.certIssuer.
	// +optional
	Issuer string `json:"issuer,omitempty"`

	// issuerKind is ClusterIssuer or Issuer. Defaults to spec.certIssuerType.
	// +kubebuilder:validation:Enum=ClusterIssuer;Issuer
	// +optional
	IssuerKind string `json:"issuerKind,omitempty"`
}

// GatewaySSHSpec configures the TCPRoute that exposes SSH.
type GatewaySSHSpec struct {
	// enabled creates the TCPRoute; disabling it deletes it.
	// +required
	Enabled bool `json:"enabled"`

	// sectionName is the name of the Gateways' TCP listener for SSH. The
	// TCPRoute attaches to that listener on each Gateway in parentRefs.
	// When empty, it attaches to the Gateways as a whole, and their
	// listeners decide whether it binds.
	// +optional
	SectionName string `json:"sectionName,omitempty"`

	// port of the Gateways' SSH listener, advertised in SSH clone URLs.
	// Defaults to 22.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=65535
	// +optional
	Port int32 `json:"port,omitempty"`
}

type IngressSpec struct {
	// host is the instance's external hostname.
	// +kubebuilder:example:=git.local
	// +optional
	Host string `json:"host,omitempty"`

	// annotations added to the Ingress.
	// +optional
	Annotations map[string]string `json:"annotations,omitempty"`

	// certificate requests a cert-manager Certificate for host into the
	// Secret <name>-ingress-tls, which the Ingress serves. Unset, that Secret
	// is yours to provide, for example through cert-manager's ingress-shim
	// annotations. Not used with className openshift-default, whose router
	// serves its own certificate.
	// +optional
	Certificate *CertificateIssuerSpec `json:"certificate,omitempty"`

	// className is the IngressClass that serves the Ingress. Defaults to
	// "nginx". With "openshift-default", the OpenShift router serves it as
	// an edge Route with the router's default certificate: the TLS section
	// is left out, and when spec.tls is false the
	// route.openshift.io/termination: edge annotation is added (set that
	// annotation yourself to choose another termination).
	// +optional
	ClassName string `json:"className,omitempty"`
}

// ForgeStatus is the observed state of a Gitea or Forgejo instance.
type ForgeStatus struct {
	// conditions report the instance's state. "Ready" is True once Gitea's
	// API answers; DatabaseReady, CacheReady and InstanceReady report the
	// parts it waits for.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`

	// ready mirrors the Ready condition.
	// It is deprecated in favour of the Ready condition: it is still set,
	// and will be removed in a later release.
	// +required
	Ready bool `json:"ready"`

	// backup reports the instance's backups.
	// +optional
	Backup *GiteaBackupStatus `json:"backup,omitempty"`

	// image is the image the forge's pod last ran ready. Changes to
	// spec.image are checked against it.
	// +optional
	Image string `json:"image,omitempty"`

	// version is the forge release that image is: the one its tag names,
	// or for a tag that doesn't name one release (latest, nightly, 1.27,
	// a pre-release), the one the forge's API reports.
	// +optional
	Version string `json:"version,omitempty"`

	// host is the external hostname the instance is served at, from
	// spec.gateway.host or spec.ingress.host.
	// +kubebuilder:validation:MaxLength=253
	// +optional
	Host string `json:"host,omitempty"`
}

// GiteaBackupStatus reports a Gitea's backups.
type GiteaBackupStatus struct {
	// bucket is the bucket backups are written to.
	// +optional
	Bucket string `json:"bucket,omitempty"`

	// lastScheduleTime is when the schedule last created a Backup.
	// +optional
	LastScheduleTime *metav1.Time `json:"lastScheduleTime,omitempty"`

	// lastSuccessfulBackup is the most recent Backup that completed.
	// +optional
	LastSuccessfulBackup string `json:"lastSuccessfulBackup,omitempty"`

	// lastSuccessfulTime is when it completed.
	// +optional
	LastSuccessfulTime *metav1.Time `json:"lastSuccessfulTime,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status

// Forge is a Gitea or Forgejo instance (spec.image picks which), with its
// database, cache, configuration, ingress or Gateway routes, TLS, object
// storage and backups.
// +kubebuilder:printcolumn:name="Ready",type="string",JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Reason",type="string",priority=1,JSONPath=`.status.conditions[?(@.type=="Ready")].reason`
// +kubebuilder:printcolumn:name="Age",type="date",JSONPath=".metadata.creationTimestamp"
// +kubebuilder:printcolumn:name="Host",type="string",priority=1,JSONPath=".status.host"
// +kubebuilder:printcolumn:name="Rootless",type="boolean",priority=1,JSONPath=".spec.rootless"
// +kubebuilder:printcolumn:name="Image",type="string",priority=1,JSONPath=".status.image"
// +kubebuilder:printcolumn:name="Version",type="string",priority=1,JSONPath=".status.version"
type Forge struct {
	metav1.TypeMeta `json:",inline"`
	// metadata is the standard object metadata.
	// +optional
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// spec is the desired state of the forge.
	// +optional
	Spec ForgeSpec `json:"spec,omitempty"`
	// status is the observed state of the forge.
	// +optional
	Status ForgeStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// ForgeList is a list of Forge instances.
type ForgeList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	// items is the list of Forge instances.
	// +required
	Items []Forge `json:"items"`
}
