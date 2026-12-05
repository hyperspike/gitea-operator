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

package controller

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"maps"
	"net/url"
	"strconv"
	"strings"

	g "code.gitea.io/sdk/gitea"
	cnpgv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	netv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	certv1 "github.com/cert-manager/cert-manager/pkg/apis/certmanager/v1"
	hyperv1 "hyperspike.io/forge-operator/api/v1"
	hclient "hyperspike.io/forge-operator/internal/client"
)

const (
	// woodpeckerServerImage and woodpeckerAgentImage are the releases the
	// operator is tested with.
	woodpeckerServerImage = "woodpeckerci/woodpecker-server:v3.21.0"
	woodpeckerAgentImage  = "woodpeckerci/woodpecker-agent:v3.21.0"

	woodpeckerFinalizer = "woodpecker.hyperspike.io/finalizer"
	roleWoodpecker      = "woodpecker"

	woodpeckerHTTPPort = 8000
	// woodpeckerHTTP names the server's HTTP port; woodpeckerDriver is
	// its database driver and the scheme of the connection string.
	woodpeckerHTTP     = "http"
	woodpeckerDriver   = "postgres"
	woodpeckerGRPCPort = 9000

	// woodpeckerSecretsDir is where the server and agents read their
	// credentials, through the *_FILE settings, so none are in the pod's
	// environment.
	woodpeckerSecretsDir = "/run/secrets/woodpecker" // #nosec G101 -- a directory, not a credential

	// oauthApplicationIDAnnotation on a Woodpecker's or an OAuthApp's
	// Secret records the forge's id for the OAuth2 application whose
	// credentials it holds.
	oauthApplicationIDAnnotation = "hyperspike.io/oauth-application-id"
	// woodpeckerOwnerLabel marks the database objects the operator makes in
	// the Gitea's namespace for a Woodpecker, which may be in another one.
	// Its value is a hash, since the Woodpecker's namespace and name can be
	// longer than a label value may be; woodpeckerRefAnnotation holds them.
	woodpeckerOwnerLabel    = "hyperspike.io/woodpecker"
	woodpeckerRefAnnotation = "hyperspike.io/woodpecker-ref"

	woodpeckerAgentSecretKey = "secret"
	woodpeckerDatasourceKey  = "datasource"
	woodpeckerClientKey      = "client"
	woodpeckerClientSecret   = "secret"
)

var (
	cnpgDatabaseGVK     = cnpgv1.SchemeGroupVersion.WithKind("Database")
	cnpgDatabaseRoleGVK = cnpgv1.SchemeGroupVersion.WithKind("DatabaseRole")
)

// WoodpeckerReconciler reconciles a Woodpecker object.
type WoodpeckerReconciler struct {
	client.Client
	Recorder events.EventRecorder
	Scheme   *runtime.Scheme
	// OpenShift leaves the pods' UIDs to the namespace's range.
	OpenShift bool
	// watchesDatabases is set when CloudNativePG's Database and
	// DatabaseRole kinds were served at start, so their becoming ready
	// requeues the Woodpecker; otherwise it polls.
	watchesDatabases bool
}

// +kubebuilder:rbac:groups=hyperspike.io,resources=woodpeckers,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=hyperspike.io,resources=woodpeckers/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=hyperspike.io,resources=woodpeckers/finalizers,verbs=update
// +kubebuilder:rbac:groups=postgresql.cnpg.io,resources=databases;databaseroles,verbs=get;list;watch;create;update;delete
// +kubebuilder:rbac:groups=apps,resources=deployments,verbs=get;list;watch;create;update;delete
// +kubebuilder:rbac:groups=networking.k8s.io,resources=ingresses,verbs=get;list;watch;create;update;delete
// +kubebuilder:rbac:groups=cert-manager.io,resources=certificates,verbs=get;list;watch;create;update;delete
// +kubebuilder:rbac:groups=gateway.networking.k8s.io,resources=grpcroutes;referencegrants,verbs=create;delete;get;list;watch;update

// Reconcile deploys a Woodpecker server for its Gitea: an OAuth2
// application in the forge, a database and role on the Gitea's
// CloudNativePG cluster, the shared agent secret, and the server's
// Deployment, Service and Ingress, and with spec.grpc an Ingress or
// GRPCRoute for its gRPC port. The status is built in memory and written
// once, at the end.
func (r *WoodpeckerReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	wp := &hyperv1.Woodpecker{}
	if err := r.Get(ctx, req.NamespacedName, wp); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if wp.GetDeletionTimestamp() != nil {
		return ctrl.Result{}, r.finalizeWoodpecker(ctx, wp)
	}
	if controllerutil.AddFinalizer(wp, woodpeckerFinalizer) {
		if err := r.Update(ctx, wp); err != nil {
			return ctrl.Result{}, err
		}
	}
	before := wp.DeepCopy()
	res, err := r.reconcileWoodpecker(ctx, wp)
	changed := !equality.Semantic.DeepEqual(before.Status, wp.Status)
	return finishStatus(ctx, r.Client, wp, before, changed, res, err)
}

