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

package controller

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math/big"
	"net"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/tools/events"
	"k8s.io/utils/clock"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"

	hclient "hyperspike.io/forge-operator/internal/client"

	certv1 "github.com/cert-manager/cert-manager/pkg/apis/certmanager/v1"
	cmetav1 "github.com/cert-manager/cert-manager/pkg/apis/meta/v1"
	cnpgv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	monitoringv1 "github.com/prometheus-operator/prometheus-operator/pkg/apis/monitoring/v1"
	zalandov1 "github.com/zalando/postgres-operator/pkg/apis/acid.zalan.do/v1"
	hyperv1 "hyperspike.io/forge-operator/api/v1"
	valkeyv1 "hyperspike.io/valkey-operator/api/v1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	netv1 "k8s.io/api/networking/v1"
	policyv1 "k8s.io/api/policy/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"
	gwv1a2 "sigs.k8s.io/gateway-api/apis/v1alpha2"
	gwv1b1 "sigs.k8s.io/gateway-api/apis/v1beta1"
)

func init() {
	buf := make([]byte, 1)
	if _, err := io.ReadFull(rand.Reader, buf); err != nil {
		panic(fmt.Sprintf("crypto/rand is unavailable: Read() failed %#v", err))
	}
}

func randString(n int) (string, error) {
	const letters = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz-"
	ret := make([]byte, n)
	for i := range n {
		num, err := rand.Int(rand.Reader, big.NewInt(int64(len(letters))))
		if err != nil {
			return "", err
		}
		ret[i] = letters[num.Int64()]
	}

	return string(ret), nil
}

const (
	GCS             = "gcs"
	S3              = "s3"
	Azure           = "azure"
	Gitea           = "gitea"
	Metrics         = "metrics"
	objectFinalizer = "object.hyperspike.io/finalizer"
	Cnpg            = "cnpg"
	DATABASE        = "database"
	PASSWORD        = "password"
	USERNAME        = "username"
	TLS             = "tls"
	_CERTS          = "/certs"
)

// ForgeReconciler reconciles a Gitea object
type ForgeReconciler struct {
	client.Client
	Recorder events.EventRecorder
	Scheme   *runtime.Scheme
	// OpenShift is set when the cluster is OpenShift. Rootless pods then
	// leave their UID, GID and fsGroup to the platform, which assigns them
	// from the namespace's range under the restricted-v2 SCC.
	OpenShift bool
	// OperatorNamespace is the namespace this operator runs in. Gitea's
	// NetworkPolicy admits it, since the operator calls Gitea's API.
	OperatorNamespace string
	// NewObjectClient builds the cloud client used to provision object
	// storage. Nil means hclient.NewObjectClient; tests replace it to record
	// the cloud resources the operator would create.
	NewObjectClient func(context.Context, *hclient.ObjectOpts) (hclient.ObjectClient, error)
	// EKSClusterName and EKSClusterRegion identify the EKS cluster the
	// operator runs in, for Gitea using EKS Pod Identity. The region defaults
	// to the bucket's.
	EKSClusterName   string
	EKSClusterRegion string
	// OIDCIssuer is the cluster's service account token issuer, for Gitea
	// using IRSA.
	OIDCIssuer string
	// WebhookAllowedHost is the operator's runner webhook host, which
	// Gitea's webhook allowlist ("external" by default) has to admit for
	// in-cluster deliveries. Empty when the webhook is disabled.
	WebhookAllowedHost string
	// Clock tells the time for key rotation. Nil means the real clock.
	Clock clock.PassiveClock
	// APIReader reads what mustn't come from a stale cache: the
	// StatefulSet's template, from which the upgrade guard tells whether
	// it released an upgrade. Nil means the client.
	APIReader client.Reader

	// watched records the Postgres and Valkey kinds SetupWithManager could
	// watch, whose status changes then requeue their Gitea. One whose CRD
	// was installed after the operator started isn't watched, and is polled.
	watched map[string]bool
}

// pollUnlessWatched is the result for waiting on a kind: nothing when the
// kind is watched and the Gitea controls the object, so its status change
// requeues the Gitea, and a short poll otherwise. Owns only maps objects
// whose controller is the Gitea; one the operator didn't create, such as a
// restored or pre-created cluster, has no such reference.
func (r *ForgeReconciler) pollUnlessWatched(kind string, controlled bool) ctrl.Result {
	if r.watched[kind] && controlled {
		return ctrl.Result{}
	}
	return ctrl.Result{RequeueAfter: 5 * time.Second}
}

// Kinds the Gitea reconciler waits on, for pollUnlessWatched.
const (
	kindZalando = "postgresql"
	kindCNPG    = "cnpg"
	kindValkey  = "valkey"
)

// +kubebuilder:rbac:groups=hyperspike.io,resources=forges,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=hyperspike.io,resources=valkeys,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=hyperspike.io,resources=forges/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=hyperspike.io,resources=forges/finalizers,verbs=update
// +kubebuilder:rbac:groups=cert-manager.io,resources=clusterissuers;issuers,verbs=get;list;watch
// +kubebuilder:rbac:groups=cert-manager.io,resources=certificates,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups="",resources=serviceaccounts;secrets;services,verbs=create;delete;get;list;watch;update;patch
// +kubebuilder:rbac:groups="",resources=pods,verbs=get;list;patch;update;watch;delete
// +kubebuilder:rbac:groups="",resources=endpoints,verbs=create;delete;deletecollection;get;list;patch;update;watch
// +kubebuilder:rbac:groups=apps,resources=statefulsets,verbs=create;delete;get;list;watch;update
// +kubebuilder:rbac:groups=rbac.authorization.k8s.io,resources=clusterrolebindings,verbs=create;delete;get;list;watch
// +kubebuilder:rbac:groups=acid.zalan.do,resources=postgresqls,verbs=create;delete;get;list;watch
// +kubebuilder:rbac:groups=postgresql.cnpg.io,resources=clusters,verbs=create;delete;get;list;watch
// +kubebuilder:rbac:groups=networking.k8s.io,resources=ingresses,verbs=create;delete;get;list;watch;update
// +kubebuilder:rbac:groups=gateway.networking.k8s.io,resources=httproutes;tcproutes;backendtlspolicies;referencegrants,verbs=create;delete;get;list;watch;update
// +kubebuilder:rbac:groups="",resources=configmaps,verbs=create;delete;get;list;watch;update
// +kubebuilder:rbac:groups=core,resources=events,verbs=create;patch
// +kubebuilder:rbac:groups=events.k8s.io,resources=events,verbs=create;patch
// +kubebuilder:rbac:groups=policy,resources=poddisruptionbudgets,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=monitoring.coreos.com,resources=servicemonitors,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=rbac.authorization.k8s.io,resources=rolebindings;roles,verbs=create;delete;get;list;watch;update

