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
	"context"
	"encoding/json"
	stderrors "errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	hyperspikeClient "hyperspike.io/gitea-operator/internal/client"
	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"

	hyperv1 "hyperspike.io/gitea-operator/api/v1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// RunnerReconciler reconciles a Runner object
type RunnerReconciler struct {
	client.Client
	Recorder events.EventRecorder
	Scheme   *runtime.Scheme
}

// +kubebuilder:rbac:groups=hyperspike.io,resources=runners,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=hyperspike.io,resources=runners/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=hyperspike.io,resources=runners/finalizers,verbs=update
// +kubebuilder:rbac:groups="",resources=configmaps,verbs=get;list;watch;create;update;delete

// Reconcile registers a Runner with its Org: it fetches a registration
// token once, and keeps the runner's ServiceAccount, token Secret,
// config.yaml ConfigMap and StatefulSet in line with the spec. The objects are owned, so a change to
// or deletion of one is put back. The status is built in memory and written
// once, at the end.
func (r *RunnerReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	runner := &hyperv1.Runner{}
	if err := r.Get(ctx, req.NamespacedName, runner); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if runner.GetDeletionTimestamp() != nil {
		// Everything the runner made in the cluster is owned, and goes with
		// it; its registrations in the org are removed first.
		return ctrl.Result{}, r.finalizeRunner(ctx, runner)
	}
	if controllerutil.AddFinalizer(runner, runnerFinalizer) {
		if err := r.Update(ctx, runner); err != nil {
			return ctrl.Result{}, err
		}
	}
	before := runner.DeepCopy()
	res, err := r.reconcileRunner(ctx, runner)
	changed := !equality.Semantic.DeepEqual(before.Status, runner.Status)
	return finishStatus(ctx, r.Client, runner, before, changed, res, err)
}

func (r *RunnerReconciler) reconcileRunner(ctx context.Context, runner *hyperv1.Runner) (ctrl.Result, error) {
	h, git, org, err := hyperspikeClient.BuildFromOrg(ctx, r.Client, runner.Spec.Org, runner.Namespace)
	if err != nil {
		// The Org and its Gitea are watched; their creation requeues the
		// Runner. Another NotFound, such as the Gitea's admin Secret, isn't,
		// so it is returned and retried.
		switch {
		case errors.IsNotFound(err) && org == nil:
			markCondition(runner, &runner.Status.Conditions, conditionReady, metav1.ConditionFalse, "OrgNotFound", err.Error())
			return ctrl.Result{}, nil
		case errors.IsNotFound(err) && giteaGone(ctx, r.Client, org.Spec.Instance, org.Namespace):
			markCondition(runner, &runner.Status.Conditions, conditionReady, metav1.ConditionFalse, reasonGiteaNotFound, err.Error())
			return ctrl.Result{}, nil
		}
		markReadyCondition(runner, &runner.Status.Conditions, err, "", "", "")
		return ctrl.Result{}, err
	}
	if h == nil || git == nil {
		markCondition(runner, &runner.Status.Conditions, conditionReady, metav1.ConditionFalse, reasonGiteaNotReady,
			fmt.Sprintf("waiting for the gitea instance of org %q to be ready", runner.Spec.Org.Name))
		return waitForGitea(ctx, r.Client, instanceKey(org.Spec.Instance, org.Namespace)), nil
	}
	runner.Status.TLS = git.Spec.TLS
	err = r.upsertRunner(ctx, runner, h, git, org)
	if err == nil {
		runner.Status.Provisioned = true
	}
	markReadyCondition(runner, &runner.Status.Conditions, err, metav1.ConditionTrue, reasonSynced,
		"the runner is registered with its org and its StatefulSet is in place")
	return ctrl.Result{}, err
}