// woodpeckerForge is the Gitea a Woodpecker builds, and its org, if any.
type woodpeckerForge struct {
	h   *hclient.Client
	git *hyperv1.Forge
	org string
}

// resolveForge builds the client for the Woodpecker's Gitea. A nil forge
// with a nil error means the Woodpecker waits, with res and its Ready
// condition saying why.
func (r *WoodpeckerReconciler) resolveForge(ctx context.Context, wp *hyperv1.Woodpecker) (*woodpeckerForge, ctrl.Result, error) {
	notReady := func(reason, msg string) {
		markCondition(wp, &wp.Status.Conditions, conditionReady, metav1.ConditionFalse, reason, msg)
	}
	if wp.Spec.Instance != nil {
		h, git, err := hclient.Build(ctx, r.Client, wp.Spec.Instance, wp.Namespace)
		switch {
		case apierrors.IsNotFound(err) && giteaGone(ctx, r.Client, *wp.Spec.Instance, wp.Namespace):
			notReady(reasonGiteaNotFound, err.Error())
			return nil, ctrl.Result{}, nil
		case err != nil:
			return nil, ctrl.Result{}, err
		case h == nil:
			notReady(reasonGiteaNotReady, fmt.Sprintf("waiting for gitea instance %q to be ready", wp.Spec.Instance.Name))
			return nil, waitForGitea(ctx, r.Client, instanceKey(*wp.Spec.Instance, wp.Namespace)), nil
		}
		return &woodpeckerForge{h: h, git: git}, ctrl.Result{}, nil
	}
	h, git, org, err := hclient.BuildFromOrg(ctx, r.Client, wp.Spec.Org, wp.Namespace)
	switch {
	case apierrors.IsNotFound(err) && org == nil:
		notReady("OrgNotFound", err.Error())
		return nil, ctrl.Result{}, nil
	case org != nil && org.Spec.Instance.Connection != nil:
		notReady("ExternalInstanceUnsupported",
			fmt.Sprintf("org %q is on a Gitea the operator doesn't deploy, which Woodpecker doesn't support yet", org.Name))
		return nil, ctrl.Result{}, nil
	case apierrors.IsNotFound(err) && giteaGone(ctx, r.Client, org.Spec.Instance, org.Namespace):
		notReady(reasonGiteaNotFound, err.Error())
		return nil, ctrl.Result{}, nil
	case err != nil:
		return nil, ctrl.Result{}, err
	case h == nil:
		notReady(reasonGiteaNotReady, fmt.Sprintf("waiting for the gitea instance of org %q to be ready", org.Name))
		return nil, waitForGitea(ctx, r.Client, instanceKey(org.Spec.Instance, org.Namespace)), nil
	case !org.Status.Provisioned:
		notReady("OrgNotReady", fmt.Sprintf("waiting for org %q to be created in its Gitea", org.Name))
		return nil, ctrl.Result{}, nil
	}
	return &woodpeckerForge{h: h, git: git, org: org.GiteaName()}, ctrl.Result{}, nil
}

func (r *WoodpeckerReconciler) reconcileWoodpecker(ctx context.Context, wp *hyperv1.Woodpecker) (ctrl.Result, error) {
	f, res, err := r.resolveForge(ctx, wp)
	if err != nil {
		markReadyCondition(wp, &wp.Status.Conditions, err, "", "", "")
		return ctrl.Result{}, err
	}
	if f == nil {
		return res, nil
	}
	if f.git.Spec.Postgres.Provider != Cnpg {
		markCondition(wp, &wp.Status.Conditions, conditionReady, metav1.ConditionFalse, "DatabaseUnsupported",
			fmt.Sprintf("gitea %q uses the %s Postgres provider; Woodpecker needs cnpg", f.git.Name, f.git.Spec.Postgres.Provider))
		return ctrl.Result{}, nil
	}
	wp.Status.URL = woodpeckerURL(wp)

	ready, err := r.upsertWoodpeckerDatabase(ctx, wp, f.git)
	if err != nil {
		markReadyCondition(wp, &wp.Status.Conditions, err, "", "", "")
		return ctrl.Result{}, err
	}
	if !ready {
		// CloudNativePG's objects are watched when its CRDs were there at
		// start; otherwise look again shortly.
		if !r.watchesDatabases {
			return ctrl.Result{RequeueAfter: giteaPollInterval}, nil
		}
		return ctrl.Result{}, nil
	}
	oauth, err := r.upsertWoodpeckerOAuth(ctx, wp, f.h)
	if err == nil {
		err = r.upsertWoodpeckerServer(ctx, wp, f, oauth)
	}
	if err != nil {
		markReadyCondition(wp, &wp.Status.Conditions, err, "", "", "")
		return ctrl.Result{}, err
	}

	dep := &appsv1.Deployment{}
	if err := r.Get(ctx, client.ObjectKey{Name: wp.Name, Namespace: wp.Namespace}, dep); err != nil {
		return ctrl.Result{}, err
	}
	if dep.Status.AvailableReplicas < 1 {
		markCondition(wp, &wp.Status.Conditions, conditionReady, metav1.ConditionFalse, "ServerNotAvailable",
			"waiting for the Woodpecker server to become available")
		return ctrl.Result{}, nil
	}
	markCondition(wp, &wp.Status.Conditions, conditionReady, metav1.ConditionTrue, reasonSynced,
		"the Woodpecker server is available at "+wp.Status.URL)
	return ctrl.Result{}, nil
}

