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
	"crypto/sha256"
	"encoding/hex"
	"fmt"

	g "code.gitea.io/sdk/gitea"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	hyperv1 "hyperspike.io/forge-operator/api/v1"
	hyperspikeClient "hyperspike.io/forge-operator/internal/client"
)

const (
	// runnerCAKey is the file the runners' extra CA certificates are
	// mounted as, under runnerCADir.
	runnerCAKey = "ca.crt"
	runnerCADir = "/etc/runner-ca"
	runnerCAVol = "ca-certs"
	// runnerCAHash on the pod template rolls the runners when their CA
	// changes: gitea-runner reads its trust store once, at start.
	runnerCAHash = "hyperspike.io/runner-ca-hash"
	// runnerScopeAnnotation on the token Secret records where its token
	// registers runners, so a change of org or instance mints a new one.
	runnerScopeAnnotation = "hyperspike.io/runner-scope"
	// runnerTokenKey is the key of the token Secret holding the token.
	runnerTokenKey = "token"
	// offlineStatus is the status the forge lists a disconnected runner
	// with.
	offlineStatus = "offline"
)

// runnerInstance returns spec.instance when it names a Gitea or has a
// connection. Runners written before instance was read may carry an empty
// one.
func runnerInstance(runner *hyperv1.Runner) *hyperv1.InstanceType {
	if i := runner.Spec.Instance; i != nil && (i.Name != "" || i.Connection != nil) {
		return i
	}
	return nil
}

// runnerCAName is the ConfigMap holding the CA of a managed Gitea that
// serves TLS, copied into the Runner's namespace.
func runnerCAName(runner *hyperv1.Runner) string {
	return runner.Name + "-ca"
}

// runnerScope is where a managed forge registers a Runner's runners: an org,
// or, with org empty, the whole instance.
type runnerScope struct {
	org string
}

func (s runnerScope) String() string {
	if s.org == "" {
		return "the instance"
	}
	return "org " + s.org
}

// key identifies the scope on the forge at url, for runnerScopeAnnotation.
func (s runnerScope) key(url string) string {
	k := url
	if s.org == "" {
		return k + ":instance"
	}
	return k + ":org/" + s.org
}

func (s runnerScope) list(h *hyperspikeClient.Client, page int) (*g.ActionRunnersResponse, *g.Response, error) {
	opt := g.ListActionRunnersOptions{ListOptions: g.ListOptions{Page: page, PageSize: giteaPageSize}}
	if s.org == "" {
		return h.ListAdminActionRunners(opt)
	}
	return h.ListOrgActionRunners(s.org, opt)
}

func (s runnerScope) delete(h *hyperspikeClient.Client, id int64) (*g.Response, error) {
	if s.org == "" {
		return h.DeleteAdminActionRunner(id)
	}
	return h.DeleteOrgActionRunner(s.org, id)
}

// tokenPaths are the API paths that create a registration token (POST) and,
// on forges that don't route that, return one (GET).
func (s runnerScope) tokenPaths() (post, get string) {
	if s.org == "" {
		return "/api/v1/admin/actions/runners/registration-token", "/api/v1/admin/runners/registration-token"
	}
	p := "/api/v1/orgs/" + s.org + "/actions/runners/registration-token"
	return p, p
}

// managedRunner is a Runner's forge when the operator talks to its API:
// its client and where the runners register.
type managedRunner struct {
	h     *hyperspikeClient.Client
	scope runnerScope
}