// Reconcile brings a Gitea's objects in line with its spec. The status is
// built in memory as the reconcile goes and written once, at the end, so
// every reconcile reports the instance as it found it, including errors part
// way through.
func (r *ForgeReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := log.FromContext(ctx)

	var gitea hyperv1.Forge
	if err := r.Get(ctx, req.NamespacedName, &gitea); err != nil {
		if errors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		logger.Error(err, "failed to get Gitea")
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	// Deletion is handled before anything is provisioned: a Gitea being
	// deleted mustn't recreate its database or bucket, and its cleanup
	// mustn't wait for a database that may be down or already deleted.
	if gitea.GetDeletionTimestamp() != nil {
		return ctrl.Result{}, r.finalizeGitea(ctx, &gitea)
	}
	before := gitea.Status.DeepCopy()
	// A Forge made from a Gitea waits until the Gitea's objects are moved to
	// it; until then they are the Gitea's, and the Forge would fail to take
	// them. The Gitea is watched, so its migrating requeues the Forge.
	migrating, err := r.migratingFromGitea(ctx, &gitea)
	if err != nil {
		return ctrl.Result{}, err
	}
	if migrating {
		markReady(&gitea, false, reasonMigrating,
			fmt.Sprintf("waiting for the objects of Gitea %s to move to this Forge", gitea.Name))
		return ctrl.Result{}, r.writeGiteaStatus(ctx, &gitea, before)
	}
	res, err := r.reconcileGitea(ctx, &gitea)
	if serr := r.writeGiteaStatus(ctx, &gitea, before); serr != nil {
		if err != nil {
			logger.Error(serr, "failed to write Gitea status")
			return res, err
		}
		if errors.IsConflict(serr) {
			// Read from a stale cache; the next reconcile reads the newer
			// object and builds its status again.
			return ctrl.Result{RequeueAfter: time.Second}, nil
		}
		return res, serr
	}
	return res, err
}

//nolint:unparam,gocyclo
func (r *ForgeReconciler) reconcileGitea(ctx context.Context, gitea *hyperv1.Forge) (ctrl.Result, error) {
	logger := log.FromContext(ctx)
	r.markForgeVersion(gitea)
	// Before anything is built from spec.image, which a held upgrade
	// replaces with the image the pod runs.
	if err := r.guardImage(ctx, gitea); err != nil {
		return ctrl.Result{}, err
	}
	gitea.Status.Host = statusHost(gitea)
	if !r.postgresServed(gitea) {
		msg := fmt.Sprintf("spec.postgres.provider is %q, but its operator's CRD isn't installed", postgresProvider(gitea))
		if c := meta.FindStatusCondition(gitea.Status.Conditions, conditionDatabaseReady); c == nil || c.Reason != reasonPostgresOperatorMissing {
			r.Recorder.Eventf(gitea, nil, corev1.EventTypeWarning, reasonPostgresOperatorMissing, "Database", "%s", msg)
		}
		markGitea(gitea, conditionDatabaseReady, metav1.ConditionFalse, reasonPostgresOperatorMissing, msg)
		markReady(gitea, false, reasonPostgresOperatorMissing, msg)
		// Without the CRD there's nothing to watch; look again later.
		return ctrl.Result{RequeueAfter: time.Minute}, nil
	}
	if gitea.Spec.Postgres.Provider == Cnpg {
		if err := r.upsertCNPG(ctx, gitea); err != nil {
			return ctrl.Result{}, err
		}
	} else {
		if err := r.upsertPG(ctx, gitea); err != nil {
			return ctrl.Result{}, err
		}
	}
	if gitea.Spec.Prometheus {
		if err := r.upsertServiceMonitorPG(ctx, gitea); err != nil {
			return ctrl.Result{}, err
		}
		if err := r.upsertMetricsServicePG(ctx, gitea); err != nil {
			return ctrl.Result{}, err
		}
	}
	if gitea.Spec.Valkey {
		if err := r.upsertValkey(ctx, gitea); err != nil {
			return ctrl.Result{}, err
		}
		vkUp, vkControlled, err := r.valkeyRunning(ctx, gitea)
		if err != nil {
			return ctrl.Result{}, err
		}
		if !vkUp {
			markGitea(gitea, conditionCacheReady, metav1.ConditionFalse, "Provisioning", "valkey still provisioning")
			markReady(gitea, false, reasonCacheNotReady, "waiting for Valkey")
			return r.pollUnlessWatched(kindValkey, vkControlled), nil
		}
		if !meta.IsStatusConditionTrue(gitea.Status.Conditions, conditionCacheReady) {
			r.Recorder.Eventf(gitea, nil, corev1.EventTypeNormal, "Running",
				"CacheUp", "Valkey %s is running", gitea.Name+"-valkey")
		}
		markGitea(gitea, conditionCacheReady, metav1.ConditionTrue, "Running", "valkey ready")
	} else {
		if err := r.deleteValkey(ctx, gitea); err != nil {
			return ctrl.Result{}, err
		}
		meta.RemoveStatusCondition(&gitea.Status.Conditions, conditionCacheReady)
	}
	pgUp, pgControlled, err := r.pgRunning(ctx, gitea)
	if err != nil {
		return ctrl.Result{}, err
	}
	if !pgUp {
		markGitea(gitea, conditionDatabaseReady, metav1.ConditionFalse, "Provisioning", "database still provisioning")
		markReady(gitea, false, reasonDatabaseNotReady, "waiting for Postgres")
		kind := kindZalando
		if gitea.Spec.Postgres.Provider == Cnpg {
			kind = kindCNPG
		}
		return r.pollUnlessWatched(kind, pgControlled), nil
	}
	if !meta.IsStatusConditionTrue(gitea.Status.Conditions, conditionDatabaseReady) {
		r.Recorder.Eventf(gitea, nil, corev1.EventTypeNormal, "Running",
			"DatabaseUp", "Postgres %s is running", postgresName(gitea))
	}
	markGitea(gitea, conditionDatabaseReady, metav1.ConditionTrue, "Running", "database ready")
	if gitea.Spec.TLS {
		if err := r.upsertCertificate(ctx, gitea); err != nil {
			return ctrl.Result{}, err
		}
	}
	// The ServiceAccount comes first: workload identity annotates it.
	if err := r.upsertGiteaSa(ctx, gitea); err != nil {
		return ctrl.Result{}, err
	}
	var object objectAccess
	if gitea.Spec.ObjectStorage != nil {
		var err error
		if object, err = r.upsertObject(ctx, gitea); err != nil {
			return ctrl.Result{}, err
		}
	}
	access, secret := object.access, object.secret

	if gitea.Spec.Prometheus {
		if err := r.upsertServiceMonitor(ctx, gitea); err != nil {
			return ctrl.Result{}, err
		}
		if err := r.upsertMetricsService(ctx, gitea); err != nil {
			return ctrl.Result{}, err
		}
	}
	if err := r.upsertGiteaSvc(ctx, gitea); err != nil {
		return ctrl.Result{}, err
	}
	if err := r.upsertSSHService(ctx, gitea); err != nil {
		return ctrl.Result{}, err
	}
	if err := r.upsertGiteaRole(ctx, gitea); err != nil {
		return ctrl.Result{}, err
	}
	if err := r.upsertGiteaRoleBinding(ctx, gitea); err != nil {
		return ctrl.Result{}, err
	}
	password, err := r.getValkeyPassword(ctx, gitea)
	if err != nil {
		return ctrl.Result{}, err
	}
	metricsToken, err := r.metricsToken(ctx, gitea)
	if err != nil {
		return ctrl.Result{}, err
	}
	inlineConfig := map[string]string{
		"_generals_": "",
		"cache":      cacheSvc(gitea, password),
		/* "database": `DB_TYPE=postgres
		HOST=gitea-postgresql-ha-pgpool.default.svc.cluster.local:5432
		NAME=gitea
		PASSWD=gitea
		USER=gitea`, */
		"metrics":    metricsSvc(gitea, metricsToken),
		"queue":      queueSvc(gitea, password),
		"repository": "ROOT=/data/git/gitea-repositories",
		"security":   "INSTALL_LOCK=true",
		"server":     serverSvc(gitea),
		"session":    sessionSvc(gitea, password),
	}
	if gitea.Spec.ObjectStorage != nil {
		inlineConfig["storage"] = storageSvc(gitea, access, secret)
		inlineConfig["storage.lfs"] = storageSvc(gitea, access, secret)
		inlineConfig["attachment"] = storageSvc(gitea, access, secret)
		inlineConfig["storage.attachment"] = storageSvc(gitea, access, secret)
		inlineConfig["storage.avatars"] = storageSvc(gitea, access, secret)
		inlineConfig["storage.packages"] = storageSvc(gitea, access, secret)
		inlineConfig["storage.action_log"] = storageSvc(gitea, access, secret)
		inlineConfig["storage.action_artifacts"] = storageSvc(gitea, access, secret)
	}
	mailer, err := r.mailerConfig(ctx, gitea)
	if err != nil {
		return ctrl.Result{}, err
	}
	maps.Copy(inlineConfig, mailer)
	if r.WebhookAllowedHost != "" {
		inlineConfig["webhook"] = "ALLOWED_HOST_LIST=external," + r.WebhookAllowedHost
	}
	// spec.indexer and the user's own settings go last, over the
	// operator's defaults.
	ok, err := r.userConfig(ctx, gitea, inlineConfig)
	if err != nil {
		return ctrl.Result{}, err
	}
	if !ok {
		// The user's settings can't be applied, so the pod keeps the ones
		// it runs with; the referenced Secrets and the Gitea are watched.
		// The rest of the reconcile goes on, so a rotated object storage
		// key still reaches the pod and backups stay scheduled.
		held, err := r.heldUserConfig(ctx, gitea, inlineConfig)
		if err != nil || !held {
			// Without a config yet there's no pod to keep running.
			return ctrl.Result{RequeueAfter: object.requeue}, err
		}
	}
	if err := r.upsertSecret(ctx, gitea, gitea.Name+"-inline-config", inlineConfig, false); err != nil {
		return ctrl.Result{}, err
	}

	rs, err := randString(14)
	if err != nil {
		return ctrl.Result{}, err
	}
	if err := r.upsertSecret(ctx, gitea, gitea.Name+"-admin", map[string]string{USERNAME: Gitea, PASSWORD: rs}, true); err != nil {
		return ctrl.Result{}, err
	}
	// The pod mounts this Secret; hashing it into the pod template rolls
	// the pod through the StatefulSet whenever Gitea's config changes.
	hashed := []map[string]string{inlineConfig}
	if object.role != "" {
		// IRSA's credentials are injected when the pod is created, so a new
		// role needs a new pod.
		hashed = append(hashed, map[string]string{"object-role": object.role})
	}
	if sa := saAnnotations(gitea); len(sa) > 0 {
		// Identity webhooks (EKS, AKS) read the ServiceAccount's
		// annotations when a pod is created, so changing them needs a new
		// pod. Left out when empty, so Giteas without them keep their hash.
		hashed = append(hashed, map[string]string{"service-account": configHash(sa)})
	}
	if err := r.upsertGiteaSts(ctx, gitea, configHash(hashed...)); err != nil {
		return ctrl.Result{}, err
	}
	// The init scripts once lived in these Secrets; anvil's init
	// subcommands replaced them. Delete them only now that the
	// StatefulSet's template no longer mounts them, so a pod recreated
	// from the old template can't be left without its volumes.
	if err := r.deleteStaleInitSecrets(ctx, gitea); err != nil {
		return ctrl.Result{}, err
	}
	if err := r.upsertPDB(ctx, gitea); err != nil {
		return ctrl.Result{}, err
	}
	if err := r.reconcileIngressCertificate(ctx, gitea); err != nil {
		return ctrl.Result{}, err
	}
	if err := r.upsertGiteaIngress(ctx, gitea); err != nil {
		return ctrl.Result{}, err
	}
	if err := r.upsertGateway(ctx, gitea); err != nil {
		return ctrl.Result{}, err
	}
	if err := r.upsertNetworkPolicies(ctx, gitea); err != nil {
		return ctrl.Result{}, err
	}

	up, err := r.instanceUp(ctx, gitea)
	if err != nil {
		return ctrl.Result{}, err
	}
	if !up {
		markGitea(gitea, conditionInstanceReady, metav1.ConditionFalse, "PodNotReady", "waiting for the Gitea pod")
		markReady(gitea, false, reasonInstanceNotReady, "waiting for the Gitea pod")
		// The StatefulSet is owned; its pod becoming ready requeues the Gitea.
		return ctrl.Result{}, nil
	}
	markGitea(gitea, conditionInstanceReady, metav1.ConditionTrue, "PodReady", "pod up")
	// The pod is up, so its init containers, including the restore, ran.
	r.markRestored(gitea)
	if err := r.recordImage(ctx, gitea); err != nil {
		return ctrl.Result{}, err
	}
	if err := r.apiUp(ctx, gitea); err != nil {
		logger.Info("Gitea's API isn't answering yet", "error", err.Error())
		markReady(gitea, false, reasonAPIUnavailable, "Gitea's API isn't answering: "+err.Error())
		return ctrl.Result{RequeueAfter: time.Second * 5}, nil
	}
	r.recordAPIVersion(ctx, gitea)
	if c := meta.FindStatusCondition(gitea.Status.Conditions, conditionConfigReady); c != nil && c.Status == metav1.ConditionFalse {
		markReady(gitea, false, reasonConfigInvalid, c.Message)
	} else {
		markReady(gitea, true, "Available", "Gitea's API is up")
	}
	if err := r.adminToken(ctx, gitea); err != nil {
		return ctrl.Result{RequeueAfter: time.Second * 5}, nil
	}

	backupIn, err := r.scheduleBackups(ctx, gitea)
	if err != nil {
		return ctrl.Result{}, err
	}

	// Come back when the object storage key next needs rotating, or the
	// next backup is due.
	return ctrl.Result{RequeueAfter: minNonZero(object.requeue, backupIn)}, nil
}

func labels(name string) map[string]string {
	return map[string]string{
		"app.kubernetes.io/name":      Gitea,
		"app.kubernetes.io/instance":  name,
		"app.kubernetes.io/component": "deployment",
		"app.kubernetes.io/part-of":   Gitea,
	}
}

// upsertCNPG - Create or update a CNPG cluster {{{
func (r *ForgeReconciler) upsertCNPG(ctx context.Context, gitea *hyperv1.Forge) error {
	logger := log.FromContext(ctx)
	l := labels(gitea.Name)
	l["app.kubernetes.io/component"] = DATABASE

	cnpg := &cnpgv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{
			Name:      gitea.Name + "-db",
			Namespace: gitea.Namespace,
			Labels:    l,
		},
		Spec: cnpgv1.ClusterSpec{
			Instances: 2,
			ImageName: defaultImage(cnpgImage),
			StorageConfiguration: cnpgv1.StorageConfiguration{
				Size: sizeString(databaseSize(gitea)),
			},
			Bootstrap: &cnpgv1.BootstrapConfiguration{
				InitDB: &cnpgv1.BootstrapInitDB{
					Database: gitea.Name,
					Owner:    gitea.Name,
				},
			},
			Resources: postgresResources(gitea),
		},
	}

	if err := controllerutil.SetControllerReference(gitea, cnpg, r.Scheme); err != nil {
		return err
	}
	existing := &cnpgv1.Cluster{}
	err := r.Get(ctx, types.NamespacedName{Name: gitea.Name + "-db", Namespace: gitea.Namespace}, existing)
	if err != nil && errors.IsNotFound(err) {
		r.Recorder.Eventf(gitea, nil, corev1.EventTypeNormal, "Creating",
			"ClusterCreate", "CNPG Cluster %s is being created", gitea.Name+"-db")
		if err := r.Create(ctx, cnpg); err != nil {
			logger.Error(err, "failed to create CNPG cluster")
			return err
		}
		return nil
	} else if err != nil {
		return err
	}
	changed := false
	// CNPG grows its PVCs when storage.size grows and the StorageClass allows
	// expansion.
	if size, grow := growSize(r.Recorder, gitea, "database", existing.Spec.StorageConfiguration.Size, databaseSize(gitea)); grow {
		existing.Spec.StorageConfiguration.Size = size
		changed = true
	}
	// CNPG rolls the instances onto new resources, replicas first.
	if !equality.Semantic.DeepEqual(existing.Spec.Resources, cnpg.Spec.Resources) {
		existing.Spec.Resources = cnpg.Spec.Resources
		changed = true
	}
	// A new default image or --image-registry rolls the instances onto it,
	// replicas first. The major version stays 17, so it is a minor update.
	if existing.Spec.ImageName != cnpg.Spec.ImageName {
		existing.Spec.ImageName = cnpg.Spec.ImageName
		changed = true
	}
	if !changed {
		return nil
	}
	if err := r.Update(ctx, existing); err != nil {
		logger.Error(err, "failed to update CNPG cluster")
		return err
	}
	return nil
}

// }}}