// woodpeckerURL is spec.url without a trailing slash.
func woodpeckerURL(wp *hyperv1.Woodpecker) string {
	return strings.TrimSuffix(wp.Spec.URL, "/")
}

// woodpeckerDBName names the Postgres role and database for a Woodpecker,
// and the objects describing them in the Gitea's namespace. The Woodpecker
// may be in another namespace, so the name is derived from both its
// namespace and name, and fits Postgres' 63 characters.
func woodpeckerDBName(wp *hyperv1.Woodpecker) (pg, object string) {
	h := shortHash([]byte(wp.Namespace + "/" + wp.Name))
	return "woodpecker_" + h, "woodpecker-" + h
}

// woodpeckerOwner is the woodpeckerOwnerLabel value of a Woodpecker's
// database objects.
func woodpeckerOwner(wp *hyperv1.Woodpecker) string {
	return shortHash([]byte(wp.Namespace + "/" + wp.Name))
}

// upsertWoodpeckerDatabase makes Woodpecker's role and database on the
// Gitea's CloudNativePG cluster with a DatabaseRole and a Database, both
// reclaimed (dropped) when deleted, and writes the connection string into
// the Secret <name>-db in the Woodpecker's namespace. ready is false, with
// the Ready condition saying why, until CloudNativePG has applied both.
func (r *WoodpeckerReconciler) upsertWoodpeckerDatabase(ctx context.Context, wp *hyperv1.Woodpecker,
	git *hyperv1.Forge) (bool, error) {
	pgName, objName := woodpeckerDBName(wp)
	wp.Status.Database = pgName
	ns := git.Namespace
	owned := func(obj client.Object) {
		l := obj.GetLabels()
		if l == nil {
			l = map[string]string{}
		}
		l[woodpeckerOwnerLabel] = woodpeckerOwner(wp)
		obj.SetLabels(l)
		a := obj.GetAnnotations()
		if a == nil {
			a = map[string]string{}
		}
		a[woodpeckerRefAnnotation] = wp.Namespace + "/" + wp.Name
		obj.SetAnnotations(a)
	}

	// CloudNativePG reads the role's password from a basic-auth Secret in
	// the cluster's namespace.
	roleSecret := &corev1.Secret{}
	err := r.Get(ctx, client.ObjectKey{Name: objName, Namespace: ns}, roleSecret)
	if apierrors.IsNotFound(err) {
		password, perr := randString(32)
		if perr != nil {
			return false, perr
		}
		roleSecret = &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: objName, Namespace: ns},
			Type:       corev1.SecretTypeBasicAuth,
			Data: map[string][]byte{
				corev1.BasicAuthUsernameKey: []byte(pgName),
				corev1.BasicAuthPasswordKey: []byte(password),
			},
		}
		owned(roleSecret)
		// cnpg.io/reload makes CloudNativePG follow a change to it.
		roleSecret.Labels["cnpg.io/reload"] = strconv.FormatBool(true)
		err = r.Create(ctx, roleSecret)
	}
	if err != nil {
		return false, fmt.Errorf("database role Secret: %w", err)
	}

	cluster := corev1.LocalObjectReference{Name: git.Name + "-db"}
	role := &cnpgv1.DatabaseRole{ObjectMeta: metav1.ObjectMeta{Name: objName, Namespace: ns}}
	_, err = controllerutil.CreateOrUpdate(ctx, r.Client, role, func() error {
		owned(role)
		role.Spec.Name = pgName
		role.Spec.Login = true
		role.Spec.PasswordSecret = &cnpgv1.LocalObjectReference{Name: objName}
		role.Spec.ClusterRef = cluster
		role.Spec.ReclaimPolicy = cnpgv1.DatabaseRoleReclaimDelete
		return nil
	})
	if meta.IsNoMatchError(err) {
		markCondition(wp, &wp.Status.Conditions, conditionReady, metav1.ConditionFalse, "DatabaseRoleUnsupported",
			"CloudNativePG's DatabaseRole kind isn't installed; Woodpecker needs CloudNativePG 1.30 or later")
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("DatabaseRole: %w", err)
	}
	db := &cnpgv1.Database{ObjectMeta: metav1.ObjectMeta{Name: objName, Namespace: ns}}
	_, err = controllerutil.CreateOrUpdate(ctx, r.Client, db, func() error {
		owned(db)
		db.Spec.Name = pgName
		db.Spec.Owner = pgName
		db.Spec.ClusterRef = cluster
		db.Spec.ReclaimPolicy = cnpgv1.DatabaseReclaimDelete
		return nil
	})
	if err != nil {
		return false, fmt.Errorf("database: %w", err)
	}
	if !applied(role.Status.Applied) || !applied(db.Status.Applied) {
		msg := "waiting for CloudNativePG to create the database and its role"
		if m := role.Status.Message + db.Status.Message; m != "" {
			msg += ": " + m
		}
		markCondition(wp, &wp.Status.Conditions, conditionReady, metav1.ConditionFalse, "DatabaseNotReady", msg)
		return false, nil
	}

	dsn := (&url.URL{
		Scheme:   woodpeckerDriver,
		User:     url.UserPassword(pgName, string(roleSecret.Data[corev1.BasicAuthPasswordKey])),
		Host:     fmt.Sprintf("%s-db-rw.%s.svc:5432", git.Name, ns),
		Path:     "/" + pgName,
		RawQuery: "sslmode=require",
	}).String()
	return true, r.upsertWoodpeckerSecret(ctx, wp, wp.Name+"-db", map[string][]byte{woodpeckerDatasourceKey: []byte(dsn)}, nil)
}