// resolveManagedRunner builds the client for a Runner's org or instance. A
// nil managedRunner with a nil error means the Runner waits, with res and
// its Ready condition saying why.
func (r *RunnerReconciler) resolveManagedRunner(ctx context.Context, runner *hyperv1.Runner) (*managedRunner, ctrl.Result, error) {
	if instance := runnerInstance(runner); instance != nil {
		h, _, err := hyperspikeClient.Build(ctx, r.Client, instance, runner.Namespace)
		switch {
		case errors.IsNotFound(err) && giteaGone(ctx, r.Client, *instance, runner.Namespace):
			markCondition(runner, &runner.Status.Conditions, conditionReady, metav1.ConditionFalse, reasonGiteaNotFound, err.Error())
			return nil, ctrl.Result{}, nil
		case err != nil:
			return nil, ctrl.Result{}, err
		case h == nil:
			markCondition(runner, &runner.Status.Conditions, conditionReady, metav1.ConditionFalse, reasonGiteaNotReady,
				fmt.Sprintf("waiting for gitea instance %q to be ready", instance.Name))
			return nil, waitForGitea(ctx, r.Client, instanceKey(*instance, runner.Namespace)), nil
		}
		return &managedRunner{h: h}, ctrl.Result{}, nil
	}

	h, _, org, err := hyperspikeClient.BuildFromOrg(ctx, r.Client, runner.Spec.Org, runner.Namespace)
	if err != nil {
		// The Org and its Gitea are watched; their creation requeues the
		// Runner. Another NotFound, such as the Gitea's admin Secret, isn't,
		// so it is returned and retried.
		switch {
		case errors.IsNotFound(err) && org == nil:
			markCondition(runner, &runner.Status.Conditions, conditionReady, metav1.ConditionFalse, "OrgNotFound", err.Error())
			return nil, ctrl.Result{}, nil
		case errors.IsNotFound(err) && giteaGone(ctx, r.Client, org.Spec.Instance, org.Namespace):
			markCondition(runner, &runner.Status.Conditions, conditionReady, metav1.ConditionFalse, reasonGiteaNotFound, err.Error())
			return nil, ctrl.Result{}, nil
		}
		return nil, ctrl.Result{}, err
	}
	if h == nil {
		markCondition(runner, &runner.Status.Conditions, conditionReady, metav1.ConditionFalse, reasonGiteaNotReady,
			fmt.Sprintf("waiting for the gitea instance of org %q to be ready", runner.Spec.Org.Name))
		return nil, waitForGitea(ctx, r.Client, instanceKey(org.Spec.Instance, org.Namespace)), nil
	}
	return &managedRunner{h: h, scope: runnerScope{org: org.GiteaName()}}, ctrl.Result{}, nil
}

// runnerTarget is what the runner pods need to register: the forge's URL,
// the key holding the registration token, and the CA certificates to trust
// on top of the public ones, if any.
type runnerTarget struct {
	url   string
	token corev1.SecretKeySelector
	// ca is the volume holding runnerCAKey, nil when the forge's
	// certificate needs no extra CA.
	ca     *corev1.VolumeSource
	caHash string
}

// managedTarget is the target of a forge the operator talks to: the URL
// the operator reaches it at (a managed Gitea's in-cluster Service), the
// token Secret the operator keeps, and the forge's private CA, if it has
// one, copied into the Runner's namespace, since the certificate's Secret
// may be in another.
func managedTarget(runner *hyperv1.Runner, m *managedRunner) runnerTarget {
	t := runnerTarget{
		url: m.h.URL(),
		token: corev1.SecretKeySelector{
			LocalObjectReference: corev1.LocalObjectReference{Name: runner.Name},
			Key:                  runnerTokenKey,
		},
	}
	if len(m.h.CA) > 0 {
		t.ca = &corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{
			LocalObjectReference: corev1.LocalObjectReference{Name: runnerCAName(runner)},
		}}
		t.caHash = shortHash(m.h.CA)
	}
	return t
}

// remoteTarget is the target of spec.remote. Its token Secret must exist,
// since a pod can't start without it, and its CA Secret is read so a change
// rolls the pods. ok is false, with the Ready condition saying why, while
// either is missing; the Secrets are watched.
func (r *RunnerReconciler) remoteTarget(ctx context.Context, runner *hyperv1.Runner) (runnerTarget, bool, error) {
	remote := runner.Spec.Remote
	t := runnerTarget{url: remote.URL, token: remote.RegistrationTokenSecretRef}
	if _, ok, err := r.secretKey(ctx, runner, &remote.RegistrationTokenSecretRef); !ok || err != nil {
		return t, false, err
	}
	if ref := remote.CASecretRef; ref != nil {
		ca, ok, err := r.secretKey(ctx, runner, ref)
		if !ok || err != nil {
			return t, false, err
		}
		t.ca = &corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
			SecretName: ref.Name,
			Items:      []corev1.KeyToPath{{Key: ref.Key, Path: runnerCAKey}},
		}}
		t.caHash = shortHash(ca)
	}
	return t, true, nil
}