// upsertPG - Create or update a postgres cluster {{{
func (r *ForgeReconciler) upsertPG(ctx context.Context, gitea *hyperv1.Forge) error {
	logger := log.FromContext(ctx)
	if err := r.upsertPostgresPodBinding(ctx, gitea); err != nil {
		return err
	}
	l := labels(gitea.Name)
	l["app.kubernetes.io/component"] = DATABASE
	pg := &zalandov1.Postgresql{
		ObjectMeta: metav1.ObjectMeta{
			Name:      gitea.Name + "-" + gitea.Name,
			Namespace: gitea.Namespace,
			Labels:    l,
		},
		Spec: zalandov1.PostgresSpec{
			TeamID: gitea.Name,
			Volume: zalandov1.Volume{
				Size: sizeString(databaseSize(gitea)),
			},
			NumberOfInstances: int32(2),
			Resources:         zalandoResources(postgresResources(gitea)),
			Users: map[string]zalandov1.UserFlags{
				gitea.Name: {
					"superuser",
					"createdb",
				},
			},
			Databases: map[string]string{
				gitea.Name: gitea.Name,
			},
			PostgresqlParam: zalandov1.PostgresqlParam{
				PgVersion: "17",
				Parameters: map[string]string{
					"shared_preload_libraries": "bg_mon,pg_stat_statements,pgextwlist,pg_auth_mon,set_user,timescaledb,pg_cron,pg_stat_kcache,pgaudit",
				},
			},
		},
	}
	if gitea.Spec.Prometheus {
		pg.Spec.Sidecars = []zalandov1.Sidecar{
			{
				Name:        "exporter",
				DockerImage: defaultImage(postgresExporterImage),
				Ports: []corev1.ContainerPort{
					{
						Name:          "metrics",
						ContainerPort: 9187,
						Protocol:      corev1.ProtocolTCP,
					},
				},
				Env: []corev1.EnvVar{
					{
						Name:  "DATA_SOURCE_URI",
						Value: "localhost:5432/postgres?sslmode=disable",
					},
					{
						Name: "DATA_SOURCE_USER",
						ValueFrom: &corev1.EnvVarSource{
							SecretKeyRef: &corev1.SecretKeySelector{
								Key: USERNAME,
								LocalObjectReference: corev1.LocalObjectReference{
									Name: "postgres." + gitea.Name + "-" + gitea.Name + ".credentials.postgresql.acid.zalan.do",
								},
							},
						},
					},
					{
						Name: "DATA_SOURCE_PASS",
						ValueFrom: &corev1.EnvVarSource{
							SecretKeyRef: &corev1.SecretKeySelector{
								Key: PASSWORD,
								LocalObjectReference: corev1.LocalObjectReference{
									Name: "postgres." + gitea.Name + "-" + gitea.Name + ".credentials.postgresql.acid.zalan.do",
								},
							},
						},
					},
				},
			},
		}
	}

	pg.Annotations = map[string]string{postgresResourcesHashKey: zalandoResourcesHash(pg.Spec.Resources)}
	if err := controllerutil.SetControllerReference(gitea, pg, r.Scheme); err != nil {
		return err
	}
	existing := &zalandov1.Postgresql{}
	err := r.Get(ctx, types.NamespacedName{Name: gitea.Name + "-" + gitea.Name, Namespace: gitea.Namespace}, existing)
	if err != nil && errors.IsNotFound(err) {
		r.Recorder.Eventf(gitea, nil, corev1.EventTypeNormal, "Creating",
			"CreateDB", "Postgres %s is being created", gitea.Name+"-"+gitea.Name)
		if err := r.Create(ctx, pg); err != nil {
			logger.Error(err, "failed to create postgres")
			return err
		}
		return nil
	} else if err != nil {
		return err
	}
	changed := false
	// The Zalando operator grows its PVCs when volume.size grows and the
	// StorageClass allows expansion.
	if size, grow := growSize(r.Recorder, gitea, "database", existing.Spec.Size, databaseSize(gitea)); grow {
		existing.Spec.Size = size
		changed = true
	}
	// The Zalando operator rolls the instances onto new resources.
	if hash := zalandoResourcesHash(pg.Spec.Resources); existing.Annotations[postgresResourcesHashKey] != hash {
		existing.Spec.Resources = pg.Spec.Resources
		if existing.Annotations == nil {
			existing.Annotations = map[string]string{}
		}
		existing.Annotations[postgresResourcesHashKey] = hash
		changed = true
	}
	// The exporter sidecar follows spec.prometheus, a new default image and
	// --image-registry; the Zalando operator rolls the instances onto it.
	if !equality.Semantic.DeepEqual(existing.Spec.Sidecars, pg.Spec.Sidecars) {
		existing.Spec.Sidecars = pg.Spec.Sidecars
		changed = true
	}
	if !changed {
		return nil
	}
	if err := r.Update(ctx, existing); err != nil {
		logger.Error(err, "failed to update postgres")
		return err
	}
	return nil
}

// }}}

// pgRunning - check the postgres CR for state {{{
// pgRunning reports whether the Gitea's Postgres cluster is up, and whether
// the Gitea controls it.
func (r *ForgeReconciler) pgRunning(ctx context.Context, gitea *hyperv1.Forge) (up, controlled bool, err error) {
	if gitea.Spec.Postgres.Provider == Cnpg {
		cnpg := &cnpgv1.Cluster{}
		if err := r.Get(ctx, types.NamespacedName{Name: gitea.Name + "-db", Namespace: gitea.Namespace}, cnpg); err != nil {
			return false, false, client.IgnoreNotFound(err)
		}
		return cnpg.Status.Phase == cnpgv1.PhaseHealthy, metav1.IsControlledBy(cnpg, gitea), nil
	}
	pg := &zalandov1.Postgresql{}
	if err := r.Get(ctx, types.NamespacedName{Name: gitea.Name + "-" + gitea.Name, Namespace: gitea.Namespace}, pg); err != nil {
		return false, false, client.IgnoreNotFound(err)
	}
	return pg.Status.PostgresClusterStatus == "Running", metav1.IsControlledBy(pg, gitea), nil
}

// }}}

// upsertValkey - Create or update a valkey cluster {{{
func (r *ForgeReconciler) upsertValkey(ctx context.Context, gitea *hyperv1.Forge) error {
	logger := log.FromContext(ctx)
	l := labels(gitea.Name)
	l["app.kubernetes.io/component"] = "cache"
	vk := &valkeyv1.Valkey{
		ObjectMeta: metav1.ObjectMeta{
			Name:      gitea.Name + "-valkey",
			Namespace: gitea.Namespace,
			Labels:    l,
		},
		Spec: valkeyv1.ValkeySpec{
			Shards:            3,
			VolumePermissions: true,
			Prometheus:        gitea.Spec.Prometheus,
			PrometheusLabels:  gitea.Spec.PrometheusLabels,
		},
	}
	if gitea.Spec.TLS {
		vk.Spec.TLS = true
		vk.Spec.CertIssuer = gitea.Spec.CertIssuer
		vk.Spec.CertIssuerType = gitea.Spec.CertIssuerType
	}
	if err := controllerutil.SetControllerReference(gitea, vk, r.Scheme); err != nil {
		return err
	}
	err := r.Get(ctx, types.NamespacedName{Name: gitea.Name + "-valkey", Namespace: gitea.Namespace}, vk)
	if err != nil && errors.IsNotFound(err) {
		r.Recorder.Eventf(gitea, nil, corev1.EventTypeNormal, "Creating",
			"CreateCache", "Valkey %s is being created", gitea.Name+"-valkey")
		if err := r.Create(ctx, vk); err != nil {
			logger.Error(err, "failed to create valkey")
			return err
		}
	} else {
		return err
	}
	return nil
}

// deleteValkey deletes the Valkey cluster the Gitea created, once
// spec.valkey is off: the same reconcile moves Gitea's cache, sessions and
// queues back to memory and the database, rolling the pod. A Valkey the
// Gitea doesn't control is left alone, as is a cluster without the Valkey
// operator's CRD.
func (r *ForgeReconciler) deleteValkey(ctx context.Context, gitea *hyperv1.Forge) error {
	vk := &valkeyv1.Valkey{}
	err := r.Get(ctx, types.NamespacedName{Name: gitea.Name + "-valkey", Namespace: gitea.Namespace}, vk)
	if errors.IsNotFound(err) || meta.IsNoMatchError(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !metav1.IsControlledBy(vk, gitea) || vk.DeletionTimestamp != nil {
		return nil
	}
	if err := r.Delete(ctx, vk); client.IgnoreNotFound(err) != nil {
		return err
	}
	r.Recorder.Eventf(gitea, vk, corev1.EventTypeNormal, "Deleted",
		"CacheDelete", "Valkey %s deleted, since spec.valkey is off", vk.Name)
	return nil
}

// }}}

// valkeyRunning - check the valkey CR for state {{{
// valkeyRunning reports whether the Gitea's Valkey is ready, and whether the
// Gitea controls it.
func (r *ForgeReconciler) valkeyRunning(ctx context.Context, gitea *hyperv1.Forge) (up, controlled bool, err error) {
	vk := &valkeyv1.Valkey{}
	if err := r.Get(ctx, types.NamespacedName{Name: gitea.Name + "-valkey", Namespace: gitea.Namespace}, vk); err != nil {
		return false, false, client.IgnoreNotFound(err)
	}
	return vk.Status.Ready, metav1.IsControlledBy(vk, gitea), nil
}

// }}}

func serverSvc(gitea *hyperv1.Forge) string {
	hostname := externalHost(gitea)
	service := `APP_DATA_PATH=/data
DOMAIN=` + hostname + `
ENABLE_PPROF=false
HTTP_PORT=3000
PROTOCOL=http
ROOT_URL=https://` + hostname + `
SSH_DOMAIN=` + sshDomain(gitea, hostname) + `
SSH_LISTEN_PORT=2222
SSH_PORT=` + fmt.Sprint(sshPort(gitea)) + `
START_SSH_SERVER=true`
	if gitea.Spec.TLS {
		service = `APP_DATA_PATH=/data
DOMAIN=` + hostname + `
ENABLE_PPROF=false
HTTP_PORT=3000
PROTOCOL=https
ROOT_URL=https://` + hostname + `
SSH_DOMAIN=` + sshDomain(gitea, hostname) + `
SSH_LISTEN_PORT=2222
SSH_PORT=` + fmt.Sprint(sshPort(gitea)) + `
START_SSH_SERVER=true
CERT_FILE=/certs/tls.crt
KEY_FILE=/certs/tls.key`
	}
	return service
}

func cacheSvc(gitea *hyperv1.Forge, password string) string {
	cache := "ADAPTER=memory"
	if gitea.Spec.Valkey {
		cache = `ADAPTER=redis
HOST=redis+cluster://:` + password + "@" + gitea.Name + "-valkey." + gitea.Namespace + ".svc:6379/0?pool_size=100&idle_timeout=180s&"
		if gitea.Spec.TLS {
			cache = `ADAPTER=redis
HOST=rediss+cluster://:` + password + "@" + gitea.Name + "-valkey." + gitea.Namespace + ".svc:6379/0?pool_size=100&idle_timeout=180s&skipverify=true"
		}
	}
	return cache
}

func storageSvc(gitea *hyperv1.Forge, access, secret string) string {
	storage := `TYPE=local`
	if objectStorageType(gitea) == Azure {
		// Gitea's azureblob storage authenticates only with an account key;
		// access names which of the account's two keys secret is.
		account := hclient.AzureAccountName(objectBucketName(gitea))
		endPoint := gitea.Spec.ObjectStorage.Endpoint
		if endPoint == "" {
			endPoint = hclient.AzureBlobURL(account, "")
		}
		return `STORAGE_TYPE=azureblob
AZURE_BLOB_ENDPOINT=` + endPoint + `
AZURE_BLOB_ACCOUNT_NAME=` + account + `
AZURE_BLOB_ACCOUNT_KEY=` + secret + `
AZURE_BLOB_CONTAINER=` + hclient.AzureContainer
	}
	if gitea.Spec.ObjectStorage != nil {
		region := objectStorageRegion(gitea)
		endPoint := gitea.Spec.ObjectStorage.Endpoint
		if endPoint == "" && gitea.Spec.ObjectStorage.Type == GCS {
			endPoint = "storage.googleapis.com"
		}
		if endPoint == "" && gitea.Spec.ObjectStorage.Type == S3 {
			endPoint = fmt.Sprintf("s3.%s.amazonaws.com", region)
		}
		storage = `STORAGE_TYPE=minio
MINIO_ACCESS_KEY_ID=` + access + `
MINIO_ENDPOINT=` + endPoint + `
MINIO_SECRET_ACCESS_KEY=` + secret + `
MINIO_LOCATION=` + region + `
MINIO_USE_SSL=true
MINIO_BUCKET=` + objectBucketName(gitea)
	}
	return storage
}

func sessionSvc(gitea *hyperv1.Forge, password string) string {
	session := "PROVIDER=db"
	if gitea.Spec.Valkey {
		session = `PROVIDER=redis
PROVIDER_CONFIG=redis+cluster://:` + password + "@" + gitea.Name + "-valkey." + gitea.Namespace + ".svc:6379/0?pool_size=100&idle_timeout=180s&"
		if gitea.Spec.TLS {
			session = `PROVIDER=redis
PROVIDER_CONFIG=rediss+cluster://:` + password + "@" + gitea.Name + "-valkey." + gitea.Namespace + ".svc:6379/0?pool_size=100&idle_timeout=180s&skipverify=true"
		}
	}
	return session
}

func queueSvc(gitea *hyperv1.Forge, password string) string {
	queue := "TYPE=level"
	if gitea.Spec.Valkey {
		queue = `TYPE=redis
CONN_STR=redis+cluster://:` + password + "@" + gitea.Name + "-valkey." + gitea.Namespace + ".svc:6379/0?pool_size=100&idle_timeout=180s&"
		if gitea.Spec.TLS {
			queue = `TYPE=redis
CONN_STR=rediss+cluster://:` + password + "@" + gitea.Name + "-valkey." + gitea.Namespace + ".svc:6379/0?pool_size=100&idle_timeout=180s&skipverify=true"
		}
	}
	return queue
}

// metricsSvc renders the [metrics] section. Gitea serves /metrics to anyone
// without a TOKEN, and its HTTP port is the one the Ingress and routes
// expose, so the endpoint always requires the token.
func metricsSvc(gitea *hyperv1.Forge, token string) string {
	metrics := "ENABLED=false"
	if gitea.Spec.Prometheus {
		metrics = `ENABLED=true
ENABLED_ISSUE_BY_REPOSITORY=true
ENABLED_ISSUE_BY_LABEL=false
TOKEN=` + token
	}
	return metrics
}

// metricsTokenSecret names the Secret holding the bearer token Prometheus
// scrapes Gitea's /metrics with.
func metricsTokenSecret(gitea *hyperv1.Forge) string {
	return gitea.Name + "-metrics-token"
}

// metricsTokenKey is the key of the token in metricsTokenSecret.
const metricsTokenKey = "token"

// metricsToken returns the token /metrics requires, creating its Secret the
// first time. It is "" without spec.prometheus, when metrics are off.
func (r *ForgeReconciler) metricsToken(ctx context.Context, gitea *hyperv1.Forge) (string, error) {
	if !gitea.Spec.Prometheus {
		return "", nil
	}
	token, err := randString(32)
	if err != nil {
		return "", err
	}
	if err := r.upsertSecret(ctx, gitea, metricsTokenSecret(gitea), map[string]string{metricsTokenKey: token}, true); err != nil {
		return "", err
	}
	secret := &corev1.Secret{}
	if err := r.Get(ctx, types.NamespacedName{Name: metricsTokenSecret(gitea), Namespace: gitea.Namespace}, secret); err != nil {
		return "", err
	}
	if v := string(secret.Data[metricsTokenKey]); v != "" {
		return v, nil
	}
	return "", fmt.Errorf("secret %s has no %s", metricsTokenSecret(gitea), metricsTokenKey)
}

func (r *ForgeReconciler) getValkeyPassword(ctx context.Context, gitea *hyperv1.Forge) (string, error) {
	if !gitea.Spec.Valkey {
		return "", nil
	}
	vk := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      gitea.Name + "-valkey",
			Namespace: gitea.Namespace,
		},
	}
	if err := r.Get(ctx, types.NamespacedName{Name: gitea.Name + "-valkey", Namespace: gitea.Namespace}, vk); err != nil {
		return "", err
	}
	_, ok := vk.Data[PASSWORD]
	if !ok {
		return "", fmt.Errorf("password not found")
	}
	return string(vk.Data[PASSWORD]), nil
}