func applied(b *bool) bool { return b != nil && *b }

// upsertWoodpeckerSecret writes an owned Secret with data, adding
// annotations to the ones it has.
func (r *WoodpeckerReconciler) upsertWoodpeckerSecret(ctx context.Context, wp *hyperv1.Woodpecker, name string,
	data map[string][]byte, annotations map[string]string) error {
	s := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: wp.Namespace}}
	_, err := controllerutil.CreateOrUpdate(ctx, r.Client, s, func() error {
		s.Labels = woodpeckerLabels(wp.Name)
		if len(annotations) > 0 {
			if s.Annotations == nil {
				s.Annotations = map[string]string{}
			}
			maps.Copy(s.Annotations, annotations)
		}
		s.Data = data
		return controllerutil.SetControllerReference(wp, s, r.Scheme)
	})
	return err
}

// woodpeckerOAuth is the credentials of the forge's OAuth2 application.
type woodpeckerOAuth struct {
	clientID     string
	clientSecret []byte
}

// hash identifies the credentials, so the server, which reads them at
// start, rolls when either changes.
func (o woodpeckerOAuth) hash() string {
	return shortHash(append([]byte(o.clientID+"\x00"), o.clientSecret...))
}

// woodpeckerOAuthName names the forge's OAuth2 application. A namespace
// has no dots, so the dot keeps two Woodpeckers' names apart, which a dash
// wouldn't (x in a-b and b-x in a); deleteOAuthByName relies on that.
func woodpeckerOAuthName(wp *hyperv1.Woodpecker) string {
	return "woodpecker-" + wp.Namespace + "." + wp.Name
}

// upsertWoodpeckerOAuth keeps the forge's OAuth2 application Woodpecker
// signs users in with, and its credentials in the Secret <name>-oauth. The
// forge only returns the client secret when it creates or updates the
// application, and every update generates a new one. So when the
// application no longer matches, or the Secret has lost its client secret,
// the application is updated, keeping its client ID, and the new secret is
// written straight away. The Secret's old secret is dropped first, so an
// update whose secret can't be written is retried rather than leaving a
// stale one. When the Secret itself is lost, the application named for
// this Woodpecker is deleted and created again rather than left behind.
func (r *WoodpeckerReconciler) upsertWoodpeckerOAuth(ctx context.Context, wp *hyperv1.Woodpecker,
	h *hclient.Client) (woodpeckerOAuth, error) {
	redirect := woodpeckerURL(wp) + "/authorize"
	opt := createOAuth2Option(woodpeckerOAuthName(wp), redirect)
	name := wp.Name + "-oauth"
	secret := &corev1.Secret{}
	err := r.Get(ctx, client.ObjectKey{Name: name, Namespace: wp.Namespace}, secret)
	if err != nil && !apierrors.IsNotFound(err) {
		return woodpeckerOAuth{}, err
	}
	if err == nil {
		id, _ := strconv.ParseInt(secret.Annotations[oauthApplicationIDAnnotation], 10, 64)
		app, resp, gerr := h.GetOauth2(id)
		switch {
		case gerr == nil:
			wp.Status.OAuthApplicationID = id
			held := woodpeckerOAuth{clientID: string(secret.Data[woodpeckerClientKey]),
				clientSecret: secret.Data[woodpeckerClientSecret]}
			if len(app.RedirectURIs) == 1 && app.RedirectURIs[0] == redirect && app.Name == opt.Name &&
				held.clientID == app.ClientID && len(held.clientSecret) > 0 {
				return held, nil
			}
			if len(held.clientSecret) > 0 {
				delete(secret.Data, woodpeckerClientSecret)
				if err := r.Update(ctx, secret); err != nil {
					return woodpeckerOAuth{}, err
				}
			}
			updated, _, err := h.UpdateOauth2(id, opt)
			if err != nil {
				return woodpeckerOAuth{}, fmt.Errorf("updating OAuth2 application %d: %w", id, err)
			}
			r.Recorder.Eventf(wp, nil, corev1.EventTypeNormal, "ClientSecretRegenerated", "OAuthApplicationUpdate",
				"OAuth2 application %s updated in the forge, with a new client secret", opt.Name)
			return r.writeWoodpeckerOAuth(ctx, wp, name, id, updated)
		case !isNotFound(resp):
			return woodpeckerOAuth{}, fmt.Errorf("reading OAuth2 application %d: %w", id, gerr)
		}
	}
	if err := r.deleteOAuthByName(h, opt.Name); err != nil {
		return woodpeckerOAuth{}, err
	}
	app, _, err := h.CreateOauth2(opt)
	if err != nil {
		return woodpeckerOAuth{}, fmt.Errorf("creating OAuth2 application: %w", err)
	}
	wp.Status.OAuthApplicationID = app.ID
	r.Recorder.Eventf(wp, nil, corev1.EventTypeNormal, "Created", "OAuthApplicationCreate",
		"OAuth2 application %s created in the forge", opt.Name)
	return r.writeWoodpeckerOAuth(ctx, wp, name, app.ID, app)
}