// secretKey reads the value at ref in the Runner's namespace. ok is false,
// with the Ready condition saying why, when the Secret or key is missing.
func (r *RunnerReconciler) secretKey(ctx context.Context, runner *hyperv1.Runner, ref *corev1.SecretKeySelector) ([]byte, bool, error) {
	secret := &corev1.Secret{}
	err := r.Get(ctx, types.NamespacedName{Name: ref.Name, Namespace: runner.Namespace}, secret)
	if errors.IsNotFound(err) {
		markCondition(runner, &runner.Status.Conditions, conditionReady, metav1.ConditionFalse, "SecretNotFound",
			fmt.Sprintf("Secret %s not found", ref.Name))
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	v, ok := secret.Data[ref.Key]
	if !ok || len(v) == 0 {
		markCondition(runner, &runner.Status.Conditions, conditionReady, metav1.ConditionFalse, "SecretKeyNotFound",
			fmt.Sprintf("Secret %s has no key %s", ref.Name, ref.Key))
		return nil, false, nil
	}
	return v, true, nil
}

// upsertRunnerCA copies a managed Gitea's CA into the Runner's namespace.
func (r *RunnerReconciler) upsertRunnerCA(ctx context.Context, runner *hyperv1.Runner, ca []byte) error {
	cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: runnerCAName(runner), Namespace: runner.Namespace}}
	_, err := controllerutil.CreateOrUpdate(ctx, r.Client, cm, func() error {
		cm.Labels = labels(runner.Name)
		cm.Data = map[string]string{runnerCAKey: string(ca)}
		return controllerutil.SetControllerReference(runner, cm, r.Scheme)
	})
	return err
}

// applyRunnerCA mounts the target's CA certificates into the runner
// container and adds them to the ones Go trusts: SSL_CERT_DIR replaces
// the directories searched, while the system bundle file is still read,
// so public CAs stay trusted.
func applyRunnerCA(t runnerTarget, tmpl *corev1.PodTemplateSpec) {
	if t.ca == nil {
		return
	}
	if tmpl.Annotations == nil {
		tmpl.Annotations = map[string]string{}
	}
	tmpl.Annotations[runnerCAHash] = t.caHash
	pod := &tmpl.Spec
	pod.Volumes = append(pod.Volumes, corev1.Volume{Name: runnerCAVol, VolumeSource: *t.ca})
	c := &pod.Containers[0]
	c.VolumeMounts = append(c.VolumeMounts, corev1.VolumeMount{Name: runnerCAVol, MountPath: runnerCADir, ReadOnly: true})
	c.Env = append(c.Env, corev1.EnvVar{Name: "SSL_CERT_DIR", Value: "/etc/ssl/certs:" + runnerCADir})
}

// pruneRunnerObject deletes obj, which the Runner no longer needs, once
// every runner pod has rolled to a template that doesn't mount it, so a pod
// on the old template that restarts mid-rollout still finds it. Objects the
// Runner doesn't control are left alone.
func (r *RunnerReconciler) pruneRunnerObject(ctx context.Context, runner *hyperv1.Runner, obj client.Object) error {
	if err := r.Get(ctx, client.ObjectKeyFromObject(obj), obj); err != nil {
		return client.IgnoreNotFound(err)
	}
	if !metav1.IsControlledBy(obj, runner) {
		return nil
	}
	if rolled, err := r.runnerRolledOut(ctx, runner); err != nil || !rolled {
		return err
	}
	return client.IgnoreNotFound(r.Delete(ctx, obj))
}

func shortHash(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}