func (r *ForgeReconciler) getCertManagerIp(ctx context.Context) (string, error) {
	logger := log.FromContext(ctx)
	pods := &corev1.PodList{}
	l := map[string]string{
		"app.kubernetes.io/component": "controller",
	}
	if err := r.List(ctx, pods, client.InNamespace("cert-manager"), client.MatchingLabels(l)); err != nil {
		logger.Error(err, "failed to list coredns pods")
		return "", err
	}
	for _, pod := range pods.Items {
		return pod.Status.PodIP, nil
	}
	return "", nil
}

// clusterDomain returns spec.clusterDomain when set. Otherwise it detects the
// domain from cert-manager's reverse DNS, falling back to $CLUSTER_DOMAIN or
// cluster.local when that fails. The result is never written to the spec, so
// GitOps tools don't see the operator changing it.
func (r *ForgeReconciler) clusterDomain(ctx context.Context, gitea *hyperv1.Forge) string {
	if gitea.Spec.ClusterDomain != "" {
		return gitea.Spec.ClusterDomain
	}
	logger := log.FromContext(ctx)
	fallback := os.Getenv("CLUSTER_DOMAIN")
	if fallback == "" {
		fallback = "cluster.local"
	}
	ip, err := r.getCertManagerIp(ctx)
	if err != nil {
		logger.Info("could not find cert-manager to detect the cluster domain, using the default",
			"clusterDomain", fallback, "error", err.Error())
		return fallback
	}
	if ip == "" {
		return fallback
	}
	addrs, err := net.LookupAddr(ip)
	if err != nil || len(addrs) == 0 {
		logger.Info("reverse lookup of cert-manager failed, using the default cluster domain",
			"ip", ip, "clusterDomain", fallback, "error", fmt.Sprint(err))
		return fallback
	}
	if domain, ok := domainFromPTR(addrs[0]); ok {
		return domain
	}
	logger.Info("cert-manager's DNS name has no cluster domain, using the default",
		"name", addrs[0], "clusterDomain", fallback)
	return fallback
}

// domainFromPTR extracts the cluster domain from a reverse DNS name such as
// "10-0-0-1.cert-manager.cert-manager.svc.cluster.local.".
func domainFromPTR(name string) (string, bool) {
	_, domain, ok := strings.Cut(name, ".svc.")
	domain = strings.TrimSuffix(domain, ".")
	return domain, ok && domain != ""
}

func (r *ForgeReconciler) getCACertificate(ctx context.Context, gitea *hyperv1.Forge) ([]byte, error) {
	logger := log.FromContext(ctx)

	cert := &certv1.Certificate{}
	if err := r.Get(ctx, types.NamespacedName{Namespace: gitea.Namespace, Name: gitea.Name}, cert); err != nil {
		logger.Error(err, "failed to get ca certificate")
		return []byte{}, err
	}
	if cert.Status.Conditions == nil {
		return []byte{}, nil
	}
	good := false
	for _, cond := range cert.Status.Conditions {
		if cond.Type == certv1.CertificateConditionReady {
			if cond.Status == cmetav1.ConditionTrue {
				good = true
				break
			}
		}
	}
	if !good {
		return []byte{}, nil
	}
	secret := &corev1.Secret{}
	err := r.Get(ctx, types.NamespacedName{Namespace: gitea.Namespace, Name: cert.Spec.SecretName}, secret)
	if err != nil {
		logger.Error(err, "failed to get tls secret")
		return []byte{}, err
	}
	return secret.Data["ca.crt"], nil
}

func (r *ForgeReconciler) upsertCertificate(ctx context.Context, gitea *hyperv1.Forge) error {
	logger := log.FromContext(ctx)

	logger.Info("upserting certificate")

	clusterDomain := r.clusterDomain(ctx, gitea)
	logger.Info("using cluster domain " + clusterDomain)
	cert := &certv1.Certificate{
		ObjectMeta: metav1.ObjectMeta{
			Name:      gitea.Name,
			Namespace: gitea.Namespace,
			Labels:    labels(gitea.Name),
		},
		Spec: certv1.CertificateSpec{
			CommonName: gitea.Name + "." + gitea.Namespace + ".svc",
			SecretName: gitea.Name + "-tls",
			IssuerRef: cmetav1.IssuerReference{
				Name: gitea.Spec.CertIssuer,
				Kind: gitea.Spec.CertIssuerType,
			},
			DNSNames: []string{
				"localhost",
				gitea.Name,
				gitea.Name + "." + gitea.Namespace + ".svc",
				gitea.Name + "." + gitea.Namespace + ".svc." + clusterDomain,
			},
			IPAddresses: []string{
				"127.0.0.1",
			},
		},
	}

	if err := controllerutil.SetControllerReference(gitea, cert, r.Scheme); err != nil {
		return err
	}
	err := r.Get(ctx, types.NamespacedName{Namespace: gitea.Namespace, Name: gitea.Name}, cert)
	if err != nil && errors.IsNotFound(err) {
		if err := r.Create(ctx, cert); err != nil {
			logger.Error(err, "failed to create certificate")
			return err
		}
		r.Recorder.Eventf(gitea, nil, corev1.EventTypeNormal, "Creating",
			"CertificateCreate", "Certificate %s/%s is being created", gitea.Namespace, gitea.Name)
	} else if err != nil {
		logger.Error(err, "failed to fetch certificate")
		return err
	} else if err == nil && false { // detect changes
		if err := r.Update(ctx, cert); err != nil {
			logger.Error(err, "failed to update certificate")
			return err
		}
	}

	return nil
}

func (r *ForgeReconciler) upsertGiteaSa(ctx context.Context, gitea *hyperv1.Forge) error {
	logger := log.FromContext(ctx)
	sa := &corev1.ServiceAccount{}
	err := r.Get(ctx, types.NamespacedName{Name: gitea.Name, Namespace: gitea.Namespace}, sa)
	if errors.IsNotFound(err) {
		sa = &corev1.ServiceAccount{
			ObjectMeta: metav1.ObjectMeta{
				Name:      gitea.Name,
				Namespace: gitea.Namespace,
				Labels:    labels(gitea.Name),
			},
		}
		applyManagedAnnotations(sa, saAnnotations(gitea))
		if err := controllerutil.SetControllerReference(gitea, sa, r.Scheme); err != nil {
			return err
		}
		r.Recorder.Eventf(gitea, nil, corev1.EventTypeNormal, "Creating",
			"ServiceAccountCreate", "ServiceAccount %s is being created", gitea.Name)
		if err := r.Create(ctx, sa); err != nil {
			logger.Error(err, "failed to create serviceaccount")
			return err
		}
		return nil
	}
	if err != nil {
		return err
	}
	before := maps.Clone(sa.Annotations)
	applyManagedAnnotations(sa, saAnnotations(gitea))
	if maps.Equal(before, sa.Annotations) {
		return nil
	}
	return r.Update(ctx, sa)
}

// saAnnotations are the spec.serviceAccountAnnotations the operator puts on
// Gitea's ServiceAccount: those under hyperspike.io/ are the operator's, as
// is the IRSA role annotation while object storage binds a role.
func saAnnotations(gitea *hyperv1.Forge) map[string]string {
	want := map[string]string{}
	for k, v := range gitea.Spec.ServiceAccountAnnotations {
		if strings.HasPrefix(k, operatorAnnotationPrefix) {
			continue
		}
		if k == irsaRoleAnnotation && gitea.Spec.ObjectStorage != nil &&
			objectCredentials(gitea) != credentialsAccessKey {
			continue
		}
		want[k] = v
	}
	return want
}

// giteaRoleRules are the permissions the anvil sidecar needs: it reads Auths
// and their client Secrets, adds and removes its finalizer on Auths, writes
// Backups, reports status, and deletes its own pod to restart Gitea after
// changing a login source's provider settings.
// giteaPodName is the name of the Gitea StatefulSet's only pod.
func giteaPodName(gitea *hyperv1.Forge) string {
	return statefulSetPodName(gitea.Name, 0)
}

func giteaRoleRules(gitea *hyperv1.Forge) []rbacv1.PolicyRule {
	return []rbacv1.PolicyRule{
		{
			APIGroups:     []string{""},
			Resources:     []string{"pods"},
			Verbs:         []string{"delete"},
			ResourceNames: []string{giteaPodName(gitea)},
		},
		{
			APIGroups: []string{"hyperspike.io"},
			Resources: []string{"auths"},
			Verbs:     []string{"get", "list", "watch", "update", "patch"},
		},
		{
			APIGroups: []string{"hyperspike.io"},
			Resources: []string{"auths/status", "backups/status"},
			Verbs:     []string{"get", "update", "patch"},
		},
		{
			APIGroups: []string{"hyperspike.io"},
			Resources: []string{"auths/finalizers"},
			Verbs:     []string{"update"},
		},
		{
			APIGroups: []string{""},
			Resources: []string{"secrets"},
			Verbs:     []string{"get", "list", "watch"},
		},
		// anvil writes the instance's Backups, reporting progress in their
		// status.
		{
			APIGroups: []string{"hyperspike.io"},
			Resources: []string{"backups"},
			Verbs:     []string{"get", "list", "watch"},
		},
	}
}

func (r *ForgeReconciler) upsertGiteaRole(ctx context.Context, gitea *hyperv1.Forge) error {
	logger := log.FromContext(ctx)
	role := &rbacv1.Role{}
	err := r.Get(ctx, types.NamespacedName{Name: gitea.Name, Namespace: gitea.Namespace}, role)
	if err != nil && !errors.IsNotFound(err) {
		return err
	}
	if errors.IsNotFound(err) {
		role = &rbacv1.Role{
			ObjectMeta: metav1.ObjectMeta{
				Name:      gitea.Name,
				Namespace: gitea.Namespace,
				Labels:    labels(gitea.Name),
			},
			Rules: giteaRoleRules(gitea),
		}
		if err := controllerutil.SetControllerReference(gitea, role, r.Scheme); err != nil {
			return err
		}
		r.Recorder.Eventf(gitea, nil, corev1.EventTypeNormal, "Creating",
			"RoleCreate", "Role %s is being created", gitea.Name)
		if err := r.Create(ctx, role); err != nil {
			logger.Error(err, "failed to create role")
			return err
		}
		return nil
	}
	// Roles created by earlier releases lack rules added since; bring them up
	// to date.
	if equality.Semantic.DeepEqual(role.Rules, giteaRoleRules(gitea)) {
		return nil
	}
	role.Rules = giteaRoleRules(gitea)
	if err := r.Update(ctx, role); err != nil {
		logger.Error(err, "failed to update role")
		return err
	}
	return nil
}

func (r *ForgeReconciler) upsertGiteaRoleBinding(ctx context.Context, gitea *hyperv1.Forge) error {
	logger := log.FromContext(ctx)
	rb := &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{
			Name:      gitea.Name,
			Namespace: gitea.Namespace,
			Labels:    labels(gitea.Name),
		},
		Subjects: []rbacv1.Subject{
			{
				Kind:      "ServiceAccount",
				Name:      gitea.Name,
				Namespace: gitea.Namespace,
			},
		},
		RoleRef: rbacv1.RoleRef{
			APIGroup: "rbac.authorization.k8s.io",
			Kind:     "Role",
			Name:     gitea.Name,
		},
	}
	if err := controllerutil.SetControllerReference(gitea, rb, r.Scheme); err != nil {
		return err
	}
	err := r.Get(ctx, types.NamespacedName{Name: gitea.Name, Namespace: gitea.Namespace}, rb)
	if err != nil && errors.IsNotFound(err) {
		r.Recorder.Eventf(gitea, nil, corev1.EventTypeNormal, "Creating",
			"RoleBindingCreate", "RoleBinding %s is being created", gitea.Name)
		if err := r.Create(ctx, rb); err != nil {
			logger.Error(err, "failed to create rolebinding")
			return err
		}
	} else {
		return err
	}
	return nil
}