// writeWoodpeckerOAuth writes the credentials the forge returned for the
// application id to the Secret name.
func (r *WoodpeckerReconciler) writeWoodpeckerOAuth(ctx context.Context, wp *hyperv1.Woodpecker, name string,
	id int64, app *g.Oauth2) (woodpeckerOAuth, error) {
	if app == nil || app.ClientID == "" || app.ClientSecret == "" {
		return woodpeckerOAuth{}, fmt.Errorf("OAuth2 application %d: the forge returned no credentials", id)
	}
	oauth := woodpeckerOAuth{clientID: app.ClientID, clientSecret: []byte(app.ClientSecret)}
	return oauth, r.upsertWoodpeckerSecret(ctx, wp, name,
		map[string][]byte{woodpeckerClientKey: []byte(app.ClientID), woodpeckerClientSecret: oauth.clientSecret},
		map[string]string{oauthApplicationIDAnnotation: strconv.FormatInt(id, 10)})
}

// deleteOAuthByName deletes the admin's OAuth2 applications named name.
func (r *WoodpeckerReconciler) deleteOAuthByName(h *hclient.Client, name string) error {
	for page := 1; ; page++ {
		apps, _, err := h.ListOauth2(listOAuth2Option(page))
		if err != nil {
			return fmt.Errorf("listing OAuth2 applications: %w", err)
		}
		for _, app := range apps {
			if app.Name != name {
				continue
			}
			if resp, err := h.DeleteOauth2(app.ID); err != nil && !isNotFound(resp) {
				return fmt.Errorf("deleting OAuth2 application %d: %w", app.ID, err)
			}
		}
		if len(apps) < giteaPageSize {
			return nil
		}
	}
}

// woodpeckerLabels are the labels of a Woodpecker's objects. They are not
// labels(name), so a Woodpecker named like a Gitea isn't taken for it.
func woodpeckerLabels(name string) map[string]string {
	return map[string]string{
		"app.kubernetes.io/name":       "woodpecker",
		"app.kubernetes.io/instance":   name,
		"app.kubernetes.io/managed-by": "forge-operator",
	}
}

