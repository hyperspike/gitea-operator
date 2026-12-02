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
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/config"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"

	hclient "hyperspike.io/gitea-operator/internal/client"

	certv1 "github.com/cert-manager/cert-manager/pkg/apis/certmanager/v1"
	cmetav1 "github.com/cert-manager/cert-manager/pkg/apis/meta/v1"
	cnpgv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	monitoringv1 "github.com/prometheus-operator/prometheus-operator/pkg/apis/monitoring/v1"
	zalandov1 "github.com/zalando/postgres-operator/pkg/apis/acid.zalan.do/v1"
	hyperv1 "hyperspike.io/gitea-operator/api/v1"
	valkeyv1 "hyperspike.io/valkey-operator/api/v1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	netv1 "k8s.io/api/networking/v1"
	policyv1 "k8s.io/api/policy/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/resource"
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
	for i := 0; i < n; i++ {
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

// GiteaReconciler reconciles a Gitea object
type GiteaReconciler struct {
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
	// NewObjectClient builds the client that provisions a Gitea's object
	// storage bucket and credentials. When nil, hclient.NewObjectClient is
	// used; tests set it to return a mock.
	NewObjectClient func(ctx context.Context, opts *hclient.ObjectOpts) (hclient.ObjectClient, error)
}

// objectClient builds the object storage client for opts.
func (r *GiteaReconciler) objectClient(ctx context.Context, opts *hclient.ObjectOpts) (hclient.ObjectClient, error) {
	if r.NewObjectClient != nil {
		return r.NewObjectClient(ctx, opts)
	}
	return hclient.NewObjectClient(ctx, opts)
}

// +kubebuilder:rbac:groups=hyperspike.io,resources=gitea,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=hyperspike.io,resources=valkeys,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=hyperspike.io,resources=gitea/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=hyperspike.io,resources=gitea/finalizers,verbs=update
// +kubebuilder:rbac:groups=cert-manager.io,resources=clusterissuers;issuers,verbs=get;list;watch
// +kubebuilder:rbac:groups=cert-manager.io,resources=certificates,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups="",resources=serviceaccounts;secrets;services,verbs=create;delete;get;list;watch;update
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
// +kubebuilder:rbac:groups=apiextensions.k8s.io,resources=customresourcedefinitions,verbs=get;list;watch;patch;update;create;delete

// Reconcile is part of the main kubernetes reconciliation loop which aims to
// move the current state of the cluster closer to the desired state.
// TODO(user): Modify the Reconcile function to compare the state specified by
// the Gitea object against the actual cluster state, and then
// perform operations to make the cluster state reflect the state specified by
// the user.
//
// For more details, check Reconcile and its Result here:
// - https://pkg.go.dev/sigs.k8s.io/controller-runtime@v0.18.2/pkg/reconcile
func (r *GiteaReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := log.FromContext(ctx)

	var gitea hyperv1.Gitea
	if err := r.Get(ctx, req.NamespacedName, &gitea); err != nil {
		if errors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		logger.Error(err, "failed to get Gitea")
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	return r.reconcileGitea(ctx, &gitea)
}

//nolint:unparam
func (r *GiteaReconciler) setCondition(ctx context.Context, gitea *hyperv1.Gitea,
	typeName string, status metav1.ConditionStatus, reason string, message string) error {
	logger := log.FromContext(ctx)

	condition := metav1.Condition{Type: typeName, Status: status, Reason: reason, Message: message}
	meta.SetStatusCondition(&gitea.Status.Conditions, condition)

	if err := r.Client.Status().Update(ctx, gitea); err != nil {
		logger.Error(err, "Gitea status update failed.")
	}
	return nil
}

//nolint:unparam,gocyclo
func (r *GiteaReconciler) reconcileGitea(ctx context.Context, gitea *hyperv1.Gitea) (ctrl.Result, error) {
	logger := log.FromContext(ctx)
	// Deletion is handled before anything is provisioned: a Gitea being
	// deleted mustn't recreate its database or bucket, and its cleanup
	// mustn't wait for a database that may be down or already deleted.
	if gitea.GetDeletionTimestamp() != nil {
		return ctrl.Result{}, r.finalizeGitea(ctx, gitea)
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
	if !gitea.Status.Ready {
		if err := r.setCondition(ctx, gitea, "DatabaseReady", "False", "DatabaseReady", "database still provisioning"); err != nil {
			return ctrl.Result{}, err
		}
		if gitea.Spec.Valkey {
			if err := r.setCondition(ctx, gitea, "CacheReady", "False", "CacheReady", "valkey still provisioning"); err != nil {
				return ctrl.Result{}, err
			}
		}
	}
	if gitea.Spec.Valkey {
		if err := r.upsertValkey(ctx, gitea); err != nil {
			return ctrl.Result{}, err
		}
		vkUp, _ := r.valkeyRunning(ctx, gitea)
		if !vkUp {
			return ctrl.Result{RequeueAfter: time.Second * 5}, nil
		}
	}
	// spool up valkey and postgres in parallel
	pgUp, _ := r.pgRunning(ctx, gitea)
	if !pgUp {
		return ctrl.Result{RequeueAfter: time.Second * 5}, nil
	}
	if gitea.Spec.TLS {
		if err := r.upsertCertificate(ctx, gitea); err != nil {
			return ctrl.Result{}, err
		}
	}
	if !gitea.Status.Ready {
		if err := r.setCondition(ctx, gitea, "DatabaseReady", "True", "DatabaseReady", "database ready"); err != nil {
			return ctrl.Result{}, err
		}
		if gitea.Spec.Valkey {
			if err := r.setCondition(ctx, gitea, "CacheReady", "True", "CacheReady", "valkey ready"); err != nil {
				return ctrl.Result{}, err
			}
		}
	}
	r.Recorder.Eventf(gitea, nil, corev1.EventTypeNormal, "Running",
		"DatabaseUp", "Postgres  %s-%s is running", gitea.Name, gitea.Name)
	if gitea.Spec.Valkey {
		r.Recorder.Eventf(gitea, nil, corev1.EventTypeNormal, "Running",
			"CacheUp", "Valkey %s is running", gitea.Name+"-valkey")
	}
	access, secret := "", ""
	if gitea.Spec.ObjectStorage != nil {
		var err error
		access, secret, err = r.upsertObject(ctx, gitea)
		if err != nil {
			return ctrl.Result{}, err
		}
	}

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
	if err := r.upsertGiteaSa(ctx, gitea); err != nil {
		return ctrl.Result{}, err
	}
	if err := r.upsertGiteaRole(ctx, gitea); err != nil {
		return ctrl.Result{}, err
	}
	if err := r.upsertGiteaRoleBinding(ctx, gitea); err != nil {
		return ctrl.Result{}, err
	}
	initScripts := map[string]string{
		"configure_gpg_environment.sh": `#!/usr/bin/env bash
set -eu

gpg --batch --import /raw/private.asc`,
		"init_directory_structure.sh": `#!/usr/bin/env bash

set -euo pipefail

set -x

mkdir -p /data/git/.ssh
mkdir -p /data/ssh
mkdir -p /data/gitea/conf
mkdir -p "${GITEA_TEMP}"
chmod ug+rwx "${GITEA_TEMP}"

if [ "$(id -u)" = 0 ]; then
	chmod -R 700 /data/git/.ssh
	chmod -R 700 /data/
	chown 1000 -R /data
	chown 1000:1000 "${GITEA_TEMP}"
else
	# Rootless pods run this as UID 1000 and get access through fsGroup. A
	# previous root-mode pod may have left root-owned files, which only root
	# can chmod; tighten the ones this user owns.
	find /data/git/.ssh -user "$(id -u)" -exec chmod go-rwx {} +
fi`,
		"configure_gitea.sh": configureGiteaScript,
	}
	if err := r.upsertSecret(ctx, gitea, gitea.Name+"-init", initScripts, false); err != nil {
		return ctrl.Result{}, err
	}
	password, err := r.getValkeyPassword(ctx, gitea)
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
		"indexer":    "ISSUE_INDEXER_TYPE=db",
		"metrics":    metricsSvc(gitea),
		"queue":      queueSvc(gitea, password),
		"repository": "ROOT=/data/git/gitea-repositories",
		"security":   "INSTALL_LOCK=true",
		"server":     serverSvc(gitea),
		"session":    sessionSvc(gitea, password),
	}
	if gitea.Spec.ObjectStorage != nil {
		//inlineConfig["storage.object"] = storageSvc(gitea, access, secret)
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
	for section, config := range mailer {
		inlineConfig[section] = config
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
	configScripts := map[string]string{
		"assertions": "",
		"config_environment.sh": `#!/usr/bin/env bash
    set -euo pipefail

    function env2ini::log() {
      printf "${1}\n"
    }

    function env2ini::read_config_to_env() {
      local section="${1}"
      local line="${2}"

      if [[ -z "${line}" ]]; then
        # skip empty line
        return
      fi
      
      # 'xargs echo -n' trims all leading/trailing whitespaces and a trailing new line
      local setting="$(awk -F '=' '{print $1}' <<< "${line}" | xargs echo -n)"

      if [[ -z "${setting}" ]]; then
        env2ini::log '  ! invalid setting'
        exit 1
      fi

      local value=''
      local regex="^${setting}(\s*)=(\s*)(.*)"
      if [[ $line =~ $regex ]]; then
        value="${BASH_REMATCH[3]}"
      else
        env2ini::log '  ! invalid setting'
        exit 1
      fi

      env2ini::log "    + '${setting}'"

      if [[ -z "${section}" ]]; then
        export "GITEA____${setting^^}=${value}"                           # '^^' makes the variable content uppercase
        return
      fi

      local masked_section="${section//./_0X2E_}"                            # '//' instructs to replace all matches
      masked_section="${masked_section//-/_0X2D_}"

      export "GITEA__${masked_section^^}__${setting^^}=${value}"        # '^^' makes the variable content uppercase
    }

    function env2ini::reload_preset_envs() {
      env2ini::log "Reloading preset envs..."

      while read -r line; do
        if [[ -z "${line}" ]]; then
          # skip empty line
          return
        fi

        # 'xargs echo -n' trims all leading/trailing whitespaces and a trailing new line
        local setting="$(awk -F '=' '{print $1}' <<< "${line}" | xargs echo -n)"

        if [[ -z "${setting}" ]]; then
          env2ini::log '  ! invalid setting'
          exit 1
        fi

        local value=''
        local regex="^${setting}(\s*)=(\s*)(.*)"
        if [[ $line =~ $regex ]]; then
          value="${BASH_REMATCH[3]}"
        else
          env2ini::log '  ! invalid setting'
          exit 1
        fi

        env2ini::log "  + '${setting}'"

        export "${setting^^}=${value}"                           # '^^' makes the variable content uppercase
      done < "/tmp/existing-envs"

      rm /tmp/existing-envs
    }


    function env2ini::process_config_file() {
      local config_file="${1}"
      local section="$(basename "${config_file}")"

      if [[ $section == '_generals_' ]]; then
        env2ini::log "  [ini root]"
        section=''
      else
        env2ini::log "  ${section}"
      fi

      while read -r line; do
        env2ini::read_config_to_env "${section}" "${line}"
      done < <(awk 1 "${config_file}")                             # Helm .toYaml trims the trailing new line which breaks line processing; awk 1 ... adds it back while reading
    }

    function env2ini::load_config_sources() {
      local path="${1}"

      if [[ -d "${path}" ]]; then
        env2ini::log "Processing $(basename "${path}")..."

        while read -d '' configFile; do
          env2ini::process_config_file "${configFile}"
        done < <(find "${path}" -type l -not -name '..data' -print0)

        env2ini::log "\n"
      fi
    }

    function env2ini::generate_initial_secrets() {
      # These environment variables will either be
      #   - overwritten with user defined values,
      #   - initially used to set up Gitea
      # Anyway, they won't harm existing app.ini files

      export GITEA__SECURITY__INTERNAL_TOKEN=$(gitea generate secret INTERNAL_TOKEN)
      export GITEA__SECURITY__SECRET_KEY=$(gitea generate secret SECRET_KEY)
      export GITEA__OAUTH2__JWT_SECRET=$(gitea generate secret JWT_SECRET)
      export GITEA__SERVER__LFS_JWT_SECRET=$(gitea generate secret LFS_JWT_SECRET)

      env2ini::log "...Initial secrets generated\n"
    }
    
    # save existing envs prior to script execution. Necessary to keep order of preexisting and custom envs
    env | (grep -e '^GITEA__' || [[ $? == 1 ]]) > /tmp/existing-envs
    
    # MUST BE CALLED BEFORE OTHER CONFIGURATION
    env2ini::generate_initial_secrets

    env2ini::load_config_sources '/env-to-ini-mounts/inlines/'
    env2ini::load_config_sources '/env-to-ini-mounts/additionals/'

    # load existing envs to override auto generated envs
    env2ini::reload_preset_envs

    env2ini::log "=== All configuration sources loaded ===\n"

    # safety to prevent rewrite of secret keys if an app.ini already exists
    if [ -f ${GITEA_APP_INI} ]; then
      env2ini::log 'An app.ini file already exists. To prevent overwriting secret keys, these settings are dropped and remain unchanged:'
      env2ini::log '  - security.INTERNAL_TOKEN'
      env2ini::log '  - security.SECRET_KEY'
      env2ini::log '  - oauth2.JWT_SECRET'
      env2ini::log '  - server.LFS_JWT_SECRET'

      unset GITEA__SECURITY__INTERNAL_TOKEN
      unset GITEA__SECURITY__SECRET_KEY
      unset GITEA__OAUTH2__JWT_SECRET
      unset GITEA__SERVER__LFS_JWT_SECRET
    fi

    # Gitea 1.26 replaced the standalone environment-to-ini (which took -o)
    # with a wrapper around "gitea config edit-ini --in-place"; --config
    # names the file to update in both.
    environment-to-ini --config "$GITEA_APP_INI"`,
	}
	if err := r.upsertSecret(ctx, gitea, gitea.Name+"-config", configScripts, false); err != nil {
		return ctrl.Result{}, err
	}
	// The pod mounts these Secrets; hashing them into the pod template rolls
	// the pod through the StatefulSet whenever Gitea's config changes.
	if err := r.upsertGiteaSts(ctx, gitea, configHash(initScripts, configScripts, inlineConfig)); err != nil {
		return ctrl.Result{}, err
	}
	if err := r.upsertPDB(ctx, gitea); err != nil {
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

	up, _ := r.podUP(ctx, gitea)
	if !up {
		return ctrl.Result{RequeueAfter: time.Second * 5}, nil
	}
	logger.Info("pod up", "sts", gitea.Name)
	if !r.apiUP(ctx, gitea) {
		return ctrl.Result{RequeueAfter: time.Second * 5}, nil
	}
	logger.Info("api is up", "sts", gitea.Name)
	if err := r.adminToken(ctx, gitea); err != nil {
		return ctrl.Result{RequeueAfter: time.Second * 5}, nil
	}

	return ctrl.Result{}, nil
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
func (r *GiteaReconciler) upsertCNPG(ctx context.Context, gitea *hyperv1.Gitea) error {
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
			ImageName: "ghcr.io/cloudnative-pg/postgresql:17",
			StorageConfiguration: cnpgv1.StorageConfiguration{
				Size: sizeString(databaseSize(gitea)),
			},
			Bootstrap: &cnpgv1.BootstrapConfiguration{
				InitDB: &cnpgv1.BootstrapInitDB{
					Database: gitea.Name,
					Owner:    gitea.Name,
				},
			},
			Resources: corev1.ResourceRequirements{
				Requests: corev1.ResourceList{
					corev1.ResourceCPU:    resource.MustParse("10m"),
					corev1.ResourceMemory: resource.MustParse("128Mi"),
				},
				Limits: corev1.ResourceList{
					corev1.ResourceCPU:    resource.MustParse("1500m"),
					corev1.ResourceMemory: resource.MustParse("1280Mi"),
				},
			},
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
	// CNPG grows its PVCs when storage.size grows and the StorageClass allows
	// expansion.
	if size, grow := growSize(r.Recorder, gitea, "database", existing.Spec.StorageConfiguration.Size, databaseSize(gitea)); grow {
		existing.Spec.StorageConfiguration.Size = size
		if err := r.Update(ctx, existing); err != nil {
			logger.Error(err, "failed to grow CNPG cluster storage")
			return err
		}
	}
	return nil
}

// }}}

// upsertPG - Create or update a postgres cluster {{{
func (r *GiteaReconciler) upsertPG(ctx context.Context, gitea *hyperv1.Gitea) error {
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
			Resources: &zalandov1.Resources{
				ResourceRequests: zalandov1.ResourceDescription{
					CPU:    ptrString("10m"),
					Memory: ptrString("128Mi"),
				},
				ResourceLimits: zalandov1.ResourceDescription{
					CPU:    ptrString("1500m"),
					Memory: ptrString("1280Mi"),
				},
			},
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
				DockerImage: "quay.io/prometheuscommunity/postgres-exporter:v0.15.0",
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
	// The Zalando operator grows its PVCs when volume.size grows and the
	// StorageClass allows expansion.
	if size, grow := growSize(r.Recorder, gitea, "database", existing.Spec.Size, databaseSize(gitea)); grow {
		existing.Spec.Size = size
		if err := r.Update(ctx, existing); err != nil {
			logger.Error(err, "failed to grow postgres volume")
			return err
		}
	}
	return nil
}

// }}}

// pgRunning - check the postgres CR for state {{{
func (r *GiteaReconciler) pgRunning(ctx context.Context, gitea *hyperv1.Gitea) (bool, error) {
	if gitea.Spec.Postgres.Provider == Cnpg {
		cnpg := &cnpgv1.Cluster{}
		if err := r.Get(ctx, types.NamespacedName{Name: gitea.Name + "-db", Namespace: gitea.Namespace}, cnpg); err != nil {
			return false, err
		}
		if cnpg.Status.Phase == cnpgv1.PhaseHealthy {
			return true, nil
		}
		return false, nil
	}
	l := labels(gitea.Name)
	l["app.kubernetes.io/component"] = DATABASE
	pg := &zalandov1.Postgresql{
		ObjectMeta: metav1.ObjectMeta{
			Name:      gitea.Name + "-" + gitea.Name,
			Namespace: gitea.Namespace,
			Labels:    l,
		},
	}
	if err := r.Get(ctx, types.NamespacedName{Name: gitea.Name + "-" + gitea.Name, Namespace: gitea.Namespace}, pg); err != nil {
		return false, err
	}
	if pg.Status.PostgresClusterStatus == "Running" {
		return true, nil
	}
	return false, nil
}

// }}}

// upsertValkey - Create or update a valkey cluster {{{
func (r *GiteaReconciler) upsertValkey(ctx context.Context, gitea *hyperv1.Gitea) error {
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

// }}}

// valkeyRunning - check the valkey CR for state {{{
func (r *GiteaReconciler) valkeyRunning(ctx context.Context, gitea *hyperv1.Gitea) (bool, error) {
	l := labels(gitea.Name)
	l["app.kubernetes.io/component"] = "cache"
	vk := &valkeyv1.Valkey{
		ObjectMeta: metav1.ObjectMeta{
			Name:      gitea.Name + "-valkey",
			Namespace: gitea.Namespace,
			Labels:    l,
		},
	}
	if err := r.Get(ctx, types.NamespacedName{Name: gitea.Name + "-valkey", Namespace: gitea.Namespace}, vk); err != nil {
		return false, err
	}
	if vk.Status.Ready {
		return true, nil
	}
	return false, nil
}

// }}}

func (r *GiteaReconciler) getObjectStorage(ctx context.Context, gitea *hyperv1.Gitea) (string, string, error) {
	access, secret := "", ""
	if gitea.Spec.ObjectStorage == nil {
		return access, secret, nil
	}
	scrt := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      gitea.Name + "-object",
			Namespace: gitea.Namespace,
		},
	}
	if err := r.Get(ctx, types.NamespacedName{Name: gitea.Name + "-object", Namespace: gitea.Namespace}, scrt); err != nil {
		return access, secret, err
	}

	access = string(scrt.Data["access"])
	secret = string(scrt.Data["secret"])
	return access, secret, nil
}

func serverSvc(gitea *hyperv1.Gitea) string {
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

func cacheSvc(gitea *hyperv1.Gitea, password string) string {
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

func storageSvc(gitea *hyperv1.Gitea, access, secret string) string {
	storage := `TYPE=local`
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

func sessionSvc(gitea *hyperv1.Gitea, password string) string {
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

func queueSvc(gitea *hyperv1.Gitea, password string) string {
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

func metricsSvc(gitea *hyperv1.Gitea) string {
	metrics := "ENABLED=false"
	if gitea.Spec.Prometheus {
		metrics = `ENABLED=true
ENABLED_ISSUE_BY_REPOSITORY=true
ENABLED_ISSUE_BY_LABEL=false`
	}
	return metrics
}

func (r *GiteaReconciler) getValkeyPassword(ctx context.Context, gitea *hyperv1.Gitea) (string, error) {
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

func (r *GiteaReconciler) getCertManagerIp(ctx context.Context) (string, error) {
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
func (r *GiteaReconciler) clusterDomain(ctx context.Context, gitea *hyperv1.Gitea) string {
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

func (r *GiteaReconciler) getCACertificate(ctx context.Context, gitea *hyperv1.Gitea) ([]byte, error) {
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
	tls := &corev1.Secret{}
	err := r.Get(ctx, types.NamespacedName{Namespace: gitea.Namespace, Name: cert.Spec.SecretName}, tls)
	if err != nil {
		logger.Error(err, "failed to get tls secret")
		return []byte{}, err
	}
	return tls.Data["ca.crt"], nil
}

func (r *GiteaReconciler) upsertCertificate(ctx context.Context, gitea *hyperv1.Gitea) error {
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

func (r *GiteaReconciler) upsertGiteaSa(ctx context.Context, gitea *hyperv1.Gitea) error {
	logger := log.FromContext(ctx)
	sa := &corev1.ServiceAccount{
		ObjectMeta: metav1.ObjectMeta{
			Name:      gitea.Name,
			Namespace: gitea.Namespace,
			Labels:    labels(gitea.Name),
		},
	}
	if err := controllerutil.SetControllerReference(gitea, sa, r.Scheme); err != nil {
		return err
	}
	err := r.Get(ctx, types.NamespacedName{Name: gitea.Name, Namespace: gitea.Namespace}, sa)
	if err != nil && errors.IsNotFound(err) {
		r.Recorder.Eventf(gitea, nil, corev1.EventTypeNormal, "Creating",
			"ServiceAccountCreate", "ServiceAccount %s is being created", gitea.Name)
		if err := r.Create(ctx, sa); err != nil {
			logger.Error(err, "failed to create serviceaccount")
			return err
		}
	} else {
		return err
	}
	return nil
}

// giteaRoleRules are the permissions the anvil sidecar needs: it reads Auths
// and their client Secrets, adds and removes its finalizer on Auths, reports
// status, and deletes its own pod to restart Gitea after changing a login
// source's provider settings.
// giteaPodName is the name of the Gitea StatefulSet's only pod.
func giteaPodName(gitea *hyperv1.Gitea) string {
	return statefulSetPodName(gitea.Name, 0)
}

func giteaRoleRules(gitea *hyperv1.Gitea) []rbacv1.PolicyRule {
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
			Resources: []string{"auths/status"},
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
	}
}

func (r *GiteaReconciler) upsertGiteaRole(ctx context.Context, gitea *hyperv1.Gitea) error {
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

func (r *GiteaReconciler) upsertGiteaRoleBinding(ctx context.Context, gitea *hyperv1.Gitea) error {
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

func (r *GiteaReconciler) upsertServiceMonitor(ctx context.Context, gitea *hyperv1.Gitea) error {
	logger := log.FromContext(ctx)

	labelSelector := labels(gitea.Name)
	labelSelector["app.kubernetes.io/component"] = Metrics
	labelSelector["app.kubernetes.io/app"] = Gitea

	l := labels(gitea.Name)
	l["app.kubernetes.io/component"] = Metrics
	for k, v := range gitea.Spec.PrometheusLabels {
		l[k] = v
	}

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
	err := r.Get(ctx, types.NamespacedName{Name: gitea.Name, Namespace: gitea.Namespace}, sm)
	if err != nil && errors.IsNotFound(err) {
		if err := r.Create(ctx, sm); err != nil {
			logger.Error(err, "failed to create servicemonitor")
			return err
		}
		r.Recorder.Eventf(gitea, sm, corev1.EventTypeNormal, "Creating",
			"ServiceMonitorCreate", "ServiceMonitor %s is being created", gitea.Name)
	} else {
		return err
	}
	return nil
}

func (r *GiteaReconciler) upsertMetricsService(ctx context.Context, gitea *hyperv1.Gitea) error {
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

func (r *GiteaReconciler) upsertServiceMonitorPG(ctx context.Context, gitea *hyperv1.Gitea) error {
	logger := log.FromContext(ctx)

	labelSelector := map[string]string{}
	labelSelector["app.kubernetes.io/component"] = Metrics
	labelSelector["app.kubernetes.io/app"] = "postgres"

	l := labels(gitea.Name)
	l["app.kubernetes.io/component"] = Metrics
	for k, v := range gitea.Spec.PrometheusLabels {
		l[k] = v
	}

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

func (r *GiteaReconciler) upsertMetricsServicePG(ctx context.Context, gitea *hyperv1.Gitea) error {
	logger := log.FromContext(ctx)

	l := labels(gitea.Name)
	l["app.kubernetes.io/component"] = Metrics
	l["app.kubernetes.io/app"] = "postgres"

	dbLabels := map[string]string{
		"application": "spilo",
		"team":        gitea.Name,
	}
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
	err := r.Get(ctx, types.NamespacedName{Name: gitea.Name + "-db-metrics", Namespace: gitea.Namespace}, svc)
	if err != nil && errors.IsNotFound(err) {
		if err := r.Create(ctx, svc); err != nil {
			logger.Error(err, "failed to create metrics service")
			return err
		}
		r.Recorder.Eventf(gitea, svc, corev1.EventTypeNormal, "Creating",
			"MetricsServiceCreate", "Metrics Service %s is being created", gitea.Name+"-db-metrics")
	} else {
		return err
	}
	return nil
}

func matchSecrets(base, match corev1.Secret) bool {
	for k, v := range base.Data {
		val, ok := match.Data[k]
		if !ok {
			return false
		}
		if !bytes.Equal(val, v) {
			return false
		}
	}
	for k, v := range match.Data {
		val, ok := base.Data[k]
		if !ok {
			return false
		}
		if !bytes.Equal(val, v) {
			return false
		}
	}
	return true
}

// objectStorageRegion returns the object storage region: the spec's, or for
// GCS "auto", and for S3 AWS_REGION or else us-east-1.
func objectStorageRegion(gitea *hyperv1.Gitea) string {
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
// with, so provisioning and cleanup reach the same place.
func objectStorageOpts(gitea *hyperv1.Gitea) *hclient.ObjectOpts {
	endpoint := gitea.Spec.ObjectStorage.Endpoint
	if endpoint == "" && gitea.Spec.ObjectStorage.Type == GCS {
		endpoint = "storage.googleapis.com"
	}
	return &hclient.ObjectOpts{
		Endpoint:      endpoint,
		CloudProvider: gitea.Spec.ObjectStorage.Type,
		Region:        objectStorageRegion(gitea),
	}
}

func (r *GiteaReconciler) upsertObject(ctx context.Context, gitea *hyperv1.Gitea) (string, string, error) {
	logger := log.FromContext(ctx)

	objClient, err := r.objectClient(ctx, objectStorageOpts(gitea))
	if err != nil {
		logger.Error(err, "failed to create object client")
		return "", "", err
	}
	buckets, err := objClient.ListBuckets()
	if err != nil {
		logger.Error(err, "failed to list buckets")
		return "", "", err
	}
	bucketName := objectBucketName(gitea)
	found := false
	for _, bucket := range buckets {
		if bucket == bucketName {
			found = true
			break
		}
	}
	if !found {
		if err := objClient.CreateBucket(bucketName); err != nil {
			logger.Error(err, "failed to create bucket")
			return "", "", err
		}
	}
	access, secret, err := r.getObjectStorage(ctx, gitea)
	if err == nil && access != "" && secret != "" {
		return access, secret, nil
	}

	logger.Info("creating object storage")

	access, secret, err = objClient.Credentials(objectUserName(gitea), bucketName)
	if err != nil {
		logger.Error(err, "failed to get credentials")
		return "", "", err
	}

	if err := r.upsertSecret(ctx, gitea, gitea.Name+"-object", map[string]string{
		"access": access,
		"secret": secret,
	}, false); err != nil {
		logger.Error(err, "failed to upsert secret object")
		return "", "", err
	}
	if !controllerutil.ContainsFinalizer(gitea, objectFinalizer) {
		controllerutil.AddFinalizer(gitea, objectFinalizer)
		if err := r.Update(ctx, gitea); err != nil {
			logger.Error(err, "failed to add finalizers")
			return access, secret, err
		}
	}

	return access, secret, nil
}

// finalizeGitea runs the cleanup a Gitea being deleted holds a finalizer
// for: its object storage user and bucket. A failed cleanup keeps the
// finalizer, so it is retried, and is reported as an event. Without
// spec.objectStorage there is nothing to say which provider holds the
// bucket, so the finalizer is released with a warning.
func (r *GiteaReconciler) finalizeGitea(ctx context.Context, gitea *hyperv1.Gitea) error {
	if !controllerutil.ContainsFinalizer(gitea, objectFinalizer) {
		return nil
	}
	if gitea.Spec.ObjectStorage != nil {
		if err := r.deleteObject(ctx, gitea); err != nil {
			r.Recorder.Eventf(gitea, nil, corev1.EventTypeWarning, "ObjectStorageCleanupFailed", "Delete",
				"Failed to delete the object storage bucket or user: %v", err)
			return err
		}
	} else {
		r.Recorder.Eventf(gitea, nil, corev1.EventTypeWarning, "ObjectStorageNotCleanedUp", "Delete",
			"spec.objectStorage was removed, so its bucket and user, if any, were left in place")
	}
	controllerutil.RemoveFinalizer(gitea, objectFinalizer)
	return r.Update(ctx, gitea)
}

func (r *GiteaReconciler) deleteObject(ctx context.Context, gitea *hyperv1.Gitea) error {
	logger := log.FromContext(ctx)

	bucketName := objectBucketName(gitea)
	userName := objectUserName(gitea)

	// The same region and endpoint as upsertObject: without them the AWS
	// client has no region unless AWS_REGION is set, and the delete fails.
	objClient, err := r.objectClient(ctx, objectStorageOpts(gitea))
	if err != nil {
		logger.Error(err, "failed to create object client")
		return err
	}
	if err := objClient.DeleteUser(userName); err != nil {
		logger.Error(err, "failed to delete user", "user", userName)
		return err
	}
	if err := objClient.DeleteBucket(bucketName); err != nil {
		logger.Error(err, "failed to delete bucket", "bucket", bucketName)
		return err
	}

	return nil
}

func (r *GiteaReconciler) upsertSecret(ctx context.Context, gitea *hyperv1.Gitea, name string, strData map[string]string, once bool) error {
	logger := log.FromContext(ctx)
	data := map[string][]byte{}
	for k, v := range strData {
		data[k] = []byte(v)
	}
	secret := corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: gitea.Namespace,
			Labels:    labels(gitea.Name),
		},
		Data: data,
		Type: "Opaque",
	}
	fetched := secret
	if err := controllerutil.SetControllerReference(gitea, &secret, r.Scheme); err != nil {
		return err
	}
	if err := controllerutil.SetControllerReference(gitea, &fetched, r.Scheme); err != nil {
		return err
	}
	err := r.Get(ctx, types.NamespacedName{Name: name, Namespace: gitea.Namespace}, &fetched)
	if err != nil && errors.IsNotFound(err) {
		r.Recorder.Eventf(gitea, nil, corev1.EventTypeNormal, "Creating",
			"SecretCreate", "Secret %s is being created", name)
		if err := r.Create(ctx, &secret); err != nil {
			logger.Error(err, "failed to create secret")
			return err
		}
	} else if err == nil && !once {
		if !matchSecrets(fetched, secret) {
			logger.Info("secrets unmatched, updating")
			r.Recorder.Eventf(gitea, &fetched, corev1.EventTypeNormal, "Updating",
				"SecretUpdate", "Secret %s is being updated", name)
			if err := r.Update(ctx, &secret); err != nil {
				logger.Error(err, "failed to update secret")
				return err
			}
		}
	} else {
		return err
	}
	return nil
}

// dataVolume is the name of the persistent volume Gitea and the runners
// keep their state on.
const dataVolume = "data"

func ptrInt32(num int) *int32 {
	num32 := int32(num) // #nosec G115
	return &num32
}

func ptrBool(bol bool) *bool {
	return &bol
}

func ptrString(str string) *string {
	return &str
}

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

func image(gitea *hyperv1.Gitea) string {
	if gitea.Spec.Rootless {
		return rootlessImage(gitea.Spec.Image)
	}
	return gitea.Spec.Image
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

func (r *GiteaReconciler) podUP(ctx context.Context, gitea *hyperv1.Gitea) (bool, error) {
	logger := log.FromContext(ctx)
	if gitea.Status.Ready {
		return true, nil
	}
	pods := &corev1.PodList{}
	err := r.List(ctx, pods, client.InNamespace(gitea.Namespace))
	if err != nil {
		logger.Error(err, "failed to fetch pods")
		return false, err
	}
	for _, pod := range pods.Items {
		if pod.Labels["app.kubernetes.io/name"] != Gitea {
			continue
		}
		if pod.Labels["app.kubernetes.io/component"] == "deployment" && pod.Labels["app.kubernetes.io/instance"] == gitea.Name {
			for _, cond := range pod.Status.Conditions {
				if cond.Type == "Ready" && cond.Status == "True" {
					if err := r.setCondition(ctx, gitea, "InstanceReady", "True", "InstanceReady", "Pod Up"); err != nil {
						return true, err
					}
					return true, nil
				}
			}
		}
	}
	if err := r.setCondition(ctx, gitea, "InstanceReady", "False", "InstanceReady", "Pod Down"); err != nil {
		return false, err
	}
	return false, nil
}

func (r *GiteaReconciler) httpClient(ctx context.Context, gitea *hyperv1.Gitea) (*http.Client, error) {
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

func (r *GiteaReconciler) apiUP(ctx context.Context, gitea *hyperv1.Gitea) bool {
	logger := log.FromContext(ctx)
	httpClient, err := r.httpClient(ctx, gitea)
	if err != nil {
		logger.Error(err, "failed to get http client")
		return false
	}
	url := "http://" + gitea.Name + "." + gitea.Namespace + ".svc"
	if gitea.Spec.TLS {
		url = "https://" + gitea.Name + "." + gitea.Namespace + ".svc"
	}
	_, err = httpClient.Get(url)
	if err != nil {
		logger.Error(err, "failed to get url "+url)
		if err := r.setCondition(ctx, gitea, "Ready", "False", "Ready", "Api Down"); err != nil {
			logger.Error(err, "Gitea status update failed.")
			return false
		}
		return false
	}
	if !gitea.Status.Ready {
		if err := r.setCondition(ctx, gitea, "Ready", "True", "Ready", "Api Up"); err != nil {
			logger.Error(err, "Gitea status update failed.")
			return false
		}
		gitea.Status.Ready = true
		if err := r.Client.Status().Update(ctx, gitea); err != nil {
			logger.Error(err, "Gitea status update failed.")
			return false
		}
	}

	return true
}

func (r *GiteaReconciler) adminToken(ctx context.Context, gitea *hyperv1.Gitea) error {
	logger := log.FromContext(ctx)
	logger.Info("checking for admin token", "Secret", gitea.Name+"-admin")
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
	tok, ok := secret.Data["token"]
	if ok && len(tok) != 0 && string(tok) != "" {
		logger.Info("token detected, skipping", "Secret", gitea.Name+"-admin")
		return nil
	}
	logger.Info("creating admin token", "SecretName", gitea.Name+"-admin")
	body := []byte(`{"name":"admin","scopes": ["write:admin","write:organization","write:repository","write:user"]}`)
	url := "http://" + gitea.Name + "." + gitea.Namespace + ".svc/api/v1/users/gitea/tokens"
	if gitea.Spec.TLS {
		url = "https://" + gitea.Name + "." + gitea.Namespace + ".svc/api/v1/users/gitea/tokens"
	}
	httpClient, err := r.httpClient(ctx, gitea)
	if err != nil {
		logger.Error(err, "failed to get http client")
		return err
	}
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
	if err := r.Update(ctx, secret); err != nil {
		logger.Error(err, "failed to update secret "+gitea.Name+"-admin."+gitea.Namespace)
		return err
	}
	r.Recorder.Eventf(gitea, secret, corev1.EventTypeNormal, "Creating",
		"AdminTokenCreate", "Admin token created and added to %s secret", gitea.Name+"-admin")
	if err := r.setCondition(ctx, gitea, "ApiToken", "True", "ApiToken", "Api Token Provisioned"); err != nil {
		logger.Error(err, "Gitea status update failed.")
		return err
	}

	return nil
}

type tokenResponse struct {
	Id     int      `json:"id"`
	Name   string   `json:"name"`
	Scopes []string `json:"scopes"`
	Token  string   `json:"sha1"`
}

func (r *GiteaReconciler) upsertPDB(ctx context.Context, gitea *hyperv1.Gitea) error {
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
func (r *GiteaReconciler) upsertGiteaSts(ctx context.Context, gitea *hyperv1.Gitea, cfgHash string) error {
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
							RunAsNonRoot: ptrBool(true),
						}, */
					InitContainers: []corev1.Container{
						{
							Name:         "init-directories",
							Env:          env(nil),
							Image:        image(gitea),
							VolumeMounts: volumes(map[string]string{"init": "/usr/sbin"}),
							Command: []string{
								"/usr/sbin/init_directory_structure.sh",
							},
						},
						{
							Name:         "init-app-ini",
							Env:          env(nil),
							Image:        image(gitea),
							VolumeMounts: volumes(map[string]string{"config": "/usr/sbin", "inline-config-sources": "/env-to-ini-mounts/inlines/"}),
							Command: []string{
								"/usr/sbin/config_environment.sh",
							},
						},
						{
							Name:         "configure-gitea",
							Env:          env(map[string]string{"HOME": "/data/gitea/git"}), // "GITEA_ADMIN_USERNAME": Gitea, "GITEA_ADMIN_PASSWORD": "changeme"}),
							Image:        image(gitea),
							VolumeMounts: volumes(map[string]string{"init": "/usr/sbin"}),
							Command: []string{
								"/usr/sbin/configure_gitea.sh",
							},
							SecurityContext: &corev1.SecurityContext{
								RunAsUser: nonRootID(),
							},
						},
					},
					Containers: []corev1.Container{
						{
							Name:         Gitea,
							Env:          env(map[string]string{"SSH_LISTEN_PORT": "2222", "SSH_PORT": "22", "HOME": "/data/gitea/git", "TMPDIR": "/tmp/gitea"}),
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
								"HOME":           "/data/gitea/git",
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
								"/manager",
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
								AllowPrivilegeEscalation: ptrBool(false),
								Capabilities: &corev1.Capabilities{
									Drop: []corev1.Capability{
										"ALL",
									},
								},
							},
						},
					},
					Volumes: []corev1.Volume{
						{
							Name: "init",
							VolumeSource: corev1.VolumeSource{
								Secret: &corev1.SecretVolumeSource{
									SecretName:  gitea.Name + "-init",
									DefaultMode: ptrInt32(110),
								},
							},
						},
						{
							Name: "config",
							VolumeSource: corev1.VolumeSource{
								Secret: &corev1.SecretVolumeSource{
									SecretName:  gitea.Name + "-config",
									DefaultMode: ptrInt32(110),
								},
							},
						},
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
	}
	sts.Spec.Template.Spec.InitContainers[2].Env = append(sts.Spec.Template.Spec.InitContainers[2].Env, admins...)
	sts.Spec.Template.Spec.Containers[1].Env = append(sts.Spec.Template.Spec.Containers[1].Env, admins...)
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
		sts.Spec.Template.Spec.InitContainers[0].VolumeMounts = append(sts.Spec.Template.Spec.InitContainers[0].VolumeMounts, corev1.VolumeMount{
			Name:      TLS,
			MountPath: _CERTS,
		})
		sts.Spec.Template.Spec.InitContainers[1].VolumeMounts = append(sts.Spec.Template.Spec.InitContainers[1].VolumeMounts, corev1.VolumeMount{
			Name:      TLS,
			MountPath: _CERTS,
		})
		sts.Spec.Template.Spec.InitContainers[2].VolumeMounts = append(sts.Spec.Template.Spec.InitContainers[2].VolumeMounts, corev1.VolumeMount{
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
	sts.Spec.Template.Spec.InitContainers[1].Env = append(sts.Spec.Template.Spec.InitContainers[1].Env, dbs...)
	sts.Spec.Template.Spec.InitContainers[2].Env = append(sts.Spec.Template.Spec.InitContainers[2].Env, dbs...)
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
	if gitea.Spec.Rootless {
		applyRestricted(&sts.Spec.Template.Spec, r.OpenShift)
	}
	if cfgHash != "" {
		sts.Spec.Template.Annotations = map[string]string{configHashKey: cfgHash}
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
	if !templateChanged(&existing.Spec.Template, &sts.Spec.Template) {
		return nil
	}
	existing.Spec.Template = sts.Spec.Template
	if err := r.Update(ctx, existing); err != nil {
		return err
	}
	r.Recorder.Eventf(gitea, nil, corev1.EventTypeNormal, "Updated",
		"StatefulSetUpdate", "StatefulSet %s pod template updated", gitea.Name)
	return nil
}

// openShiftIngressClass is the IngressClass the OpenShift router turns into
// Routes.
const openShiftIngressClass = "openshift-default"

// routeTerminationAnnotation sets the TLS termination of the Route OpenShift
// creates for an Ingress.
const routeTerminationAnnotation = "route.openshift.io/termination"

// giteaIngress returns the desired Ingress for the Gitea instance.
func giteaIngress(gitea *hyperv1.Gitea) *netv1.Ingress {
	hostname := gitea.Spec.Ingress.Host
	if hostname == "" {
		hostname = "git.example.com"
	}
	className := gitea.Spec.Ingress.ClassName
	if className == "" {
		className = "nginx"
	}
	// Copy, so the Gitea resource's own map is never modified.
	annotations := maps.Clone(gitea.Spec.Ingress.Annotations)
	if annotations == nil {
		annotations = map[string]string{}
	}
	if gitea.Spec.TLS {
		annotations["nginx.ingress.kubernetes.io/backend-protocol"] = "HTTPS"
	}
	tls := []netv1.IngressTLS{{Hosts: []string{hostname}, SecretName: gitea.Name + "-ingress-tls"}}
	if className == openShiftIngressClass {
		// Nothing creates <gitea>-ingress-tls on OpenShift, and the router
		// skips an Ingress whose TLS Secret is missing. Without a TLS section
		// and with an edge termination, it creates a Route served with the
		// router's default certificate. Edge suits spec.tls false (Gitea
		// serves HTTP); with spec.tls true, set the termination yourself.
		tls = nil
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
			IngressClassName: ptrString(className),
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
			TLS: tls,
		},
	}
}

// upsertGiteaIngress creates the Ingress, or updates it when its spec or the
// annotations the operator sets differ. Annotations others add are kept.
// With spec.gateway the routes replace it, and an Ingress the operator
// created is deleted.
func (r *GiteaReconciler) upsertGiteaIngress(ctx context.Context, gitea *hyperv1.Gitea) error {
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

// deleteGiteaIngress deletes the Ingress the operator created, if any.
func (r *GiteaReconciler) deleteGiteaIngress(ctx context.Context, gitea *hyperv1.Gitea) error {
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
func (r *GiteaReconciler) SetupWithManager(mgr ctrl.Manager) error {
	cnpgEnabled := checkCRDExists(cnpgv1.SchemeGroupVersion.WithKind("Cluster"))
	zalandoEnabled := checkCRDExists(zalandov1.SchemeGroupVersion.WithKind("Postgresql"))
	if !cnpgEnabled && !zalandoEnabled {
		return fmt.Errorf("no supported Postgres CRD detected")
	}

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
	b, err := watchSecretRefs(mgr, b, &hyperv1.Gitea{}, &hyperv1.GiteaList{}, giteaSecretRefs)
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
		Owns(&netv1.Ingress{}).
		Owns(&netv1.NetworkPolicy{}).
		For(&hyperv1.Gitea{}).
		Complete(r)
}

func checkCRDExists(gvk schema.GroupVersionKind) bool {
	cfg, err := config.GetConfig()
	if err != nil {
		return false
	}
	dc, err := discovery.NewDiscoveryClientForConfig(cfg)
	if err != nil {
		return false
	}
	apiResourceLists, err := dc.ServerResourcesForGroupVersion(gvk.GroupVersion().String())
	if err != nil {
		return false
	}
	for _, apiResource := range apiResourceLists.APIResources {
		if apiResource.Kind == gvk.Kind {
			return true
		}
	}
	return false
}