func (r *ForgeReconciler) upsertServiceMonitor(ctx context.Context, gitea *hyperv1.Forge) error {
	logger := log.FromContext(ctx)

	labelSelector := labels(gitea.Name)
	labelSelector["app.kubernetes.io/component"] = Metrics
	labelSelector["app.kubernetes.io/app"] = Gitea

	l := labels(gitea.Name)
	l["app.kubernetes.io/component"] = Metrics
	maps.Copy(l, gitea.Spec.PrometheusLabels)

	sm := &monitoringv1.ServiceMonitor{
		ObjectMeta: metav1.ObjectMeta{
			Name:      gitea.Name,
			Namespace: gitea.Namespace,
			Labels:    l,
		},
		Spec: monitoringv1.ServiceMonitorSpec{
			Selector: metav1.LabelSelector{
				MatchLabels: labelSelector,
			},
			Endpoints: []monitoringv1.Endpoint{
				{
					Port: Metrics,
				},
			},
		},
	}
	sm.Spec.Endpoints[0].Authorization = &monitoringv1.SafeAuthorization{
		Type: "Bearer",
		Credentials: &corev1.SecretKeySelector{
			LocalObjectReference: corev1.LocalObjectReference{Name: metricsTokenSecret(gitea)},
			Key:                  metricsTokenKey,
		},
	}
	if gitea.Spec.TLS {
		scheme := monitoringv1.SchemeHTTPS
		sm.Spec.Endpoints[0].Scheme = &scheme
		sm.Spec.Endpoints[0].TLSConfig = &monitoringv1.TLSConfig{
			SafeTLSConfig: monitoringv1.SafeTLSConfig{
				InsecureSkipVerify: func(b bool) *bool { return &b }(true),
			},
		}
	}
	if err := controllerutil.SetControllerReference(gitea, sm, r.Scheme); err != nil {
		return err
	}
	existing := &monitoringv1.ServiceMonitor{}
	err := r.Get(ctx, types.NamespacedName{Name: gitea.Name, Namespace: gitea.Namespace}, existing)
	if err != nil && errors.IsNotFound(err) {
		if err := r.Create(ctx, sm); err != nil {
			logger.Error(err, "failed to create servicemonitor")
			return err
		}
		r.Recorder.Eventf(gitea, sm, corev1.EventTypeNormal, "Creating",
			"ServiceMonitorCreate", "ServiceMonitor %s is being created", gitea.Name)
		return nil
	}
	if err != nil {
		return err
	}
	// Earlier releases created the ServiceMonitor without the token, and
	// never updated it; bring its endpoints and labels in line.
	if equality.Semantic.DeepEqual(existing.Spec.Endpoints, sm.Spec.Endpoints) &&
		equality.Semantic.DeepEqual(existing.Spec.Selector, sm.Spec.Selector) &&
		equality.Semantic.DeepEqual(existing.Labels, sm.Labels) {
		return nil
	}
	base := existing.DeepCopy()
	existing.Labels = sm.Labels
	existing.Spec.Selector = sm.Spec.Selector
	existing.Spec.Endpoints = sm.Spec.Endpoints
	if err := r.Patch(ctx, existing, client.MergeFrom(base)); err != nil {
		logger.Error(err, "failed to update servicemonitor")
		return err
	}
	r.Recorder.Eventf(gitea, existing, corev1.EventTypeNormal, "Updated",
		"ServiceMonitorUpdate", "ServiceMonitor %s updated", gitea.Name)
	return nil
}

func (r *ForgeReconciler) upsertMetricsService(ctx context.Context, gitea *hyperv1.Forge) error {
	logger := log.FromContext(ctx)

	l := labels(gitea.Name)
	l["app.kubernetes.io/component"] = Metrics
	l["app.kubernetes.io/app"] = Gitea

	svc := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{
			Name:      gitea.Name + "-metrics",
			Namespace: gitea.Namespace,
			Labels:    l,
		},
		Spec: corev1.ServiceSpec{
			Type:      corev1.ServiceTypeClusterIP,
			ClusterIP: "None",
			Selector:  labels(gitea.Name),
			Ports: []corev1.ServicePort{
				{
					Name:       Metrics,
					Port:       80,
					TargetPort: intstr.FromString("http"),
					Protocol:   corev1.ProtocolTCP,
				},
			},
		},
	}
	if err := controllerutil.SetControllerReference(gitea, svc, r.Scheme); err != nil {
		return err
	}
	err := r.Get(ctx, types.NamespacedName{Name: gitea.Name + "-metrics", Namespace: gitea.Namespace}, svc)
	if err != nil && errors.IsNotFound(err) {
		if err := r.Create(ctx, svc); err != nil {
			logger.Error(err, "failed to create metrics service")
			return err
		}
		r.Recorder.Eventf(gitea, svc, corev1.EventTypeNormal, "Creating",
			"MetricsServiceCreate", "Metrics Service %s is being created", gitea.Name)
	} else {
		return err
	}
	return nil
}

func (r *ForgeReconciler) upsertServiceMonitorPG(ctx context.Context, gitea *hyperv1.Forge) error {
	logger := log.FromContext(ctx)

	labelSelector := map[string]string{}
	labelSelector["app.kubernetes.io/component"] = Metrics
	labelSelector["app.kubernetes.io/app"] = "postgres"

	l := labels(gitea.Name)
	l["app.kubernetes.io/component"] = Metrics
	maps.Copy(l, gitea.Spec.PrometheusLabels)

	sm := &monitoringv1.ServiceMonitor{
		ObjectMeta: metav1.ObjectMeta{
			Name:      gitea.Name + "-db",
			Namespace: gitea.Namespace,
			Labels:    l,
		},
		Spec: monitoringv1.ServiceMonitorSpec{
			Selector: metav1.LabelSelector{
				MatchLabels: labelSelector,
			},
			Endpoints: []monitoringv1.Endpoint{
				{
					Port: Metrics,
				},
			},
		},
	}
	if err := controllerutil.SetControllerReference(gitea, sm, r.Scheme); err != nil {
		return err
	}
	err := r.Get(ctx, types.NamespacedName{Name: gitea.Name + "-db", Namespace: gitea.Namespace}, sm)
	if err != nil && errors.IsNotFound(err) {
		if err := r.Create(ctx, sm); err != nil {
			logger.Error(err, "failed to create servicemonitor")
			return err
		}
		r.Recorder.Eventf(gitea, sm, corev1.EventTypeNormal, "Creating",
			"ServiceMonitorCreate", "ServiceMonitor %s is being created", gitea.Name+"-db")
	} else {
		return err
	}
	return nil
}

func (r *ForgeReconciler) upsertMetricsServicePG(ctx context.Context, gitea *hyperv1.Forge) error {
	logger := log.FromContext(ctx)

	l := labels(gitea.Name)
	l["app.kubernetes.io/component"] = Metrics
	l["app.kubernetes.io/app"] = "postgres"

	// Zalando's pods run the postgres-exporter sidecar the operator adds;
	// CloudNativePG's instances serve their own exporter. Both name the port
	// "metrics".
	dbLabels, _ := databasePods(gitea)
	svc := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{
			Name:      gitea.Name + "-db-metrics",
			Namespace: gitea.Namespace,
			Labels:    l,
		},
		Spec: corev1.ServiceSpec{
			Type:      corev1.ServiceTypeClusterIP,
			ClusterIP: "None",
			Selector:  dbLabels,
			Ports: []corev1.ServicePort{
				{
					Name:       Metrics,
					Port:       80,
					TargetPort: intstr.FromString("metrics"),
					Protocol:   corev1.ProtocolTCP,
				},
			},
		},
	}
	if err := controllerutil.SetControllerReference(gitea, svc, r.Scheme); err != nil {
		return err
	}
	existing := &corev1.Service{}
	err := r.Get(ctx, types.NamespacedName{Name: gitea.Name + "-db-metrics", Namespace: gitea.Namespace}, existing)
	if err != nil && errors.IsNotFound(err) {
		if err := r.Create(ctx, svc); err != nil {
			logger.Error(err, "failed to create metrics service")
			return err
		}
		r.Recorder.Eventf(gitea, svc, corev1.EventTypeNormal, "Creating",
			"MetricsServiceCreate", "Metrics Service %s is being created", gitea.Name+"-db-metrics")
		return nil
	}
	if err != nil {
		return err
	}
	// Earlier releases selected Zalando's pods whatever the provider.
	if equality.Semantic.DeepEqual(existing.Spec.Selector, svc.Spec.Selector) {
		return nil
	}
	base := existing.DeepCopy()
	existing.Spec.Selector = svc.Spec.Selector
	if err := r.Patch(ctx, existing, client.MergeFrom(base)); err != nil {
		logger.Error(err, "failed to update metrics service")
		return err
	}
	r.Recorder.Eventf(gitea, existing, corev1.EventTypeNormal, "Updated",
		"MetricsServiceUpdate", "Metrics Service %s updated", gitea.Name+"-db-metrics")
	return nil
}

// objectStorageRegion returns the object storage region: the spec's, or for
// GCS "auto", and for S3 AWS_REGION or else us-east-1.
func objectStorageRegion(gitea *hyperv1.Forge) string {
	region := gitea.Spec.ObjectStorage.Region
	if region != "" {
		return region
	}
	switch gitea.Spec.ObjectStorage.Type {
	case GCS:
		return "auto"
	case S3:
		if env := os.Getenv("AWS_REGION"); env != "" {
			return env
		}
		return "us-east-1"
	}
	return ""
}

// objectStorageOpts returns the options the object storage client is built
// with, so provisioning and cleanup reach the same place: the region also
// decides where the bucket's key lives.
func objectStorageOpts(gitea *hyperv1.Forge) *hclient.ObjectOpts {
	endpoint := gitea.Spec.ObjectStorage.Endpoint
	if endpoint == "" && gitea.Spec.ObjectStorage.Type == GCS {
		endpoint = "storage.googleapis.com"
	}
	return &hclient.ObjectOpts{
		Endpoint:      endpoint,
		CloudProvider: gitea.Spec.ObjectStorage.Type,
		Region:        objectStorageRegion(gitea),
		KMSKey:        gitea.Spec.ObjectStorage.KMSKey,
		Bucket:        objectBucketName(gitea),
		NamePrefix:    objectPrefix(gitea),
	}
}

// finalizeGitea runs the cleanup a Gitea being deleted holds a finalizer
// for: its object storage user and bucket. A failed cleanup keeps the
// finalizer, so it is retried, and is reported as an event. Without
// spec.objectStorage there is nothing to say which provider holds the
// bucket, so the finalizer is released with a warning.
func (r *ForgeReconciler) finalizeGitea(ctx context.Context, gitea *hyperv1.Forge) error {
	if !controllerutil.ContainsFinalizer(gitea, objectFinalizer) {
		return nil
	}
	if err := r.cleanupObjectStorage(ctx, gitea, gitea); err != nil {
		return err
	}
	controllerutil.RemoveFinalizer(gitea, objectFinalizer)
	return r.Update(ctx, gitea)
}

// cleanupObjectStorage deletes the object storage user and bucket of forge,
// reporting the outcome as events on about: the Forge, or the deprecated
// Gitea being deleted before it moved to one.
func (r *ForgeReconciler) cleanupObjectStorage(ctx context.Context, forge *hyperv1.Forge, about client.Object) error {
	if forge.Spec.ObjectStorage == nil {
		r.Recorder.Eventf(about, nil, corev1.EventTypeWarning, "ObjectStorageNotCleanedUp", "Delete",
			"spec.objectStorage was removed, so its bucket and user, if any, were left in place")
		return nil
	}
	if err := r.deleteObject(ctx, forge); err != nil {
		r.Recorder.Eventf(about, nil, corev1.EventTypeWarning, "ObjectStorageCleanupFailed", "Delete",
			"Failed to delete the object storage bucket or user: %v", err)
		return err
	}
	return nil
}