// woodpeckerServerPod renders the server's pod template.
func woodpeckerServerPod(wp *hyperv1.Woodpecker, f *woodpeckerForge, oauth woodpeckerOAuth, agentSecret []byte,
	openShift bool) corev1.PodTemplateSpec {
	image := wp.Spec.Image
	if image == "" {
		image = defaultImage(woodpeckerServerImage)
	}
	file := func(secret, key string) string { return woodpeckerSecretsDir + "/" + secret + "/" + key }
	env := []corev1.EnvVar{
		{Name: "WOODPECKER_HOST", Value: woodpeckerURL(wp)},
		{Name: "WOODPECKER_SERVER_ADDR", Value: fmt.Sprintf(":%d", woodpeckerHTTPPort)},
		{Name: "WOODPECKER_GRPC_ADDR", Value: fmt.Sprintf(":%d", woodpeckerGRPCPort)},
		{Name: "WOODPECKER_OPEN", Value: strconv.FormatBool(wp.Spec.Open)},
		{Name: "WOODPECKER_GITEA", Value: "true"},
		// The server reaches the forge in-cluster; browsers are sent to
		// its public URL to sign in.
		{Name: "WOODPECKER_GITEA_URL", Value: f.h.URL()},
		{Name: "WOODPECKER_EXPERT_FORGE_OAUTH_HOST", Value: "https://" + externalHost(f.git)},
		{Name: "WOODPECKER_GITEA_CLIENT_FILE", Value: file("oauth", woodpeckerClientKey)},
		{Name: "WOODPECKER_GITEA_SECRET_FILE", Value: file("oauth", woodpeckerClientSecret)},
		{Name: "WOODPECKER_AGENT_SECRET_FILE", Value: file("agent", woodpeckerAgentSecretKey)},
		{Name: "WOODPECKER_DATABASE_DRIVER", Value: woodpeckerDriver},
		{Name: "WOODPECKER_DATABASE_DATASOURCE_FILE", Value: file("db", woodpeckerDatasourceKey)},
	}
	if f.org != "" {
		env = append(env, corev1.EnvVar{Name: "WOODPECKER_ORGS", Value: f.org})
	}
	if len(wp.Spec.Admins) > 0 {
		env = append(env, corev1.EnvVar{Name: "WOODPECKER_ADMIN", Value: strings.Join(wp.Spec.Admins, ",")})
	}
	secretVolume := func(name, secret string) corev1.Volume {
		return corev1.Volume{Name: name, VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: secret}}}
	}
	mount := func(name string) corev1.VolumeMount {
		return corev1.VolumeMount{Name: name, MountPath: woodpeckerSecretsDir + "/" + name, ReadOnly: true}
	}
	ping := &corev1.Probe{ProbeHandler: corev1.ProbeHandler{Exec: &corev1.ExecAction{
		Command: []string{"/bin/woodpecker-server", "ping"}}}, PeriodSeconds: 10}
	c := corev1.Container{
		Name:  "server",
		Image: image,
		Env:   env,
		Ports: []corev1.ContainerPort{
			{Name: woodpeckerHTTP, ContainerPort: woodpeckerHTTPPort},
			{Name: "grpc", ContainerPort: woodpeckerGRPCPort},
		},
		VolumeMounts: []corev1.VolumeMount{
			mount("oauth"), mount("agent"), mount("db"),
			{Name: "data", MountPath: "/var/lib/woodpecker"},
		},
		ReadinessProbe: ping,
		LivenessProbe:  ping.DeepCopy(),
	}
	if wp.Spec.Resources != nil {
		c.Resources = *wp.Spec.Resources.DeepCopy()
	}
	pod := corev1.PodSpec{
		Containers: []corev1.Container{c},
		Volumes: []corev1.Volume{
			secretVolume("oauth", wp.Name+"-oauth"),
			secretVolume("agent", wp.Name+"-agent"),
			secretVolume("db", wp.Name+"-db"),
			{Name: "data", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
		},
	}
	applyRestricted(&pod, openShift)
	l := woodpeckerLabels(wp.Name)
	l[roleLabel] = roleWoodpecker
	tmpl := corev1.PodTemplateSpec{
		ObjectMeta: metav1.ObjectMeta{
			Labels: l,
			// The server reads its credentials at start; a new OAuth2
			// client ID or secret, or agent secret, rolls it.
			Annotations: map[string]string{
				"hyperspike.io/oauth-client-hash": oauth.hash(),
				woodpeckerAgentSecretHash:         shortHash(agentSecret),
			},
		},
		Spec: pod,
	}
	if len(f.h.CA) > 0 {
		applyRunnerCA(runnerTarget{
			ca: &corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{
				LocalObjectReference: corev1.LocalObjectReference{Name: wp.Name + "-ca"}}},
			caHash: shortHash(f.h.CA),
		}, &tmpl)
	}
	return tmpl
}

// upsertWoodpeckerServer keeps the agent secret, the forge's CA, and the
// server's Deployment, Service and Ingress.
func (r *WoodpeckerReconciler) upsertWoodpeckerServer(ctx context.Context, wp *hyperv1.Woodpecker,
	f *woodpeckerForge, oauth woodpeckerOAuth) error {
	agent := &corev1.Secret{}
	err := r.Get(ctx, client.ObjectKey{Name: wp.Name + "-agent", Namespace: wp.Namespace}, agent)
	agentSecret := agent.Data[woodpeckerAgentSecretKey]
	if apierrors.IsNotFound(err) || (err == nil && len(agentSecret) == 0) {
		buf := make([]byte, 32)
		if _, err := rand.Read(buf); err != nil {
			return err
		}
		agentSecret = []byte(hex.EncodeToString(buf))
		err = r.upsertWoodpeckerSecret(ctx, wp, wp.Name+"-agent",
			map[string][]byte{woodpeckerAgentSecretKey: agentSecret}, nil)
	}
	if err != nil {
		return fmt.Errorf("agent secret: %w", err)
	}
	wp.Status.AgentSecretName = wp.Name + "-agent"

	if len(f.h.CA) > 0 {
		cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: wp.Name + "-ca", Namespace: wp.Namespace}}
		if _, err := controllerutil.CreateOrUpdate(ctx, r.Client, cm, func() error {
			cm.Labels = woodpeckerLabels(wp.Name)
			cm.Data = map[string]string{runnerCAKey: string(f.h.CA)}
			return controllerutil.SetControllerReference(wp, cm, r.Scheme)
		}); err != nil {
			return fmt.Errorf("CA ConfigMap: %w", err)
		}
	}

	tmpl := woodpeckerServerPod(wp, f, oauth, agentSecret, r.OpenShift)
	if err := setTemplateHash(&tmpl); err != nil {
		return err
	}
	dep := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: wp.Name, Namespace: wp.Namespace}}
	if _, err := controllerutil.CreateOrUpdate(ctx, r.Client, dep, func() error {
		dep.Labels = woodpeckerLabels(wp.Name)
		// One server: Woodpecker keeps agents' connections and its queue
		// in the process.
		dep.Spec.Replicas = new(int32(1))
		dep.Spec.Strategy = appsv1.DeploymentStrategy{Type: appsv1.RecreateDeploymentStrategyType}
		dep.Spec.Selector = &metav1.LabelSelector{MatchLabels: woodpeckerLabels(wp.Name)}
		if templateChanged(&dep.Spec.Template, &tmpl) {
			dep.Spec.Template = tmpl
		}
		return controllerutil.SetControllerReference(wp, dep, r.Scheme)
	}); err != nil {
		return fmt.Errorf("deployment: %w", err)
	}

	svc := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: wp.Name, Namespace: wp.Namespace}}
	if _, err := controllerutil.CreateOrUpdate(ctx, r.Client, svc, func() error {
		svc.Labels = woodpeckerLabels(wp.Name)
		svc.Spec.Selector = woodpeckerLabels(wp.Name)
		svc.Spec.Ports = []corev1.ServicePort{
			{Name: woodpeckerHTTP, Port: 80, TargetPort: intstr.FromString(woodpeckerHTTP), Protocol: corev1.ProtocolTCP},
			{Name: "grpc", Port: woodpeckerGRPCPort, TargetPort: intstr.FromString("grpc"),
				Protocol: corev1.ProtocolTCP, AppProtocol: new("grpc")},
		}
		return controllerutil.SetControllerReference(wp, svc, r.Scheme)
	}); err != nil {
		return fmt.Errorf("service: %w", err)
	}
	wp.Status.GRPCAddress = fmt.Sprintf("%s.%s.svc:%d", wp.Name, wp.Namespace, woodpeckerGRPCPort)

	if err := r.upsertWoodpeckerIngress(ctx, wp, f.git); err != nil {
		return err
	}
	return r.upsertWoodpeckerGRPC(ctx, wp, f.git)
}