// upsertRunner creates or updates the runner's objects.
func (r *RunnerReconciler) upsertRunner(ctx context.Context, runner *hyperv1.Runner,
	h *hyperspikeClient.Client, git *hyperv1.Gitea, org *hyperv1.Org) error {
	if err := r.upsertRunnerSA(ctx, runner); err != nil {
		return fmt.Errorf("service account: %w", err)
	}
	if err := r.upsertRunnerSecret(ctx, runner, h, org); err != nil {
		return fmt.Errorf("registration token: %w", err)
	}
	if err := r.upsertRunnerSubID(ctx, runner); err != nil {
		return fmt.Errorf("subordinate ID ConfigMap: %w", err)
	}
	if err := r.upsertRunnerConfig(ctx, runner); err != nil {
		return fmt.Errorf("config ConfigMap: %w", err)
	}
	if err := r.upsertRunnerSts(ctx, runner, hyperspikeClient.ServiceURL(git), git.Name); err != nil {
		return fmt.Errorf("statefulset: %w", err)
	}
	if err := r.pruneRunnerConfig(ctx, runner); err != nil {
		return fmt.Errorf("config ConfigMap: %w", err)
	}
	// Replicas scaled away leave offline registrations behind. Removing
	// them is housekeeping, so a forge without the API doesn't fail the
	// reconcile.
	if n, err := pruneRunners(h, org, runner, int(runnerReplicas(runner)), true); err != nil {
		if !stderrors.Is(err, errRunnerAPIUnsupported) {
			log.FromContext(ctx).Error(err, "removing runners scaled away")
		}
	} else if n > 0 {
		r.Recorder.Eventf(runner, nil, corev1.EventTypeNormal, "RunnersRemoved", "Scale",
			"removed %d offline runners scaled away from org %s", n, org.GiteaName())
	}
	return nil
}

// registrationToken asks the org's forge for a runner registration token.
func registrationToken(ctx context.Context, h *hyperspikeClient.Client, org *hyperv1.Org) (string, error) {
	logger := log.FromContext(ctx)
	url := hyperspikeClient.ServiceURL(h.Instance) + "/api/v1/orgs/" + org.GiteaName() + "/actions/runners/registration-token"
	resp, err := requestRegistrationToken(h, url)
	if err != nil {
		return "", fmt.Errorf("requesting a registration token from %s: %w", url, err)
	}
	defer func() {
		if err := resp.Body.Close(); err != nil {
			logger.Info("failed to close token body")
		}
	}()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", fmt.Errorf("reading the registration token from %s: %w", url, err)
	}
	// An error response, such as Actions being disabled on the instance,
	// has no token; returning it says why.
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("getting a runner registration token from %s: %s: %s",
			url, resp.Status, strings.TrimSpace(string(body)))
	}
	var tresp tokenRunner
	if err := json.Unmarshal(body, &tresp); err != nil {
		return "", fmt.Errorf("decoding the registration token from %s: %w", url, err)
	}
	if tresp.Token == "" {
		return "", fmt.Errorf("the forge at %s returned no registration token", url)
	}
	return tresp.Token, nil
}

// requestRegistrationToken asks the forge for a runner registration token.
// Gitea creates one with POST, and its GET, deprecated, no longer works in
// 1.26: the path matches the runner-by-ID route and answers 404. Forgejo
// serves GET. So POST is tried first, and GET when the forge doesn't route
// the POST.
func requestRegistrationToken(h *hyperspikeClient.Client, url string) (*http.Response, error) {
	resp, err := h.Post(url, "application/json", nil)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusNotFound && resp.StatusCode != http.StatusMethodNotAllowed {
		return resp, nil
	}
	_ = resp.Body.Close()
	return h.GetJSON(url)
}

type tokenRunner struct {
	Token string `json:"token"`
}