// upsertSecret creates the Secret name with strData, or, unless once is set,
// makes an existing one's data strData. An update patches only the
// operator's labels, owner reference and data, so labels and annotations
// other tools add are kept.
func (r *ForgeReconciler) upsertSecret(ctx context.Context, gitea *hyperv1.Forge, name string, strData map[string]string, once bool) error {
	logger := log.FromContext(ctx)
	data := map[string][]byte{}
	for k, v := range strData {
		data[k] = []byte(v)
	}
	existing := &corev1.Secret{}
	err := r.Get(ctx, types.NamespacedName{Name: name, Namespace: gitea.Namespace}, existing)
	if errors.IsNotFound(err) {
		secret := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:      name,
				Namespace: gitea.Namespace,
				Labels:    labels(gitea.Name),
			},
			Data: data,
			Type: corev1.SecretTypeOpaque,
		}
		if err := controllerutil.SetControllerReference(gitea, secret, r.Scheme); err != nil {
			return err
		}
		r.Recorder.Eventf(gitea, nil, corev1.EventTypeNormal, "Creating",
			"SecretCreate", "Secret %s is being created", name)
		if err := r.Create(ctx, secret); err != nil {
			logger.Error(err, "failed to create secret")
			return err
		}
		return nil
	}
	if err != nil || once {
		return err
	}
	base := existing.DeepCopy()
	if existing.Labels == nil {
		existing.Labels = map[string]string{}
	}
	maps.Copy(existing.Labels, labels(gitea.Name))
	// The data is the operator's: a key it no longer renders, such as a
	// config section removed from the spec, is removed.
	existing.Data = data
	// A Secret another controller owns keeps that owner; setting the
	// Gitea's would fail with AlreadyOwnedError on every reconcile.
	if owner := metav1.GetControllerOf(existing); owner == nil || owner.UID == gitea.UID {
		if err := controllerutil.SetControllerReference(gitea, existing, r.Scheme); err != nil {
			return err
		}
	} else if !equality.Semantic.DeepEqual(base.Data, existing.Data) {
		logger.Info("secret is controlled by another object; updating its data and leaving its owner",
			"secret", name, "owner", owner.Kind+"/"+owner.Name)
	}
	if equality.Semantic.DeepEqual(base, existing) {
		return nil
	}
	logger.Info("secret differs from the spec, updating", "secret", name)
	if err := r.Patch(ctx, existing, client.MergeFrom(base)); err != nil {
		logger.Error(err, "failed to update secret")
		return err
	}
	r.Recorder.Eventf(gitea, existing, corev1.EventTypeNormal, "Updated",
		"SecretUpdate", "Secret %s updated", name)
	return nil
}

// adminVolume mounts the admin's password into the anvil sidecar, at
// adminMountPath.
const (
	adminVolume    = "admin"
	adminMountPath = "/etc/anvil/admin"
)

// dataVolume is the name of the persistent volume Gitea and the runners
// keep their state on.
const dataVolume = "data"

var ENV = map[string]string{
	"GITEA_APP_INI":  "/data/gitea/conf/app.ini",
	"GITEA_CUSTOM":   "/data/gitea",
	"GITEA_WORK_DIR": "/data",
	"GITEA_TEMP":     "/tmp/gitea",
}

func envUpsert(envs []corev1.EnvVar, env corev1.EnvVar) []corev1.EnvVar {
	for i, e := range envs {
		if e.Name == env.Name {
			envs[i] = env
			return envs
		}
	}
	return append(envs, env)
}

// env returns the base Gitea environment plus in, sorted by name so the pod
// template is identical on every reconcile.
func env(in map[string]string) []corev1.EnvVar {
	var ret = []corev1.EnvVar{}
	for _, k := range slices.Sorted(maps.Keys(ENV)) {
		ret = envUpsert(ret, corev1.EnvVar{Name: k, Value: ENV[k]})
	}
	for _, k := range slices.Sorted(maps.Keys(in)) {
		ret = envUpsert(ret, corev1.EnvVar{Name: k, Value: in[k]})
	}
	return ret
}

func image(gitea *hyperv1.Forge) string {
	if gitea.Spec.Rootless {
		return rootlessImage(forgeImage(gitea))
	}
	return forgeImage(gitea)
}

// rootlessImage returns the rootless variant of a Gitea image, which upstream
// publishes under the same tag with a "-rootless" suffix. Images pinned by
// digest, or already rootless, are returned unchanged.
func rootlessImage(img string) string {
	if strings.Contains(img, "@") {
		return img
	}
	name, tag := img, "latest"
	if i := strings.LastIndex(img, ":"); i > strings.LastIndex(img, "/") {
		name, tag = img[:i], img[i+1:]
	}
	if strings.HasSuffix(tag, "-rootless") {
		return img
	}
	return name + ":" + tag + "-rootless"
}

var vol = map[string]string{
	"temp":     "/tmp",
	dataVolume: "/data",
}

func volUpsert(vols []corev1.VolumeMount, vol corev1.VolumeMount) []corev1.VolumeMount {
	for i, v := range vols {
		if v.Name == vol.Name {
			vols[i] = vol
			return vols
		}
	}
	return append(vols, vol)
}

// volumes returns the base mounts plus in, sorted by name so the pod
// template is identical on every reconcile.
func volumes(in map[string]string) []corev1.VolumeMount {
	var ret = []corev1.VolumeMount{}
	for _, k := range slices.Sorted(maps.Keys(vol)) {
		ret = volUpsert(ret, corev1.VolumeMount{Name: k, MountPath: vol[k]})
	}
	for _, k := range slices.Sorted(maps.Keys(in)) {
		ret = volUpsert(ret, corev1.VolumeMount{Name: k, MountPath: in[k]})
	}
	return ret
}

func (r *ForgeReconciler) httpClient(ctx context.Context, gitea *hyperv1.Forge) (*http.Client, error) {
	logger := log.FromContext(ctx)
	httpClient := http.Client{
		Timeout: time.Second * 10,
	}
	if gitea.Spec.TLS {
		certpool, _ := x509.SystemCertPool()
		if certpool == nil {
			logger.Info("system cert pool is nil, creating new")
			certpool = x509.NewCertPool()
		}
		cert, err := r.getCACertificate(ctx, gitea)
		if err != nil {
			logger.Error(err, "failed to get ca certificate")
			return nil, err
		}
		certpool.AppendCertsFromPEM(cert)
		httpClient.Transport = &http.Transport{
			TLSClientConfig: &tls.Config{
				MinVersion: tls.VersionTLS12,
				RootCAs:    certpool,
			},
		}
	}
	return &httpClient, nil
}

// apiUp reports why Gitea's HTTP endpoint can't be reached, or nil when it
// answers.
func (r *ForgeReconciler) apiUp(ctx context.Context, gitea *hyperv1.Forge) error {
	httpClient, err := r.httpClient(ctx, gitea)
	if err != nil {
		return err
	}
	resp, err := httpClient.Get(apiURL(gitea))
	if err != nil {
		return err
	}
	return resp.Body.Close()
}

// apiURL is the base URL of the forge's Service.
func apiURL(gitea *hyperv1.Forge) string {
	if gitea.Spec.TLS {
		return "https://" + gitea.Name + "." + gitea.Namespace + ".svc"
	}
	return "http://" + gitea.Name + "." + gitea.Namespace + ".svc"
}

// adminIDKey is the admin Secret's key for the admin account's user ID,
// which anvil reads as GITEA_ADMIN_ID.
const adminIDKey = "id"

// adminToken fills in the admin Secret's API token and the admin account's
// user ID, once Gitea's API answers.
func (r *ForgeReconciler) adminToken(ctx context.Context, gitea *hyperv1.Forge) error {
	logger := log.FromContext(ctx)
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      gitea.Name + "-admin",
			Namespace: gitea.Namespace,
		},
	}
	if err := controllerutil.SetControllerReference(gitea, secret, r.Scheme); err != nil {
		return err
	}
	if err := r.Get(ctx, types.NamespacedName{Name: gitea.Name + "-admin", Namespace: gitea.Namespace}, secret); err != nil {
		logger.Error(err, "failed getting admin secret "+gitea.Name+"-admin ")
		return err
	}
	if len(secret.Data["token"]) != 0 && len(secret.Data[adminIDKey]) != 0 {
		return nil
	}
	base := "http://" + gitea.Name + "." + gitea.Namespace + ".svc"
	if gitea.Spec.TLS {
		base = "https://" + gitea.Name + "." + gitea.Namespace + ".svc"
	}
	httpClient, err := r.httpClient(ctx, gitea)
	if err != nil {
		logger.Error(err, "failed to get http client")
		return err
	}
	if len(secret.Data["token"]) == 0 {
		if err := r.createAdminToken(ctx, gitea, secret, httpClient, base); err != nil {
			return err
		}
		// A new token can mean a new admin account: record its ID again.
		delete(secret.Data, adminIDKey)
	}
	// anvil finds the admin account by this ID, so it can take the account
	// back after a rename without mistaking another user for it.
	if len(secret.Data[adminIDKey]) == 0 {
		id, err := adminID(ctx, httpClient, base, string(secret.Data[USERNAME]), string(secret.Data[PASSWORD]))
		if err != nil {
			logger.Error(err, "failed reading the admin account's ID")
			return err
		}
		secret.Data[adminIDKey] = []byte(strconv.FormatInt(id, 10))
	}
	if err := r.Update(ctx, secret); err != nil {
		logger.Error(err, "failed to update secret "+gitea.Name+"-admin."+gitea.Namespace)
		return err
	}
	return nil
}