func woodpeckerIngressCertName(wp *hyperv1.Woodpecker) string {
	return wp.Name + "-ingress-tls"
}

// woodpeckerIngress renders the Ingress for spec.ingress.
func woodpeckerIngress(wp *hyperv1.Woodpecker) (*netv1.Ingress, error) {
	u, err := url.Parse(woodpeckerURL(wp))
	if err != nil {
		return nil, err
	}
	className := wp.Spec.Ingress.ClassName
	if className == "" {
		className = defaultIngressClass
	}
	prefix := netv1.PathTypePrefix
	ing := &netv1.Ingress{
		ObjectMeta: metav1.ObjectMeta{
			Name:        wp.Name,
			Namespace:   wp.Namespace,
			Labels:      woodpeckerLabels(wp.Name),
			Annotations: maps.Clone(wp.Spec.Ingress.Annotations),
		},
		Spec: netv1.IngressSpec{
			IngressClassName: new(className),
			Rules: []netv1.IngressRule{{
				Host: u.Hostname(),
				IngressRuleValue: netv1.IngressRuleValue{HTTP: &netv1.HTTPIngressRuleValue{
					Paths: []netv1.HTTPIngressPath{{
						Path:     "/",
						PathType: &prefix,
						Backend: netv1.IngressBackend{Service: &netv1.IngressServiceBackend{
							Name: wp.Name, Port: netv1.ServiceBackendPort{Name: woodpeckerHTTP},
						}},
					}},
				}},
			}},
		},
	}
	if u.Scheme == "https" {
		ing.Spec.TLS = []netv1.IngressTLS{{Hosts: []string{u.Hostname()}, SecretName: woodpeckerIngressCertName(wp)}}
	}
	return ing, nil
}

// upsertWoodpeckerIngress keeps the Ingress and its Certificate, or deletes
// the ones the operator made when the spec drops them.
func (r *WoodpeckerReconciler) upsertWoodpeckerIngress(ctx context.Context, wp *hyperv1.Woodpecker, git *hyperv1.Forge) error {
	cert := &certv1.Certificate{ObjectMeta: metav1.ObjectMeta{Name: woodpeckerIngressCertName(wp), Namespace: wp.Namespace}}
	ing := &netv1.Ingress{ObjectMeta: metav1.ObjectMeta{Name: wp.Name, Namespace: wp.Namespace}}
	if wp.Spec.Ingress == nil {
		return r.deleteOwned(ctx, wp, ing, cert)
	}
	desired, err := woodpeckerIngress(wp)
	if err != nil {
		return err
	}
	if _, err := controllerutil.CreateOrUpdate(ctx, r.Client, ing, func() error {
		ing.Labels = desired.Labels
		if ing.Annotations == nil {
			ing.Annotations = map[string]string{}
		}
		maps.Copy(ing.Annotations, desired.Annotations)
		ing.Spec = desired.Spec
		return controllerutil.SetControllerReference(wp, ing, r.Scheme)
	}); err != nil {
		return fmt.Errorf("ingress: %w", err)
	}
	if c := wp.Spec.Ingress.Certificate; c != nil && desired.Spec.TLS != nil {
		spec := publicCertificateSpec(git, c, desired.Spec.Rules[0].Host, woodpeckerIngressCertName(wp))
		_, err := controllerutil.CreateOrUpdate(ctx, r.Client, cert, func() error {
			cert.Labels = woodpeckerLabels(wp.Name)
			cert.Spec = spec
			return controllerutil.SetControllerReference(wp, cert, r.Scheme)
		})
		if meta.IsNoMatchError(err) {
			r.Recorder.Eventf(wp, nil, corev1.EventTypeWarning, "CertManagerMissing", "Reconcile",
				"spec.ingress.certificate is set but cert-manager's Certificate CRD is not installed")
			return nil
		}
		return err
	}
	return r.deleteOwned(ctx, wp, cert)
}