func (r *RunnerReconciler) upsertRunnerSA(ctx context.Context, runner *hyperv1.Runner) error {
	logger := log.FromContext(ctx)
	sa := &corev1.ServiceAccount{
		ObjectMeta: metav1.ObjectMeta{
			Name:      runner.Name,
			Namespace: runner.Namespace,
			Labels:    labels(runner.Name),
		},
	}
	if err := controllerutil.SetControllerReference(runner, sa, r.Scheme); err != nil {
		return err
	}
	err := r.Get(ctx, types.NamespacedName{Name: runner.Name, Namespace: runner.Namespace}, &corev1.ServiceAccount{})
	if !errors.IsNotFound(err) {
		return err
	}
	if err := r.Create(ctx, sa); err != nil {
		logger.Error(err, "failed to create serviceaccount")
		return err
	}
	r.Recorder.Eventf(runner, nil, corev1.EventTypeNormal, "Created",
		"ServiceAccountCreated", "ServiceAccount %s is created", runner.Name)
	return nil
}

// upsertRunnerSecret creates the Secret holding the runner's registration
// token. The token is only used to register, after which the runner keeps
// its credentials on its volume, so one is requested only when the Secret
// doesn't exist.
func (r *RunnerReconciler) upsertRunnerSecret(ctx context.Context, runner *hyperv1.Runner,
	h *hyperspikeClient.Client, org *hyperv1.Org) error {
	existing := &corev1.Secret{}
	err := r.Get(ctx, types.NamespacedName{Name: runner.Name, Namespace: runner.Namespace}, existing)
	if err == nil {
		return nil
	}
	if !errors.IsNotFound(err) {
		return err
	}
	token, err := registrationToken(ctx, h, org)
	if err != nil {
		return err
	}
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      runner.Name,
			Namespace: runner.Namespace,
			Labels:    labels(runner.Name),
		},
		Data: map[string][]byte{"token": []byte(token)},
		Type: corev1.SecretTypeOpaque,
	}
	if err := controllerutil.SetControllerReference(runner, secret, r.Scheme); err != nil {
		return err
	}
	if err := r.Create(ctx, secret); err != nil {
		return err
	}
	r.Recorder.Eventf(runner, nil, corev1.EventTypeNormal, "Created",
		"SecretCreated", "Secret %s is created", runner.Name)
	return nil
}

const (
	actRunnerImage         = "gitea/act_runner:0.6.1"
	actRunnerRootlessImage = "gitea/act_runner:0.6.1-dind-rootless"
	dindImage              = "docker:28.5.2-dind"
)

// rootlessRunnerScript starts the rootless runner image. Rootless Docker
// runs in its own network namespace, so job containers don't see the pod's
// resolver; hand the pod's DNS settings to the daemon so jobs can resolve
// in-cluster names such as the Gitea Service.
const rootlessRunnerScript = `set -eu
list() { awk -v key="$1" '$1 == key { for (i = 2; i <= NF; i++) { printf "%s\"%s\"", sep, $i; sep = "," } }' /etc/resolv.conf; }
mkdir -p "$HOME/.config/docker"
printf '{"dns":[%s],"dns-search":[%s],"dns-opts":[%s]}\n' "$(list nameserver)" "$(list search)" "$(list options)" > "$HOME/.config/docker/daemon.json"
exec s6-svscan /etc/s6`

// subIDRange is the subordinate ID range rootless Docker maps a job's
// users into. A pod with its own user namespace only has IDs 0-65535, so the
// image's default range (100000+) doesn't exist there; use the IDs above the
// runner's own UID instead.
const subIDRange = "rootless:1001:64535\n"

func runnerSubIDName(runner *hyperv1.Runner) string {
	return runner.Name + "-subid"
}