// createAdminToken creates the operator's API token and puts it in secret.
func (r *ForgeReconciler) createAdminToken(ctx context.Context, gitea *hyperv1.Forge, secret *corev1.Secret,
	httpClient *http.Client, base string) error {
	logger := log.FromContext(ctx)
	logger.Info("creating admin token", "SecretName", gitea.Name+"-admin")
	body := []byte(`{"name":"admin","scopes": ["write:admin","write:organization","write:repository","write:user"]}`)
	url := base + "/api/v1/users/gitea/tokens"
	req, err := http.NewRequest("POST", url, bytes.NewBuffer(body))
	if err != nil {
		logger.Error(err, "failed creating new http request")
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	auth := base64.StdEncoding.EncodeToString([]byte(string(secret.Data[USERNAME]) + ":" + string(secret.Data[PASSWORD])))
	req.Header.Set("Authorization", "Basic "+auth)
	resp, err := httpClient.Do(req)
	if err != nil {
		logger.Error(err, "failed posting to url "+url)
		return err
	}
	defer func() {
		if err := resp.Body.Close(); err != nil {
			logger.Info("failed to close token body")
		}
	}()
	body, err = io.ReadAll(resp.Body)
	if err != nil {
		logger.Error(err, "failed reading body from url "+url)
		return err
	}
	var tresp tokenResponse
	err = json.Unmarshal(body, &tresp)
	if err != nil {
		logger.Error(err, "failed json unmarshal "+url)
		return err
	}
	if tresp.Token == "" {
		logger.Error(err, "token not found in response", "response", string(body))
		return fmt.Errorf("token not found in response")
	}
	secret.Data["token"] = []byte(tresp.Token)
	r.Recorder.Eventf(gitea, secret, corev1.EventTypeNormal, "Creating",
		"AdminTokenCreate", "Admin token created and added to %s secret", gitea.Name+"-admin")
	markGitea(gitea, conditionAPIToken, metav1.ConditionTrue, "Provisioned", "API token provisioned")
	return nil
}

// adminID asks Gitea's API at base for the user ID of the account username
// signs in as.
func adminID(ctx context.Context, httpClient *http.Client, base, username, password string) (int64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/v1/user", nil)
	if err != nil {
		return 0, err
	}
	req.SetBasicAuth(username, password)
	resp, err := httpClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("GET /api/v1/user as %s: %s", username, resp.Status)
	}
	var u struct {
		ID int64 `json:"id"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&u); err != nil {
		return 0, fmt.Errorf("reading /api/v1/user: %w", err)
	}
	if u.ID <= 0 {
		return 0, fmt.Errorf("/api/v1/user returned no user ID")
	}
	return u.ID, nil
}

type tokenResponse struct {
	Id     int      `json:"id"`
	Name   string   `json:"name"`
	Scopes []string `json:"scopes"`
	Token  string   `json:"sha1"`
}

func (r *ForgeReconciler) upsertPDB(ctx context.Context, gitea *hyperv1.Forge) error {
	logger := log.FromContext(ctx)
	pdb := &policyv1.PodDisruptionBudget{
		ObjectMeta: metav1.ObjectMeta{
			Name:      gitea.Name,
			Namespace: gitea.Namespace,
			Labels:    labels(gitea.Name),
		},
		Spec: policyv1.PodDisruptionBudgetSpec{
			Selector: &metav1.LabelSelector{
				MatchLabels: labels(gitea.Name),
			},
			MaxUnavailable: func(i int32) *intstr.IntOrString {
				return &intstr.IntOrString{IntVal: i}
			}(1),
		},
	}
	if err := controllerutil.SetControllerReference(gitea, pdb, r.Scheme); err != nil {
		return err
	}
	err := r.Get(ctx, types.NamespacedName{Name: gitea.Name, Namespace: gitea.Namespace}, pdb)
	if err != nil && errors.IsNotFound(err) {
		r.Recorder.Eventf(gitea, nil, corev1.EventTypeNormal, "Creating",
			"PDBCreate", "PDB %s is being created", gitea.Name)
		if err := r.Create(ctx, pdb); err != nil {
			logger.Error(err, "failed to create pdb")
			return err
		}
	} else {
		return err
	}
	return nil
}

// upsertGiteaSts creates or updates the Gitea StatefulSet. cfgHash, a
// configHash of the Secrets the pod mounts, is recorded on the pod template so
// a config change rolls the pod.
func (r *ForgeReconciler) upsertGiteaSts(ctx context.Context, gitea *hyperv1.Forge, cfgHash string) error {
	logger := log.FromContext(ctx)
	disk := giteaSize(gitea)
	scheme := corev1.URISchemeHTTP
	if gitea.Spec.TLS {
		scheme = corev1.URISchemeHTTPS
	}
	sts := &appsv1.StatefulSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:      gitea.Name,
			Namespace: gitea.Namespace,
			Labels:    labels(gitea.Name),
		},
		Spec: appsv1.StatefulSetSpec{
			Selector: &metav1.LabelSelector{
				MatchLabels: labels(gitea.Name),
			},
			PersistentVolumeClaimRetentionPolicy: giteaVolumeRetention(gitea),
			VolumeClaimTemplates: []corev1.PersistentVolumeClaim{
				{
					ObjectMeta: metav1.ObjectMeta{
						Name: dataVolume,
					},
					Spec: corev1.PersistentVolumeClaimSpec{
						AccessModes: []corev1.PersistentVolumeAccessMode{"ReadWriteOnce"},
						Resources: corev1.VolumeResourceRequirements{
							Requests: corev1.ResourceList{
								"storage": disk,
							},
						},
					},
				},
			},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{
					Labels: labels(gitea.Name),
				},
				Spec: corev1.PodSpec{
					ServiceAccountName: gitea.Name,
					/*
						SecurityContext: &corev1.PodSecurityContext{
							RunAsUser:    nonRootID(),
							RunAsGroup:   nonRootID(),
							FSGroup:      nonRootID(),
							RunAsNonRoot: new(true),
						}, */
					InitContainers: initContainers(gitea),
					Containers: []corev1.Container{
						{
							Name:         Gitea,
							Env:          env(map[string]string{"SSH_LISTEN_PORT": "2222", "SSH_PORT": "22", homeEnv: gitHome, "TMPDIR": "/tmp/gitea"}),
							Image:        image(gitea),
							VolumeMounts: volumes(nil),
							Ports: []corev1.ContainerPort{
								{
									Name:          "http",
									ContainerPort: 3000,
								},
								{
									Name:          "ssh",
									ContainerPort: 2222,
								},
							},
							LivenessProbe: &corev1.Probe{
								ProbeHandler: corev1.ProbeHandler{
									HTTPGet: &corev1.HTTPGetAction{
										Path:   "/api/healthz",
										Port:   intstr.FromString("http"),
										Scheme: scheme,
									},
								},
								FailureThreshold:    3,
								InitialDelaySeconds: 5,
								PeriodSeconds:       10,
								SuccessThreshold:    1,
								TimeoutSeconds:      1,
							},
							SecurityContext: &corev1.SecurityContext{
								Capabilities: &corev1.Capabilities{
									Add: []corev1.Capability{
										"SYS_CHROOT",
									},
								},
							},
						},
						{
							Name:  anvilContainer,
							Image: anvilImage(gitea),
							// ANVIL_INSTANCE limits the sidecar to Auths for this
							// instance; POD_NAMESPACE is the namespace it watches.
							Env: append(env(map[string]string{
								homeEnv:          gitHome,
								"TMPDIR":         "/tmp/gitea",
								"ANVIL_INSTANCE": gitea.Name,
								"POD_NAMESPACE":  gitea.Namespace,
							}),
								// POD_NAME is the pod anvil deletes to restart Gitea
								// after changing a login source.
								corev1.EnvVar{Name: "POD_NAME", ValueFrom: &corev1.EnvVarSource{
									FieldRef: &corev1.ObjectFieldSelector{FieldPath: "metadata.name"},
								}},
							),
							VolumeMounts: volumes(nil),
							Command: []string{
								anvilBinary,
							},
							Args: []string{
								"--metrics-bind-address=:8443",
								"--health-probe-bind-address=:8081",
							},
							LivenessProbe: &corev1.Probe{
								ProbeHandler: corev1.ProbeHandler{
									HTTPGet: &corev1.HTTPGetAction{
										Path: "/healthz",
										Port: intstr.FromInt(8081),
									},
								},
								InitialDelaySeconds: 8,
								PeriodSeconds:       5,
							},
							ReadinessProbe: &corev1.Probe{
								ProbeHandler: corev1.ProbeHandler{
									HTTPGet: &corev1.HTTPGetAction{
										Path: "/readyz",
										Port: intstr.FromInt(8081),
									},
								},
								InitialDelaySeconds: 5,
								PeriodSeconds:       5,
							},
							SecurityContext: &corev1.SecurityContext{
								RunAsUser:                nonRootID(),
								AllowPrivilegeEscalation: new(false),
								Capabilities: &corev1.Capabilities{
									Drop: []corev1.Capability{
										dropAll,
									},
								},
							},
						},
					},
					Volumes: []corev1.Volume{
						{
							Name: "inline-config-sources",
							VolumeSource: corev1.VolumeSource{
								Secret: &corev1.SecretVolumeSource{
									SecretName: gitea.Name + "-inline-config",
								},
							},
						},
						{
							Name: "temp",
							VolumeSource: corev1.VolumeSource{
								EmptyDir: &corev1.EmptyDirVolumeSource{
									Medium: "",
								},
							},
						},
					},
				},
			},
			ServiceName: gitea.Name,
		},
	}
	admins := []corev1.EnvVar{
		{
			Name: "GITEA_ADMIN_USERNAME",
			ValueFrom: &corev1.EnvVarSource{
				SecretKeyRef: &corev1.SecretKeySelector{
					LocalObjectReference: corev1.LocalObjectReference{
						Name: gitea.Name + "-admin",
					},
					Key: USERNAME,
				},
			},
		},
		{
			Name: "GITEA_ADMIN_PASSWORD",
			ValueFrom: &corev1.EnvVarSource{
				SecretKeyRef: &corev1.SecretKeySelector{
					LocalObjectReference: corev1.LocalObjectReference{
						Name: gitea.Name + "-admin",
					},
					Key: PASSWORD,
				},
			},
		},
		{
			// Optional: the operator records the ID once the account
			// exists, after the first start.
			Name: "GITEA_ADMIN_ID",
			ValueFrom: &corev1.EnvVarSource{
				SecretKeyRef: &corev1.SecretKeySelector{
					LocalObjectReference: corev1.LocalObjectReference{
						Name: gitea.Name + "-admin",
					},
					Key:      adminIDKey,
					Optional: new(true),
				},
			},
		},
	}
	inits := sts.Spec.Template.Spec.InitContainers
	configure := containerNamed(inits, configureContainer)
	configure.Env = append(configure.Env, admins...)
	// The sidecar keeps the admin's password matching the Secret. It reads
	// it from a mount, which the kubelet updates in place, so changing the
	// Secret applies without rolling the pod; the env var is the fallback.
	anvil := &sts.Spec.Template.Spec.Containers[1]
	anvil.Env = append(anvil.Env, admins...)
	anvil.Env = append(anvil.Env, corev1.EnvVar{Name: "GITEA_ADMIN_PASSWORD_FILE", Value: adminMountPath + "/" + PASSWORD})
	anvil.VolumeMounts = append(anvil.VolumeMounts, corev1.VolumeMount{Name: adminVolume, MountPath: adminMountPath, ReadOnly: true})
	sts.Spec.Template.Spec.Volumes = append(sts.Spec.Template.Spec.Volumes, corev1.Volume{
		Name: adminVolume,
		VolumeSource: corev1.VolumeSource{
			Secret: &corev1.SecretVolumeSource{
				SecretName: gitea.Name + "-admin",
				Items:      []corev1.KeyToPath{{Key: PASSWORD, Path: PASSWORD}},
			},
		},
	})
	if gitea.Spec.TLS {
		sts.Spec.Template.Spec.Volumes = append(sts.Spec.Template.Spec.Volumes, corev1.Volume{
			Name: TLS,
			VolumeSource: corev1.VolumeSource{
				Secret: &corev1.SecretVolumeSource{
					SecretName: gitea.Name + "-tls",
				},
			},
		})
		sts.Spec.Template.Spec.Containers[0].VolumeMounts = append(sts.Spec.Template.Spec.Containers[0].VolumeMounts, corev1.VolumeMount{
			Name:      TLS,
			MountPath: _CERTS,
		})
		// migrate loads the forge's settings, whose [server] section names
		// the certificate files.
		migrate := containerNamed(inits, migrateContainer)
		migrate.VolumeMounts = append(migrate.VolumeMounts, corev1.VolumeMount{
			Name:      TLS,
			MountPath: _CERTS,
		})
	}

	var dbs []corev1.EnvVar
	if gitea.Spec.Postgres.Provider == Cnpg {
		dbs = []corev1.EnvVar{
			{
				Name:  "GITEA__DATABASE__DB_TYPE",
				Value: "postgres",
			},
			{
				Name:  "GITEA__DATABASE__HOST",
				Value: gitea.Name + "-db-rw." + gitea.Namespace + ".svc:5432",
			},
			{
				Name:  "GITEA__DATABASE__NAME",
				Value: gitea.Name,
			},
			{
				Name: "GITEA__DATABASE__USER",
				ValueFrom: &corev1.EnvVarSource{
					SecretKeyRef: &corev1.SecretKeySelector{
						LocalObjectReference: corev1.LocalObjectReference{
							Name: gitea.Name + "-db-app",
						},
						Key: USERNAME,
					},
				},
			},
			{
				Name: "GITEA__DATABASE__PASSWD",
				ValueFrom: &corev1.EnvVarSource{
					SecretKeyRef: &corev1.SecretKeySelector{
						LocalObjectReference: corev1.LocalObjectReference{
							Name: gitea.Name + "-db-app",
						},
						Key: PASSWORD,
					},
				},
			},
			{
				Name:  "GITEA__DATABASE__SSL_MODE",
				Value: "require",
			},
		}
	} else {
		dbs = []corev1.EnvVar{
			{
				Name:  "GITEA__DATABASE__DB_TYPE",
				Value: "postgres",
			},
			{
				Name:  "GITEA__DATABASE__HOST",
				Value: gitea.Name + "-" + gitea.Name + "." + gitea.Namespace + ".svc:5432",
			},
			{
				Name:  "GITEA__DATABASE__NAME",
				Value: gitea.Name,
			},
			{
				Name: "GITEA__DATABASE__USER",
				ValueFrom: &corev1.EnvVarSource{
					SecretKeyRef: &corev1.SecretKeySelector{
						LocalObjectReference: corev1.LocalObjectReference{
							Name: gitea.Name + "." + gitea.Name + "-" + gitea.Name + ".credentials.postgresql.acid.zalan.do",
						},
						Key: USERNAME,
					},
				},
			},
			{
				Name: "GITEA__DATABASE__PASSWD",
				ValueFrom: &corev1.EnvVarSource{
					SecretKeyRef: &corev1.SecretKeySelector{
						LocalObjectReference: corev1.LocalObjectReference{
							Name: gitea.Name + "." + gitea.Name + "-" + gitea.Name + ".credentials.postgresql.acid.zalan.do",
						},
						Key: PASSWORD,
					},
				},
			},
			{
				Name:  "GITEA__DATABASE__SSL_MODE",
				Value: "require",
			},
		}
	}
	// init-app-ini writes the database settings into app.ini, which migrate
	// and configure-gitea read.
	for _, name := range []string{initAppIniContainer, migrateContainer, configureContainer} {
		c := containerNamed(inits, name)
		c.Env = append(c.Env, dbs...)
	}
	sts.Spec.Template.Spec.Containers[0].Env = append(sts.Spec.Template.Spec.Containers[0].Env, dbs...)
	sts.Spec.Template.Spec.Containers[1].Env = append(sts.Spec.Template.Spec.Containers[1].Env, dbs...)
	envs := []corev1.EnvVar{
		{
			Name:  "GITEA__SERVER__START_SSH_SERVER",
			Value: "false",
		},
		{
			Name:  "START_SSH_SERVER",
			Value: "false",
		},
		{
			Name:  "SSH_LOG_LEVEL",
			Value: "INFO",
		},
	}
	sts.Spec.Template.Spec.Containers[0].Env = append(sts.Spec.Template.Spec.Containers[0].Env, envs...)
	applyScheduling(gitea, &sts.Spec.Template.Spec)
	if restoring(gitea) {
		src, err := r.restoreSource(ctx, gitea)
		if err != nil {
			return err
		}
		addRestoreContainer(gitea, &sts.Spec.Template.Spec, src)
	}
	applyPodOptions(gitea, &sts.Spec.Template, labels(gitea.Name))
	if gitea.Spec.Rootless {
		applyRestricted(&sts.Spec.Template.Spec, r.OpenShift)
	}
	if cfgHash != "" {
		if sts.Spec.Template.Annotations == nil {
			sts.Spec.Template.Annotations = map[string]string{}
		}
		sts.Spec.Template.Annotations[configHashKey] = cfgHash
	}
	if err := setTemplateHash(&sts.Spec.Template); err != nil {
		return err
	}
	if err := controllerutil.SetControllerReference(gitea, sts, r.Scheme); err != nil {
		return err
	}
	existing := &appsv1.StatefulSet{}
	err := r.Get(ctx, types.NamespacedName{Name: gitea.Name, Namespace: gitea.Namespace}, existing)
	if errors.IsNotFound(err) {
		r.Recorder.Eventf(gitea, nil, corev1.EventTypeNormal, "Creating",
			"StatefulSetCreate", "StatefulSet %s is being created", gitea.Name)
		if err := r.Create(ctx, sts); err != nil {
			logger.Error(err, "failed to create statefulset")
			return err
		}
		return nil
	}
	if err != nil {
		return err
	}
	if err := growPVC(ctx, r.Client, r.Recorder, gitea,
		types.NamespacedName{Name: statefulSetPVC(dataVolume, gitea.Name, 0), Namespace: gitea.Namespace}, disk); err != nil {
		return err
	}
	retentionChanged := !equality.Semantic.DeepEqual(existing.Spec.PersistentVolumeClaimRetentionPolicy,
		sts.Spec.PersistentVolumeClaimRetentionPolicy)
	templateDiffers := templateChanged(&existing.Spec.Template, &sts.Spec.Template)
	if !retentionChanged && !templateDiffers {
		return nil
	}
	existing.Spec.PersistentVolumeClaimRetentionPolicy = sts.Spec.PersistentVolumeClaimRetentionPolicy
	existing.Spec.Template = sts.Spec.Template
	if err := r.Update(ctx, existing); err != nil {
		return err
	}
	if templateDiffers {
		r.Recorder.Eventf(gitea, nil, corev1.EventTypeNormal, "Updated",
			"StatefulSetUpdate", "StatefulSet %s pod template updated", gitea.Name)
	}
	return nil
}

// statusHost is the external hostname status.host reports: the Gateway's or
// the Ingress's host, or "" when neither sets one.
func statusHost(gitea *hyperv1.Forge) string {
	if gitea.Spec.Gateway != nil {
		return gitea.Spec.Gateway.Host
	}
	return gitea.Spec.Ingress.Host
}

// openShiftIngressClass is the IngressClass the OpenShift router turns into
// Routes.
const openShiftIngressClass = "openshift-default"

// routeTerminationAnnotation sets the TLS termination of the Route OpenShift
// creates for an Ingress.
const routeTerminationAnnotation = "route.openshift.io/termination"

// giteaIngress returns the desired Ingress for the Gitea instance.
func giteaIngress(gitea *hyperv1.Forge) *netv1.Ingress {
	hostname := gitea.Spec.Ingress.Host
	if hostname == "" {
		hostname = "git.example.com"
	}
	className := gitea.Spec.Ingress.ClassName
	if className == "" {
		className = defaultIngressClass
	}
	// Copy, so the Gitea resource's own map is never modified.
	annotations := maps.Clone(gitea.Spec.Ingress.Annotations)
	if annotations == nil {
		annotations = map[string]string{}
	}
	if gitea.Spec.TLS {
		annotations[nginxBackendProtocol] = "HTTPS"
	}
	ingressTLS := []netv1.IngressTLS{{Hosts: []string{hostname}, SecretName: ingressCertName(gitea)}}
	if className == openShiftIngressClass {
		// Nothing creates <gitea>-ingress-tls on OpenShift, and the router
		// skips an Ingress whose TLS Secret is missing. Without a TLS section
		// and with an edge termination, it creates a Route served with the
		// router's default certificate. Edge suits spec.tls false (Gitea
		// serves HTTP); with spec.tls true, set the termination yourself.
		ingressTLS = nil
		if _, set := annotations[routeTerminationAnnotation]; !set && !gitea.Spec.TLS {
			annotations[routeTerminationAnnotation] = "edge"
		}
	}
	if len(annotations) == 0 {
		annotations = nil
	}
	prefix := netv1.PathTypePrefix
	return &netv1.Ingress{
		ObjectMeta: metav1.ObjectMeta{
			Name:        gitea.Name,
			Namespace:   gitea.Namespace,
			Labels:      labels(gitea.Name),
			Annotations: annotations,
		},
		Spec: netv1.IngressSpec{
			IngressClassName: new(className),
			Rules: []netv1.IngressRule{
				{
					Host: hostname,
					IngressRuleValue: netv1.IngressRuleValue{
						HTTP: &netv1.HTTPIngressRuleValue{
							Paths: []netv1.HTTPIngressPath{
								{
									Path:     "/",
									PathType: &prefix,
									Backend: netv1.IngressBackend{
										Service: &netv1.IngressServiceBackend{
											Name: gitea.Name,
											Port: netv1.ServiceBackendPort{
												Name: "http",
											},
										},
									},
								},
							},
						},
					},
				},
			},
			TLS: ingressTLS,
		},
	}
}

// upsertGiteaIngress creates the Ingress, or updates it when its spec or the
// annotations the operator sets differ. Annotations others add are kept.
// With spec.gateway the routes replace it, and an Ingress the operator
// created is deleted.
func (r *ForgeReconciler) upsertGiteaIngress(ctx context.Context, gitea *hyperv1.Forge) error {
	logger := log.FromContext(ctx)
	if gitea.Spec.Gateway != nil {
		return r.deleteGiteaIngress(ctx, gitea)
	}
	desired := giteaIngress(gitea)
	if err := controllerutil.SetControllerReference(gitea, desired, r.Scheme); err != nil {
		return err
	}
	existing := &netv1.Ingress{}
	err := r.Get(ctx, types.NamespacedName{Name: gitea.Name, Namespace: gitea.Namespace}, existing)
	if errors.IsNotFound(err) {
		if err := r.Create(ctx, desired); err != nil {
			logger.Error(err, "failed to create ingress")
			return err
		}
		logger.Info("created gitea ingress", "IngressName", gitea.Name)
		return nil
	}
	if err != nil {
		return err
	}
	annotationsMatch := true
	for k, v := range desired.Annotations {
		if existing.Annotations[k] != v {
			annotationsMatch = false
		}
	}
	if annotationsMatch && equality.Semantic.DeepEqual(existing.Spec, desired.Spec) {
		return nil
	}
	existing.Spec = desired.Spec
	if existing.Annotations == nil && len(desired.Annotations) > 0 {
		existing.Annotations = map[string]string{}
	}
	maps.Copy(existing.Annotations, desired.Annotations)
	if err := r.Update(ctx, existing); err != nil {
		logger.Error(err, "failed to update ingress")
		return err
	}
	r.Recorder.Eventf(gitea, nil, corev1.EventTypeNormal, "Updated",
		"IngressUpdate", "Ingress %s updated", gitea.Name)
	return nil
}

// ingressCertName names the Secret the Ingress serves TLS from, and the
// Certificate spec.ingress.certificate writes it with.
func ingressCertName(gitea *hyperv1.Forge) string {
	return gitea.Name + "-ingress-tls"
}

// reconcileIngressCertificate requests the Ingress's Certificate with
// spec.ingress.certificate, and deletes the one it requested otherwise. A
// Certificate cert-manager's ingress-shim made from the Ingress's
// annotations is the Ingress's, not the Gitea's, so it's left alone.
func (r *ForgeReconciler) reconcileIngressCertificate(ctx context.Context, gitea *hyperv1.Forge) error {
	cert := &certv1.Certificate{ObjectMeta: metav1.ObjectMeta{Name: ingressCertName(gitea), Namespace: gitea.Namespace}}
	c := gitea.Spec.Ingress.Certificate
	if gitea.Spec.Gateway != nil || c == nil || gitea.Spec.Ingress.ClassName == openShiftIngressClass {
		return r.deleteControlled(ctx, gitea, cert, "Certificate")
	}
	host := gitea.Spec.Ingress.Host
	if host == "" {
		host = externalHost(gitea)
	}
	spec := publicCertificateSpec(gitea, c, host, ingressCertName(gitea))
	err := r.upsertOwned(ctx, gitea, cert, "Certificate", nil, func() { cert.Spec = spec })
	if meta.IsNoMatchError(err) {
		r.Recorder.Eventf(gitea, nil, corev1.EventTypeWarning, "CertManagerMissing", "Reconcile",
			"spec.ingress.certificate is set but cert-manager's Certificate CRD is not installed")
		return nil
	}
	return err
}

// deleteGiteaIngress deletes the Ingress the operator created, if any.
func (r *ForgeReconciler) deleteGiteaIngress(ctx context.Context, gitea *hyperv1.Forge) error {
	ing := &netv1.Ingress{}
	err := r.Get(ctx, types.NamespacedName{Name: gitea.Name, Namespace: gitea.Namespace}, ing)
	if errors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	// Never delete an Ingress with this name that the operator didn't create.
	if !metav1.IsControlledBy(ing, gitea) {
		return nil
	}
	if err := client.IgnoreNotFound(r.Delete(ctx, ing)); err != nil {
		return err
	}
	r.Recorder.Eventf(gitea, nil, corev1.EventTypeNormal, "Deleted",
		"IngressDelete", "Ingress %s deleted, spec.gateway replaces it", ing.Name)
	return nil
}

// SetupWithManager sets up the controller with the Manager.
func (r *ForgeReconciler) SetupWithManager(mgr ctrl.Manager) error {
	// Watches need the Postgres operators' CRDs. Without either the
	// operator still runs, so Users, Orgs and the rest keep working, and a
	// Gitea reports PostgresOperatorMissing until its provider's CRD is
	// installed.
	cnpgEnabled := kindServed(mgr.GetRESTMapper(), cnpgClusterGVK)
	zalandoEnabled := kindServed(mgr.GetRESTMapper(), zalandoGVK)
	if !cnpgEnabled && !zalandoEnabled {
		mgr.GetLogger().Info("no supported Postgres operator CRD (CloudNativePG or Zalando) is installed; " +
			"Gitea instances will report PostgresOperatorMissing")
	}

	r.watched = map[string]bool{kindZalando: zalandoEnabled, kindCNPG: cnpgEnabled}

	b := ctrl.NewControllerManagedBy(mgr).
		WithOptions(controller.Options{MaxConcurrentReconciles: 3}).
		Owns(&corev1.Service{}).
		Owns(&corev1.Secret{}).
		Owns(&corev1.ServiceAccount{})
	if zalandoEnabled {
		b = b.Owns(&zalandov1.Postgresql{})
	}
	if cnpgEnabled {
		b = b.Owns(&cnpgv1.Cluster{})
	}
	if kindServed(mgr.GetRESTMapper(), valkeyv1.GroupVersion.WithKind("Valkey")) {
		r.watched[kindValkey] = true
		b = b.Owns(&valkeyv1.Valkey{})
	}
	b, err := watchSecretRefs(mgr, b, &hyperv1.Forge{}, &hyperv1.ForgeList{}, giteaSecretRefs)
	if err != nil {
		return err
	}
	// The Gateway API watches need its CRDs; without them the operator still
	// runs, and a Gitea with spec.gateway reports GatewayAPIMissing.
	gw := detectGatewayAPI(mgr.GetRESTMapper())
	if gw.HTTPRoute {
		b = b.Owns(&gwv1.HTTPRoute{})
	}
	switch gw.TCPRoute {
	case gatewayV1:
		b = b.Owns(&gwv1.TCPRoute{})
	case gatewayV1alpha2:
		b = b.Owns(&gwv1a2.TCPRoute{})
	}
	if gw.BackendTLSPolicy {
		b = b.Owns(&gwv1.BackendTLSPolicy{}).Owns(&corev1.ConfigMap{})
	}
	switch gw.ReferenceGrant {
	case gatewayV1:
		b = b.Owns(&gwv1.ReferenceGrant{})
	case gatewayV1beta1:
		b = b.Owns(&gwv1b1.ReferenceGrant{})
	}
	if gw.Certificate {
		// Readiness of the Gitea's Certificates: the in-cluster one, whose CA
		// the BackendTLSPolicy uses, and the Gateway listener's.
		b = b.Owns(&certv1.Certificate{})
	}
	return b.Owns(&appsv1.StatefulSet{}).
		Watches(&hyperv1.Backup{}, backupsToGitea()).
		Owns(&netv1.Ingress{}).
		Owns(&netv1.NetworkPolicy{}).
		Watches(&hyperv1.Gitea{}, sameName(), builder.WithPredicates(giteaCreatedOrDeleted)).
		For(&hyperv1.Forge{}).
		Complete(r)
}