// deleteOwned deletes the objects the Woodpecker controls; others, and
// kinds the cluster doesn't serve, are left alone.
func (r *WoodpeckerReconciler) deleteOwned(ctx context.Context, wp *hyperv1.Woodpecker, objs ...client.Object) error {
	for _, obj := range objs {
		err := r.Get(ctx, client.ObjectKeyFromObject(obj), obj)
		if apierrors.IsNotFound(err) || meta.IsNoMatchError(err) {
			continue
		}
		if err != nil {
			return err
		}
		if metav1.IsControlledBy(obj, wp) {
			if err := client.IgnoreNotFound(r.Delete(ctx, obj)); err != nil {
				return err
			}
		}
	}
	return nil
}

// finalizeWoodpecker removes what the Woodpecker made outside its owned
// objects: the forge's OAuth2 application, and the database, role and role
// Secret in the Gitea's namespace, whose reclaim policy drops them from
// Postgres. A forge that can't be reached gets a Warning event naming the
// application to delete, and the Woodpecker is released anyway.
func (r *WoodpeckerReconciler) finalizeWoodpecker(ctx context.Context, wp *hyperv1.Woodpecker) error {
	if !controllerutil.ContainsFinalizer(wp, woodpeckerFinalizer) {
		return nil
	}
	if id := wp.Status.OAuthApplicationID; id != 0 {
		var h *hclient.Client
		if f, _, err := r.resolveForge(ctx, wp); err == nil && f != nil {
			h = f.h
		}
		if h == nil {
			r.Recorder.Eventf(wp, nil, corev1.EventTypeWarning, "OAuthApplicationNotRemoved", "Delete",
				"can't reach the forge; delete the OAuth2 application %s from its admin's settings", woodpeckerOAuthName(wp))
		} else if resp, err := h.DeleteOauth2(id); err != nil && !isNotFound(resp) {
			return fmt.Errorf("deleting OAuth2 application %d: %w", id, err)
		}
	}
	sel := client.MatchingLabels{woodpeckerOwnerLabel: woodpeckerOwner(wp)}
	for _, list := range []client.ObjectList{&cnpgv1.DatabaseList{}, &cnpgv1.DatabaseRoleList{}, &corev1.SecretList{}} {
		if err := r.List(ctx, list, sel); err != nil {
			if meta.IsNoMatchError(err) {
				continue
			}
			return err
		}
		if err := meta.EachListItem(list, func(o runtime.Object) error {
			obj, ok := o.(client.Object)
			if !ok {
				return nil
			}
			return client.IgnoreNotFound(r.Delete(ctx, obj))
		}); err != nil {
			return err
		}
	}
	controllerutil.RemoveFinalizer(wp, woodpeckerFinalizer)
	return r.Update(ctx, wp)
}

// SetupWithManager sets up the controller with the Manager.
func (r *WoodpeckerReconciler) SetupWithManager(mgr ctrl.Manager) error {
	b := ctrl.NewControllerManagedBy(mgr).
		For(&hyperv1.Woodpecker{}).
		Owns(&appsv1.Deployment{}).
		Owns(&corev1.Service{}).
		Owns(&corev1.Secret{}).
		Owns(&corev1.ConfigMap{}).
		Owns(&netv1.Ingress{}).
		Watches(&hyperv1.Forge{}, woodpeckersOnGitea(mgr.GetClient()), readinessChanged).
		Watches(&hyperv1.Org{}, woodpeckersForOrg(mgr.GetClient()), readinessChanged)
	mapper := mgr.GetRESTMapper()
	// The gRPC route and certificate are watched when their CRDs were
	// there at start, so GRPCReady follows the Gateways and cert-manager.
	if kindServed(mapper, gatewayV1.WithKind("GRPCRoute")) {
		b = b.Owns(&gwv1.GRPCRoute{})
	}
	if kindServed(mapper, certManagerV1.WithKind("Certificate")) {
		b = b.Owns(&certv1.Certificate{})
	}
	if kindServed(mapper, cnpgDatabaseGVK) && kindServed(mapper, cnpgDatabaseRoleGVK) {
		r.watchesDatabases = true
		b = b.Watches(&cnpgv1.Database{}, woodpeckerForDatabaseObject()).
			Watches(&cnpgv1.DatabaseRole{}, woodpeckerForDatabaseObject())
	}
	return b.Complete(r)
}