// runnerStatefulSet renders the runner StatefulSet.
func runnerStatefulSet(runner *hyperv1.Runner, instanceUrl, instanceName string) *appsv1.StatefulSet {
	disk := runnerSize(runner)
	common := []corev1.EnvVar{
		{
			Name:  "GITEA_INSTANCE_URL",
			Value: instanceUrl,
		},
		{
			Name: "GITEA_RUNNER_REGISTRATION_TOKEN",
			ValueFrom: &corev1.EnvVarSource{
				SecretKeyRef: &corev1.SecretKeySelector{
					LocalObjectReference: corev1.LocalObjectReference{
						Name: runner.Name,
					},
					Key: "token",
				},
			},
		},
	}

	var pod corev1.PodSpec
	if runner.Spec.Rootless {
		pod = rootlessRunnerPod(runner, common)
	} else {
		pod = dindRunnerPod(common)
	}
	pod.ServiceAccountName = runner.Name
	applyRunnerResources(runner, &pod)

	if runner.Status.TLS {
		pod.Volumes = append(pod.Volumes, corev1.Volume{
			Name: "ca-certs",
			VolumeSource: corev1.VolumeSource{
				Secret: &corev1.SecretVolumeSource{
					SecretName: instanceName + "-tls",
					Items: []corev1.KeyToPath{
						{
							Key:  "ca.crt",
							Path: "ca-certificates.crt",
						},
					},
				},
			},
		})
		pod.Containers[0].VolumeMounts = append(pod.Containers[0].VolumeMounts, corev1.VolumeMount{
			Name:      "ca-certs",
			MountPath: "/etc/ssl/certs/ca-certificates.crt",
			SubPath:   "ca-certificates.crt",
		})
	}

	return &appsv1.StatefulSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:      runner.Name,
			Namespace: runner.Namespace,
			Labels:    labels(runner.Name),
		},
		Spec: appsv1.StatefulSetSpec{
			Replicas: new(runnerReplicas(runner)),
			Selector: &metav1.LabelSelector{
				MatchLabels: labels(runner.Name),
			},
			PersistentVolumeClaimRetentionPolicy: runnerVolumeRetention(),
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
					// The role label tells runner pods apart from Gitea pods, which
					// share the app.kubernetes.io labels; Gitea's NetworkPolicy
					// admits it. It isn't in the selector, which is immutable.
					Labels: runnerPodLabels(runner),
				},
				Spec: pod,
			},
		},
	}
}

// dindRunnerPod runs act_runner against a root Docker daemon in a privileged
// sidecar.
func dindRunnerPod(common []corev1.EnvVar) corev1.PodSpec {
	return corev1.PodSpec{
		Volumes: []corev1.Volume{
			{
				Name: "docker-certs",
				VolumeSource: corev1.VolumeSource{
					EmptyDir: &corev1.EmptyDirVolumeSource{},
				},
			},
		},
		Containers: []corev1.Container{
			{
				Name:  "runner",
				Image: actRunnerImage,
				Command: []string{
					"sh",
					"-c",
					"while ! nc -z localhost 2376 </dev/null; do echo 'waiting for docker daemon...'; sleep 5; done; /sbin/tini -- /opt/act/run.sh",
				},
				Env: append([]corev1.EnvVar{
					{
						Name:  "DOCKER_HOST",
						Value: "tcp://localhost:2376",
					},
					{
						Name:  "DOCKER_CERT_PATH",
						Value: "/certs/client",
					},
					{
						Name:  "DOCKER_TLS_VERIFY",
						Value: "1",
					},
				}, common...),
				VolumeMounts: []corev1.VolumeMount{
					{
						Name:      "docker-certs",
						MountPath: "/certs",
					},
					{
						Name:      dataVolume,
						MountPath: "/data",
					},
				},
			},
			{
				Name:  "daemon",
				Image: dindImage,
				SecurityContext: &corev1.SecurityContext{
					Privileged: new(true),
				},
				Env: []corev1.EnvVar{
					{
						Name:  "DOCKER_TLS_CERTDIR",
						Value: "/certs",
					},
				},
				VolumeMounts: []corev1.VolumeMount{
					{
						Name:      "docker-certs",
						MountPath: "/certs",
					},
				},
			},
		},
	}
}

