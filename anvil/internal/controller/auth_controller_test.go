/*
Copyright 2024 Dan Molik.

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
	"fmt"
	"reflect"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"hyperspike.io/forge-operator/anvil/internal/backend"
	hyperv1 "hyperspike.io/forge-operator/api/v1"
)

const (
	testNamespace  = "default"
	testAuthName   = "keycloak"
	testSecretName = "oidc"
	testInstance   = "git"
	scopeOpenID    = "openid"
	scopeEmail     = "email"
	groupClaim     = "groups"
)

type fakeSource struct {
	id    int64
	oauth bool
	src   backend.OAuth2Source
}

// fakeBackend keeps login sources by name, like the forge does.
type fakeBackend struct {
	nextID  int64
	sources map[string]*fakeSource
	writes  int
	deleted []string
	// ensureErr, when set, is returned by EnsureOAuth2Source.
	ensureErr error
}

func newFakeBackend() *fakeBackend {
	return &fakeBackend{nextID: 1, sources: map[string]*fakeSource{}}
}

func (*fakeBackend) Name() string                                    { return "fake" }
func (*fakeBackend) InitDB(context.Context) error                    { return nil }
func (*fakeBackend) ResetAdmin(context.Context, backend.Admin) error { return nil }

func (f *fakeBackend) EnsureOAuth2Source(_ context.Context, src backend.OAuth2Source) (int64, backend.SourceChange, error) {
	if f.ensureErr != nil {
		return 0, backend.SourceChange{}, f.ensureErr
	}
	s, ok := f.sources[src.Name]
	if !ok {
		s = &fakeSource{id: f.nextID, oauth: true, src: src}
		f.nextID++
		f.sources[src.Name] = s
		f.writes++
		return s.id, backend.SourceChange{Written: true}, nil
	}
	if !s.oauth {
		return s.id, backend.SourceChange{}, fmt.Errorf("%w: %q", backend.ErrNotOAuth2, src.Name)
	}
	if equalSource(s.src, src) {
		return s.id, backend.SourceChange{}, nil
	}
	restart := backend.ProviderChanged(s.src, src)
	s.src = src
	f.writes++
	return s.id, backend.SourceChange{Written: true, NeedsRestart: restart}, nil
}

// fakeRestarter records restart requests.
type fakeRestarter struct{ reasons []string }

func (f *fakeRestarter) Restart(reason string) { f.reasons = append(f.reasons, reason) }

func (f *fakeBackend) DeleteOAuth2Source(_ context.Context, name string) (backend.SourceChange, error) {
	s, ok := f.sources[name]
	if !ok || !s.oauth {
		return backend.SourceChange{}, nil
	}
	delete(f.sources, name)
	f.deleted = append(f.deleted, name)
	return backend.SourceChange{Written: true, NeedsRestart: true}, nil
}

// The init methods run only in the init containers, never from the Auth
// reconciler.
func (*fakeBackend) NewSecrets() ([]string, error)                    { return nil, nil }
func (*fakeBackend) ApplyConfig(string, []string) error               { return nil }
func (*fakeBackend) EnsureAdmin(context.Context, backend.Admin) error { return nil }

func equalSource(a, b backend.OAuth2Source) bool {
	return reflect.DeepEqual(a, b)
}

func newSecret() *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: testSecretName, Namespace: testNamespace},
		Data:       map[string][]byte{"id": []byte("client-id"), "secret": []byte("client-secret")},
	}
}

func newAuth(name, instance string) *hyperv1.Auth {
	return &hyperv1.Auth{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testNamespace},
		Spec: hyperv1.AuthSpec{
			Provider: "openidConnect",
			ClientID: corev1.SecretKeySelector{
				LocalObjectReference: corev1.LocalObjectReference{Name: testSecretName}, Key: "id",
			},
			ClientSecret: corev1.SecretKeySelector{
				LocalObjectReference: corev1.LocalObjectReference{Name: testSecretName}, Key: "secret",
			},
			AutoDiscoveryURL: "https://idp.example/.well-known/openid-configuration",
			Scopes:           []string{scopeOpenID, scopeEmail},
			GroupClaimName:   groupClaim,
			Instance:         hyperv1.InstanceType{Name: instance},
		},
	}
}

func newReconciler(fb *fakeBackend, objs ...client.Object) (*AuthReconciler, client.Client) {
	s := runtime.NewScheme()
	Expect(clientgoscheme.AddToScheme(s)).To(Succeed())
	Expect(hyperv1.AddToScheme(s)).To(Succeed())
	c := fake.NewClientBuilder().WithScheme(s).WithObjects(objs...).
		WithStatusSubresource(&hyperv1.Auth{}).Build()
	return &AuthReconciler{Client: c, Scheme: s, Backend: fb, Instance: testInstance, Restarter: &fakeRestarter{}}, c
}

func reqFor(name string) ctrl.Request {
	return ctrl.Request{NamespacedName: types.NamespacedName{Name: name, Namespace: testNamespace}}
}

func getAuth(ctx context.Context, c client.Client) *hyperv1.Auth {
	var got hyperv1.Auth
	Expect(c.Get(ctx, reqFor(testAuthName).NamespacedName, &got)).To(Succeed())
	return &got
}

func readyCondition(a *hyperv1.Auth) *metav1.Condition {
	return meta.FindStatusCondition(a.Status.Conditions, conditionReady)
}

func restartCondition(a *hyperv1.Auth) *metav1.Condition {
	return meta.FindStatusCondition(a.Status.Conditions, conditionRestartPending)
}

var _ = Describe("Auth Controller", func() {
	var ctx context.Context

	BeforeEach(func() {
		ctx = context.Background()
	})

	It("creates the source, reports status, and doesn't rewrite it when nothing changed", func() {
		fb := newFakeBackend()
		r, c := newReconciler(fb, newSecret(), newAuth(testAuthName, testInstance))

		_, err := r.Reconcile(ctx, reqFor(testAuthName))
		Expect(err).NotTo(HaveOccurred())
		Expect(fb.sources).To(HaveKey(testAuthName))
		Expect(fb.sources[testAuthName].src).To(Equal(backend.OAuth2Source{
			Name:             testAuthName,
			Provider:         "openidConnect",
			ClientID:         "client-id",
			ClientSecret:     "client-secret",
			Scopes:           []string{scopeOpenID, scopeEmail},
			AutoDiscoveryURL: "https://idp.example/.well-known/openid-configuration",
			GroupClaimName:   groupClaim,
		}))

		got := getAuth(ctx, c)
		Expect(got.Finalizers).To(ContainElement(authFinalizer))
		Expect(got.Status.SourceID).To(Equal(int64(1)))
		cond := readyCondition(got)
		Expect(cond).NotTo(BeNil())
		Expect(cond.Status).To(Equal(metav1.ConditionTrue))
		Expect(cond.Reason).To(Equal(reasonSynced))
		rv := got.ResourceVersion

		_, err = r.Reconcile(ctx, reqFor(testAuthName))
		Expect(err).NotTo(HaveOccurred())
		Expect(fb.writes).To(Equal(1))
		Expect(getAuth(ctx, c).ResourceVersion).To(Equal(rv))
	})

	It("updates the source when the spec changes", func() {
		fb := newFakeBackend()
		r, c := newReconciler(fb, newSecret(), newAuth(testAuthName, testInstance))
		_, err := r.Reconcile(ctx, reqFor(testAuthName))
		Expect(err).NotTo(HaveOccurred())

		got := getAuth(ctx, c)
		got.Spec.Scopes = []string{scopeOpenID, scopeEmail, groupClaim}
		got.Spec.GroupClaimName = "roles"
		Expect(c.Update(ctx, got)).To(Succeed())

		_, err = r.Reconcile(ctx, reqFor(testAuthName))
		Expect(err).NotTo(HaveOccurred())
		Expect(fb.writes).To(Equal(2))
		Expect(fb.sources[testAuthName].src.Scopes).To(Equal([]string{scopeOpenID, scopeEmail, groupClaim}))
		Expect(fb.sources[testAuthName].src.GroupClaimName).To(Equal("roles"))
		Expect(fb.sources[testAuthName].id).To(Equal(int64(1)))
	})

	It("passes the group team map to the source and updates it", func() {
		fb := newFakeBackend()
		auth := newAuth(testAuthName, testInstance)
		auth.Spec.GroupTeamMap = map[string]map[string][]string{"platform-eng": {"hyperspike": {"platform"}}}
		r, c := newReconciler(fb, newSecret(), auth)
		_, err := r.Reconcile(ctx, reqFor(testAuthName))
		Expect(err).NotTo(HaveOccurred())
		Expect(fb.sources[testAuthName].src.GroupTeamMap).To(Equal(auth.Spec.GroupTeamMap))

		got := getAuth(ctx, c)
		got.Spec.GroupTeamMapRemoval = true
		Expect(c.Update(ctx, got)).To(Succeed())
		_, err = r.Reconcile(ctx, reqFor(testAuthName))
		Expect(err).NotTo(HaveOccurred())
		Expect(fb.writes).To(Equal(2))
		Expect(fb.sources[testAuthName].src.GroupTeamMapRemoval).To(BeTrue())
	})

	It("restarts the forge only when provider settings of an existing source change", func() {
		fb := newFakeBackend()
		secret := newSecret()
		r, c := newReconciler(fb, secret, newAuth(testAuthName, testInstance))
		restarts := r.Restarter.(*fakeRestarter)

		_, err := r.Reconcile(ctx, reqFor(testAuthName))
		Expect(err).NotTo(HaveOccurred())
		Expect(restarts.reasons).To(BeEmpty(), "a new source is registered on first use")

		got := getAuth(ctx, c)
		got.Spec.GroupTeamMap = map[string]map[string][]string{"eng": {"acme": {"devs"}}}
		Expect(c.Update(ctx, got)).To(Succeed())
		_, err = r.Reconcile(ctx, reqFor(testAuthName))
		Expect(err).NotTo(HaveOccurred())
		Expect(restarts.reasons).To(BeEmpty(), "group mappings are read at sign-in")

		Expect(c.Get(ctx, client.ObjectKeyFromObject(secret), secret)).To(Succeed())
		secret.Data["secret"] = []byte("rotated")
		Expect(c.Update(ctx, secret)).To(Succeed())
		_, err = r.Reconcile(ctx, reqFor(testAuthName))
		Expect(err).NotTo(HaveOccurred())
		Expect(restarts.reasons).To(Equal([]string{testAuthName}))

		_, err = r.Reconcile(ctx, reqFor(testAuthName))
		Expect(err).NotTo(HaveOccurred())
		Expect(restarts.reasons).To(HaveLen(1), "nothing changed")
	})

	It("reports a pending restart until the forge has restarted", func() {
		fb := newFakeBackend()
		secret := newSecret()
		r, c := newReconciler(fb, secret, newAuth(testAuthName, testInstance))

		_, err := r.Reconcile(ctx, reqFor(testAuthName))
		Expect(err).NotTo(HaveOccurred())
		Expect(restartCondition(getAuth(ctx, c))).To(BeNil(), "a new source needs no restart")

		Expect(c.Get(ctx, client.ObjectKeyFromObject(secret), secret)).To(Succeed())
		secret.Data["secret"] = []byte("rotated")
		Expect(c.Update(ctx, secret)).To(Succeed())
		_, err = r.Reconcile(ctx, reqFor(testAuthName))
		Expect(err).NotTo(HaveOccurred())
		cond := restartCondition(getAuth(ctx, c))
		Expect(cond).NotTo(BeNil())
		Expect(cond.Status).To(Equal(metav1.ConditionTrue))
		Expect(cond.Reason).To(Equal(reasonProviderChanged))
		Expect(readyCondition(getAuth(ctx, c)).Status).To(Equal(metav1.ConditionTrue))

		// Reconciling again before the restart (e.g. after the status
		// update) keeps the condition and doesn't restart twice.
		_, err = r.Reconcile(ctx, reqFor(testAuthName))
		Expect(err).NotTo(HaveOccurred())
		Expect(restartCondition(getAuth(ctx, c))).NotTo(BeNil())
		Expect(r.Restarter.(*fakeRestarter).reasons).To(HaveLen(1))

		// After the restart a new anvil finds the source unchanged and
		// clears the condition without restarting again.
		after := &AuthReconciler{Client: c, Scheme: r.Scheme, Backend: fb, Instance: testInstance,
			Restarter: &fakeRestarter{}}
		_, err = after.Reconcile(ctx, reqFor(testAuthName))
		Expect(err).NotTo(HaveOccurred())
		Expect(restartCondition(getAuth(ctx, c))).To(BeNil())
		Expect(after.Restarter.(*fakeRestarter).reasons).To(BeEmpty())
	})

	It("asks for a manual restart when it can't restart the forge", func() {
		fb := newFakeBackend()
		auth := newAuth(testAuthName, testInstance)
		r, c := newReconciler(fb, newSecret(), auth)
		r.Restarter = nil
		_, err := r.Reconcile(ctx, reqFor(testAuthName))
		Expect(err).NotTo(HaveOccurred())

		got := getAuth(ctx, c)
		got.Spec.AutoDiscoveryURL = "https://other-idp.example/.well-known/openid-configuration"
		Expect(c.Update(ctx, got)).To(Succeed())
		_, err = r.Reconcile(ctx, reqFor(testAuthName))
		Expect(err).NotTo(HaveOccurred())
		cond := restartCondition(getAuth(ctx, c))
		Expect(cond).NotTo(BeNil())
		Expect(cond.Message).To(ContainSubstring("Restart the Gitea pod"))
	})

	It("restarts the forge when an active source is deleted", func() {
		fb := newFakeBackend()
		r, c := newReconciler(fb, newSecret(), newAuth(testAuthName, testInstance))
		restarts := r.Restarter.(*fakeRestarter)
		_, err := r.Reconcile(ctx, reqFor(testAuthName))
		Expect(err).NotTo(HaveOccurred())
		Expect(restarts.reasons).To(BeEmpty())

		Expect(c.Delete(ctx, getAuth(ctx, c))).To(Succeed())
		_, err = r.Reconcile(ctx, reqFor(testAuthName))
		Expect(err).NotTo(HaveOccurred())
		Expect(restarts.reasons).To(Equal([]string{testAuthName}),
			"the forge keeps the provider registered under the deleted source's name")
	})

	It("applies a rotated client secret", func() {
		fb := newFakeBackend()
		secret := newSecret()
		r, c := newReconciler(fb, secret, newAuth(testAuthName, testInstance),
			newAuth("other-instance", "elsewhere"))
		_, err := r.Reconcile(ctx, reqFor(testAuthName))
		Expect(err).NotTo(HaveOccurred())

		Expect(r.authsForSecret(ctx, secret)).To(ConsistOf(reconcile.Request{
			NamespacedName: reqFor(testAuthName).NamespacedName,
		}))
		unrelated := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "unrelated", Namespace: testNamespace}}
		Expect(r.authsForSecret(ctx, unrelated)).To(BeEmpty())

		Expect(c.Get(ctx, client.ObjectKeyFromObject(secret), secret)).To(Succeed())
		secret.Data["secret"] = []byte("rotated")
		Expect(c.Update(ctx, secret)).To(Succeed())

		_, err = r.Reconcile(ctx, reqFor(testAuthName))
		Expect(err).NotTo(HaveOccurred())
		Expect(fb.sources[testAuthName].src.ClientSecret).To(Equal("rotated"))
	})

	It("ignores Auths for another instance", func() {
		fb := newFakeBackend()
		r, c := newReconciler(fb, newSecret(), newAuth(testAuthName, "elsewhere"))

		_, err := r.Reconcile(ctx, reqFor(testAuthName))
		Expect(err).NotTo(HaveOccurred())
		Expect(fb.sources).To(BeEmpty())
		got := getAuth(ctx, c)
		Expect(got.Finalizers).To(BeEmpty())
		Expect(got.Status.Conditions).To(BeEmpty())
	})

	It("ignores Auths whose instance is in another namespace", func() {
		fb := newFakeBackend()
		auth := newAuth(testAuthName, testInstance)
		auth.Spec.Instance.Namespace = "elsewhere"
		r, _ := newReconciler(fb, newSecret(), auth)

		_, err := r.Reconcile(ctx, reqFor(testAuthName))
		Expect(err).NotTo(HaveOccurred())
		Expect(fb.sources).To(BeEmpty())
	})

	It("deletes only its own source, by name, then removes the finalizer", func() {
		fb := newFakeBackend()
		r, c := newReconciler(fb, newSecret(), newAuth("first", testInstance), newAuth(testAuthName, testInstance))
		for _, n := range []string{"first", testAuthName} {
			_, err := r.Reconcile(ctx, reqFor(n))
			Expect(err).NotTo(HaveOccurred())
		}
		Expect(fb.sources["first"].id).To(Equal(int64(1)))

		Expect(c.Delete(ctx, getAuth(ctx, c))).To(Succeed())
		_, err := r.Reconcile(ctx, reqFor(testAuthName))
		Expect(err).NotTo(HaveOccurred())
		Expect(fb.deleted).To(Equal([]string{testAuthName}))
		Expect(fb.sources).To(HaveKey("first"))

		var gone hyperv1.Auth
		err = c.Get(ctx, reqFor(testAuthName).NamespacedName, &gone)
		Expect(client.IgnoreNotFound(err)).To(Succeed())
		Expect(err).To(HaveOccurred())
	})

	It("removes the finalizer when the source is already gone", func() {
		fb := newFakeBackend()
		r, c := newReconciler(fb, newSecret(), newAuth(testAuthName, testInstance))
		_, err := r.Reconcile(ctx, reqFor(testAuthName))
		Expect(err).NotTo(HaveOccurred())
		delete(fb.sources, testAuthName)

		Expect(c.Delete(ctx, getAuth(ctx, c))).To(Succeed())
		_, err = r.Reconcile(ctx, reqFor(testAuthName))
		Expect(err).NotTo(HaveOccurred())
		var gone hyperv1.Auth
		Expect(c.Get(ctx, reqFor(testAuthName).NamespacedName, &gone)).NotTo(Succeed())
		Expect(r.Restarter.(*fakeRestarter).reasons).To(BeEmpty(), "nothing was deleted")
	})

	It("reports a missing Secret on the Ready condition", func() {
		fb := newFakeBackend()
		r, c := newReconciler(fb, newAuth(testAuthName, testInstance))

		_, err := r.Reconcile(ctx, reqFor(testAuthName))
		Expect(err).To(HaveOccurred())
		cond := readyCondition(getAuth(ctx, c))
		Expect(cond).NotTo(BeNil())
		Expect(cond.Status).To(Equal(metav1.ConditionFalse))
		Expect(cond.Reason).To(Equal(reasonSecretError))
		Expect(fb.sources).To(BeEmpty())
	})

	It("refuses to take over a login source that isn't OAuth2", func() {
		fb := newFakeBackend()
		fb.sources[testAuthName] = &fakeSource{id: 7, oauth: false}
		r, c := newReconciler(fb, newSecret(), newAuth(testAuthName, testInstance))

		res, err := r.Reconcile(ctx, reqFor(testAuthName))
		Expect(err).NotTo(HaveOccurred(), "a conflict is rechecked on a timer, not retried with backoff")
		Expect(res.RequeueAfter).To(Equal(sourceConflictRetry))
		cond := readyCondition(getAuth(ctx, c))
		Expect(cond.Reason).To(Equal(reasonSourceConflict))

		// Deleting the Auth leaves the other source alone.
		Expect(c.Delete(ctx, getAuth(ctx, c))).To(Succeed())
		_, err = r.Reconcile(ctx, reqFor(testAuthName))
		Expect(err).NotTo(HaveOccurred())
		Expect(fb.sources).To(HaveKey(testAuthName))
		Expect(r.Restarter.(*fakeRestarter).reasons).To(BeEmpty())
	})

	It("passes access, claim, icon, custom URL, SSH key and two-factor settings to the source", func() {
		fb := newFakeBackend()
		auth := newAuth(testAuthName, testInstance)
		auth.Spec.Provider = "github"
		auth.Spec.AutoDiscoveryURL = ""
		auth.Spec.CustomURLs = &hyperv1.AuthCustomURLs{
			AuthURL:    "https://ghe.example/login/oauth/authorize",
			TokenURL:   "https://ghe.example/login/oauth/access_token",
			ProfileURL: "https://ghe.example/api/v3/user",
			EmailURL:   "https://ghe.example/api/v3/user/emails",
		}
		auth.Spec.IconURL = "https://ghe.example/icon.svg"
		auth.Spec.RequiredClaimName = "hd"
		auth.Spec.RequiredClaimValue = "example.com"
		auth.Spec.AdminGroup = "admins"
		auth.Spec.RestrictedGroup = "contractors"
		auth.Spec.ExternalIDClaim = "oid"
		auth.Spec.SkipLocalTwoFactor = true
		auth.Spec.SSHPublicKeyClaim = "ssh_keys"
		r, c := newReconciler(fb, newSecret(), auth)

		_, err := r.Reconcile(ctx, reqFor(testAuthName))
		Expect(err).NotTo(HaveOccurred())
		src := fb.sources[testAuthName].src
		Expect(src.CustomURLs).To(Equal(backend.CustomURLs{
			AuthURL:    "https://ghe.example/login/oauth/authorize",
			TokenURL:   "https://ghe.example/login/oauth/access_token",
			ProfileURL: "https://ghe.example/api/v3/user",
			EmailURL:   "https://ghe.example/api/v3/user/emails",
		}))
		Expect(src.IconURL).To(Equal("https://ghe.example/icon.svg"))
		Expect(src.RequiredClaimName).To(Equal("hd"))
		Expect(src.RequiredClaimValue).To(Equal("example.com"))
		Expect(src.AdminGroup).To(Equal("admins"))
		Expect(src.RestrictedGroup).To(Equal("contractors"))
		Expect(src.ExternalIDClaim).To(Equal("oid"))
		Expect(src.SkipLocalTwoFactor).To(BeTrue())
		Expect(src.SSHPublicKeyClaim).To(Equal("ssh_keys"))

		// A sign-in setting changes without a restart; a custom URL needs one.
		got := getAuth(ctx, c)
		got.Spec.AdminGroup = "site-admins"
		Expect(c.Update(ctx, got)).To(Succeed())
		_, err = r.Reconcile(ctx, reqFor(testAuthName))
		Expect(err).NotTo(HaveOccurred())
		Expect(fb.writes).To(Equal(2))
		Expect(r.Restarter.(*fakeRestarter).reasons).To(BeEmpty())

		got = getAuth(ctx, c)
		got.Spec.CustomURLs.Tenant = "corp.example"
		Expect(c.Update(ctx, got)).To(Succeed())
		_, err = r.Reconcile(ctx, reqFor(testAuthName))
		Expect(err).NotTo(HaveOccurred())
		Expect(r.Restarter.(*fakeRestarter).reasons).To(HaveLen(1))
	})

	It("reports settings the forge doesn't have as Unsupported", func() {
		fb := newFakeBackend()
		fb.ensureErr = fmt.Errorf("%w: externalIDClaim is Gitea only", backend.ErrUnsupported)
		r, c := newReconciler(fb, newSecret(), newAuth(testAuthName, testInstance))

		res, err := r.Reconcile(ctx, reqFor(testAuthName))
		Expect(err).NotTo(HaveOccurred(), "only a spec change can fix it, so it isn't retried")
		Expect(res.RequeueAfter).To(BeZero())
		cond := readyCondition(getAuth(ctx, c))
		Expect(cond).NotTo(BeNil())
		Expect(cond.Status).To(Equal(metav1.ConditionFalse))
		Expect(cond.Reason).To(Equal(reasonUnsupported))
	})
})