// rootlessRunnerPod runs act_runner and a rootless Docker daemon together in
// one container as UID 1000. Without user namespaces the container is still
// privileged, as upstream documents; with them it isn't.
func rootlessRunnerPod(runner *hyperv1.Runner, common []corev1.EnvVar) corev1.PodSpec {
	pod := corev1.PodSpec{
		SecurityContext: &corev1.PodSecurityContext{
			RunAsUser:    nonRootID(),
			RunAsGroup:   nonRootID(),
			FSGroup:      nonRootID(),
			RunAsNonRoot: new(true),
		},
		Volumes: []corev1.Volume{
			{
				// dockerd creates and chmods its own data dir under here,
				// which it can't do to a volume's root.
				Name: "docker-data",
				VolumeSource: corev1.VolumeSource{
					EmptyDir: &corev1.EmptyDirVolumeSource{},
				},
			},
		},
		Containers: []corev1.Container{
			{
				Name:    "runner",
				Image:   actRunnerRootlessImage,
				Command: []string{"bash", "-c", rootlessRunnerScript},
				Env:     common,
				SecurityContext: &corev1.SecurityContext{
					Privileged: new(true),
				},
				VolumeMounts: []corev1.VolumeMount{
					{
						Name:      dataVolume,
						MountPath: "/data",
					},
					{
						Name:      "docker-data",
						MountPath: "/home/rootless/.local/share",
					},
				},
			},
		},
	}
	if !runner.Spec.UserNamespaces {
		return pod
	}

	// Without privileged, rootless Docker needs: seccomp and AppArmor that
	// allow it to create user namespaces, an unmasked /proc to mount in job
	// containers (only allowed with hostUsers: false), SETUID and SETGID for
	// newuidmap/newgidmap, which get them through file capabilities, and a
	// tun device for its network namespace.
	pod.HostUsers = new(false)
	charDevice := corev1.HostPathCharDev
	pod.Volumes = append(pod.Volumes,
		corev1.Volume{
			Name: "tun",
			VolumeSource: corev1.VolumeSource{
				HostPath: &corev1.HostPathVolumeSource{Path: "/dev/net/tun", Type: &charDevice},
			},
		},
		corev1.Volume{
			Name: "subid",
			VolumeSource: corev1.VolumeSource{
				ConfigMap: &corev1.ConfigMapVolumeSource{
					LocalObjectReference: corev1.LocalObjectReference{Name: runnerSubIDName(runner)},
				},
			},
		},
	)
	c := &pod.Containers[0]
	unmasked := corev1.UnmaskedProcMount
	c.SecurityContext = &corev1.SecurityContext{
		AllowPrivilegeEscalation: new(true),
		ProcMount:                &unmasked,
		SeccompProfile:           &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeUnconfined},
		AppArmorProfile:          &corev1.AppArmorProfile{Type: corev1.AppArmorProfileTypeUnconfined},
		Capabilities: &corev1.Capabilities{
			Drop: []corev1.Capability{dropAll},
			Add:  []corev1.Capability{"SETUID", "SETGID"},
		},
	}
	c.VolumeMounts = append(c.VolumeMounts,
		corev1.VolumeMount{Name: "tun", MountPath: "/dev/net/tun"},
		corev1.VolumeMount{Name: "subid", MountPath: "/etc/subuid", SubPath: "subuid"},
		corev1.VolumeMount{Name: "subid", MountPath: "/etc/subgid", SubPath: "subgid"},
	)
	return pod
}

// upsertRunnerSubID manages the ConfigMap with the subordinate ID ranges a
// rootless runner in its own user namespace needs, and removes it otherwise.
func (r *RunnerReconciler) upsertRunnerSubID(ctx context.Context, runner *hyperv1.Runner) error {
	cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: runnerSubIDName(runner), Namespace: runner.Namespace}}
	if !runner.Spec.UserNamespaces {
		if err := r.Get(ctx, client.ObjectKeyFromObject(cm), cm); err != nil {
			return client.IgnoreNotFound(err)
		}
		if !metav1.IsControlledBy(cm, runner) {
			return nil
		}
		return client.IgnoreNotFound(r.Delete(ctx, cm))
	}
	_, err := controllerutil.CreateOrUpdate(ctx, r.Client, cm, func() error {
		cm.Labels = labels(runner.Name)
		cm.Data = map[string]string{"subuid": subIDRange, "subgid": subIDRange}
		return controllerutil.SetControllerReference(runner, cm, r.Scheme)
	})
	return err
}

func (r *RunnerReconciler) upsertRunnerSts(ctx context.Context, runner *hyperv1.Runner, instanceUrl, instanceName string) error {
	logger := log.FromContext(ctx)

	sts := runnerStatefulSet(runner, instanceUrl, instanceName)
	if err := applyRunnerConfig(runner, &sts.Spec.Template); err != nil {
		return err
	}
	if err := setTemplateHash(&sts.Spec.Template); err != nil {
		return err
	}
	if err := controllerutil.SetControllerReference(runner, sts, r.Scheme); err != nil {
		return err
	}
	existing := &appsv1.StatefulSet{}
	err := r.Get(ctx, types.NamespacedName{Name: runner.Name, Namespace: runner.Namespace}, existing)
	if errors.IsNotFound(err) {
		r.Recorder.Eventf(runner, nil, corev1.EventTypeNormal, "Created",
			"StatefulSetCreated", "StatefulSet %s is created", runner.Name)
		if err := r.Create(ctx, sts); err != nil {
			logger.Error(err, "failed to create statefulset")
			return err
		}
		return nil
	}
	if err != nil {
		return err
	}
	// Grow each replica's volume; the claim template only applies to new ones.
	size := runnerSize(runner)
	for i := range int(runnerReplicas(runner)) {
		key := types.NamespacedName{Name: statefulSetPVC(dataVolume, runner.Name, i), Namespace: runner.Namespace}
		if err := growPVC(ctx, r.Client, r.Recorder, runner, key, size); err != nil {
			return err
		}
	}

	replicasChanged := existing.Spec.Replicas == nil || *existing.Spec.Replicas != *sts.Spec.Replicas
	templateDiffers := templateChanged(&existing.Spec.Template, &sts.Spec.Template)
	retentionChanged := !equality.Semantic.DeepEqual(existing.Spec.PersistentVolumeClaimRetentionPolicy,
		sts.Spec.PersistentVolumeClaimRetentionPolicy)
	if !replicasChanged && !templateDiffers && !retentionChanged {
		return nil
	}
	existing.Spec.PersistentVolumeClaimRetentionPolicy = sts.Spec.PersistentVolumeClaimRetentionPolicy
	existing.Spec.Replicas = sts.Spec.Replicas
	existing.Spec.Template = sts.Spec.Template
	if err := r.Update(ctx, existing); err != nil {
		logger.Error(err, "failed to update statefulset")
		return err
	}
	r.Recorder.Eventf(runner, existing, corev1.EventTypeNormal, "Updated",
		"StatefulSetUpdated", "StatefulSet %s updated (replicas %d, template changed: %t)",
		runner.Name, *sts.Spec.Replicas, templateDiffers)
	return nil
}

// SetupWithManager sets up the controller with the Manager.
func (r *RunnerReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&hyperv1.Runner{}).
		Owns(&appsv1.StatefulSet{}).
		Owns(&corev1.ServiceAccount{}).
		Owns(&corev1.Secret{}).
		Owns(&corev1.ConfigMap{}).
		Watches(&hyperv1.Org{}, runnersForOrg(mgr.GetClient()), readinessChanged).
		Watches(&hyperv1.Gitea{}, runnersOnGitea(mgr.GetClient()), readinessChanged).
		Complete(r)
}

// runnerPodLabels labels runner pods: the selector labels plus their role.
func runnerPodLabels(runner *hyperv1.Runner) map[string]string {
	l := labels(runner.Name)
	l[roleLabel] = roleRunner
	return l
}

// runnerReplicas is spec.replicas, or the CRD default of 1 when a client
// sent the Runner without it.
func runnerReplicas(runner *hyperv1.Runner) int32 {
	if runner.Spec.Replicas == nil {
		return 1
	}
	return *runner.Spec.Replicas
}
