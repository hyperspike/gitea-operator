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
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	hyperspikeiov1 "hyperspike.io/forge-operator/api/v1"
)

const fakeOAuthIssuer = "https://git.example.com/"

// fakeOAuthForge is a forge's OAuth2 application API. Like Gitea and
// Forgejo, it shows a client secret only on create and update, and
// generates a new one on every update. gitea reports
// skip_secondary_authorization, as Gitea does and Forgejo doesn't.
type fakeOAuthForge struct {
	*httptest.Server
	mu      sync.Mutex
	gitea   bool
	apps    map[int64]*oauthApplication
	gen     map[int64]int
	next    int64
	patches int
	creates int
}

func newFakeOAuthForge(gitea bool) *fakeOAuthForge {
	f := &fakeOAuthForge{gitea: gitea, apps: map[int64]*oauthApplication{}, gen: map[int64]int{}}
	f.Server = httptest.NewServer(http.HandlerFunc(f.serve))
	return f
}

func (f *fakeOAuthForge) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	reply := func(status int, body any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(body)
	}
	// shown is app as the forge returns it, with its secret only when
	// withSecret.
	shown := func(app *oauthApplication, withSecret bool) oauthApplication {
		out := *app
		if !withSecret {
			out.ClientSecret = ""
		}
		if !f.gitea {
			out.SkipSecondaryAuthorization = nil
		}
		return out
	}
	path := r.URL.Path
	switch {
	case path == "/api/v1/version":
		reply(http.StatusOK, map[string]string{"version": "1.24.0"})
		return
	case path == "/.well-known/openid-configuration":
		reply(http.StatusOK, oidcEndpoints{
			Issuer:                fakeOAuthIssuer,
			AuthorizationEndpoint: fakeOAuthIssuer + "login/oauth/authorize",
			TokenEndpoint:         fakeOAuthIssuer + "login/oauth/access_token",
			UserinfoEndpoint:      fakeOAuthIssuer + "login/oauth/userinfo",
		})
		return
	case path == oauthAppsPath && r.Method == http.MethodPost:
		opt := oauthApplicationOptions{}
		_ = json.NewDecoder(r.Body).Decode(&opt)
		f.next++
		f.creates++
		id := f.next
		f.gen[id] = 1
		f.apps[id] = f.apply(&oauthApplication{ID: id, ClientID: fmt.Sprintf("client-%d", id)}, opt)
		reply(http.StatusCreated, shown(f.apps[id], true))
		return
	case strings.HasPrefix(path, oauthAppsPath+"/"):
		id, _ := strconv.ParseInt(strings.TrimPrefix(path, oauthAppsPath+"/"), 10, 64)
		app, ok := f.apps[id]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		switch r.Method {
		case http.MethodGet:
			reply(http.StatusOK, shown(app, false))
		case http.MethodPatch:
			opt := oauthApplicationOptions{}
			_ = json.NewDecoder(r.Body).Decode(&opt)
			f.patches++
			f.gen[id]++
			f.apply(app, opt)
			reply(http.StatusOK, shown(app, true))
		case http.MethodDelete:
			delete(f.apps, id)
			w.WriteHeader(http.StatusNoContent)
		}
		return
	}
	w.WriteHeader(http.StatusNotFound)
}

func (f *fakeOAuthForge) apply(app *oauthApplication, opt oauthApplicationOptions) *oauthApplication {
	app.Name = opt.Name
	app.ConfidentialClient = opt.ConfidentialClient
	app.RedirectURIs = opt.RedirectURIs
	app.SkipSecondaryAuthorization = new(opt.SkipSecondaryAuthorization)
	app.ClientSecret = fmt.Sprintf("secret-%d-%d", app.ID, f.gen[app.ID])
	return app
}

func (f *fakeOAuthForge) counts() (creates, patches, apps int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.creates, f.patches, len(f.apps)
}

func (f *fakeOAuthForge) app(id int64) *oauthApplication {
	f.mu.Lock()
	defer f.mu.Unlock()
	if a, ok := f.apps[id]; ok {
		out := *a
		return &out
	}
	return nil
}

func (f *fakeOAuthForge) remove(id int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.apps, id)
}

var _ = Describe("OAuthApp Controller", func() {
	ctx := context.Background()
	key := types.NamespacedName{Name: "argocd", Namespace: DEFAULT}
	const tokenSecret = "oauthapp-forge-token"
	secretKey := types.NamespacedName{Name: "argocd-oauth-client", Namespace: DEFAULT}

	var f *fakeOAuthForge
	var r *OAuthAppReconciler

	newApp := func(mutate func(*hyperspikeiov1.OAuthApp)) {
		app := &hyperspikeiov1.OAuthApp{
			ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace},
			Spec: hyperspikeiov1.OAuthAppSpec{
				Instance: hyperspikeiov1.InstanceType{Connection: &hyperspikeiov1.GiteaConnection{
					URL: f.URL,
					TokenSecretRef: corev1.SecretKeySelector{
						LocalObjectReference: corev1.LocalObjectReference{Name: tokenSecret}, Key: runnerTokenKey},
				}},
				RedirectURIs: []string{"https://argocd.example.com/auth/callback"},
			},
		}
		if mutate != nil {
			mutate(app)
		}
		Expect(k8sClient.Create(ctx, app)).To(Succeed())
	}
	reconcileOK := func() *hyperspikeiov1.OAuthApp {
		GinkgoHelper()
		_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: key})
		Expect(err).NotTo(HaveOccurred())
		app := &hyperspikeiov1.OAuthApp{}
		Expect(k8sClient.Get(ctx, key, app)).To(Succeed())
		return app
	}
	getSecret := func() *corev1.Secret {
		GinkgoHelper()
		s := &corev1.Secret{}
		Expect(k8sClient.Get(ctx, secretKey, s)).To(Succeed())
		return s
	}
	useForge := func(gitea bool) {
		f = newFakeOAuthForge(gitea)
		DeferCleanup(f.Close)
	}

	BeforeEach(func() {
		useForge(true)
		r = &OAuthAppReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: events.NewFakeRecorder(20)}
		Expect(k8sClient.Create(ctx, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: tokenSecret, Namespace: DEFAULT},
			Data:       map[string][]byte{runnerTokenKey: []byte("admin-token")},
		})).To(Succeed())
	})

	AfterEach(func() {
		cleanup(ctx, &hyperspikeiov1.OAuthApp{ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace}})
		// envtest has no garbage collector to delete the owned Secrets.
		for _, name := range []string{tokenSecret, secretKey.Name, "argocd-renamed"} {
			cleanup(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: DEFAULT}})
		}
	})

	It("creates the application and writes its credentials and the forge's endpoints to a Secret it owns", func() {
		newApp(nil)
		app := reconcileOK()

		Expect(controllerutil.ContainsFinalizer(app, oauthAppFinalizer)).To(BeTrue())
		Expect(app.Status.ApplicationID).To(Equal(int64(1)))
		Expect(app.Status.ClientID).To(Equal("client-1"))
		Expect(app.Status.Issuer).To(Equal(fakeOAuthIssuer))
		Expect(app.Status.SecretName).To(Equal(secretKey.Name))
		cond := meta.FindStatusCondition(app.Status.Conditions, conditionReady)
		Expect(cond).NotTo(BeNil())
		Expect(cond.Status).To(Equal(metav1.ConditionTrue))

		forgeApp := f.app(1)
		Expect(forgeApp.Name).To(Equal("argocd"), "the name defaults to metadata.name")
		Expect(forgeApp.ConfidentialClient).To(BeTrue(), "confidential defaults to true")
		Expect(forgeApp.RedirectURIs).To(ConsistOf("https://argocd.example.com/auth/callback"))

		s := getSecret()
		Expect(metav1.IsControlledBy(s, app)).To(BeTrue())
		Expect(s.Annotations).To(HaveKeyWithValue(oauthApplicationIDAnnotation, "1"))
		Expect(s.Data).To(Equal(map[string][]byte{
			oauthKeyClientID:     []byte("client-1"),
			oauthKeyClientSecret: []byte("secret-1-1"),
			oauthKeyIssuer:       []byte(fakeOAuthIssuer),
			oauthKeyDiscovery:    []byte("https://git.example.com/.well-known/openid-configuration"),
			oauthKeyAuthorize:    []byte(fakeOAuthIssuer + "login/oauth/authorize"),
			oauthKeyToken:        []byte(fakeOAuthIssuer + "login/oauth/access_token"),
			oauthKeyUserinfo:     []byte(fakeOAuthIssuer + "login/oauth/userinfo"),
		}))
		Expect(oauthAppSecretRefs(app)).To(ConsistOf(tokenSecret), "the connection's token Secret is watched")
	})

	It("leaves a matching application alone, so its client secret stays the same", func() {
		newApp(nil)
		reconcileOK()
		before := getSecret().ResourceVersion
		reconcileOK()
		creates, patches, _ := f.counts()
		Expect(creates).To(Equal(1))
		Expect(patches).To(BeZero())
		Expect(getSecret().ResourceVersion).To(Equal(before))
	})

	It("updates the application when the spec changes, and writes the new client secret", func() {
		newApp(nil)
		reconcileOK()
		app := &hyperspikeiov1.OAuthApp{}
		Expect(k8sClient.Get(ctx, key, app)).To(Succeed())
		app.Spec.RedirectURIs = append(app.Spec.RedirectURIs, "https://argocd.example.com/pkce/verify")
		app.Spec.Confidential = new(false)
		Expect(k8sClient.Update(ctx, app)).To(Succeed())

		app = reconcileOK()
		forgeApp := f.app(1)
		Expect(forgeApp.RedirectURIs).To(HaveLen(2))
		Expect(forgeApp.ConfidentialClient).To(BeFalse())
		Expect(app.Status.ClientID).To(Equal("client-1"), "an update keeps the client ID")
		s := getSecret()
		Expect(string(s.Data[oauthKeyClientID])).To(Equal("client-1"))
		Expect(string(s.Data[oauthKeyClientSecret])).To(Equal("secret-1-2"))
	})

	It("regenerates the client secret, keeping the client ID, when the Secret is deleted", func() {
		newApp(nil)
		reconcileOK()
		Expect(k8sClient.Delete(ctx, getSecret())).To(Succeed())

		reconcileOK()
		creates, patches, apps := f.counts()
		Expect(creates).To(Equal(1))
		Expect(patches).To(Equal(1))
		Expect(apps).To(Equal(1))
		s := getSecret()
		Expect(string(s.Data[oauthKeyClientID])).To(Equal("client-1"))
		Expect(string(s.Data[oauthKeyClientSecret])).To(Equal("secret-1-2"))
	})

	It("creates the application again when it was deleted in the forge", func() {
		newApp(nil)
		reconcileOK()
		f.remove(1)

		app := reconcileOK()
		Expect(app.Status.ApplicationID).To(Equal(int64(2)))
		Expect(app.Status.ClientID).To(Equal("client-2"))
		Expect(getSecret().Annotations).To(HaveKeyWithValue(oauthApplicationIDAnnotation, "2"))
	})

	It("sets skipSecondaryAuthorization on Gitea", func() {
		newApp(func(a *hyperspikeiov1.OAuthApp) { a.Spec.SkipSecondaryAuthorization = true })
		reconcileOK()
		Expect(*f.app(1).SkipSecondaryAuthorization).To(BeTrue())
	})

	It("doesn't update the application on every reconcile on a forge without skipSecondaryAuthorization", func() {
		useForge(false)
		newApp(func(a *hyperspikeiov1.OAuthApp) { a.Spec.SkipSecondaryAuthorization = true })
		reconcileOK()
		reconcileOK()
		_, patches, _ := f.counts()
		Expect(patches).To(BeZero(), "Forgejo doesn't report the setting, so it can't drift")
	})

	It("moves the credentials to a new secretName and deletes the old Secret", func() {
		newApp(nil)
		reconcileOK()
		app := &hyperspikeiov1.OAuthApp{}
		Expect(k8sClient.Get(ctx, key, app)).To(Succeed())
		app.Spec.SecretName = "argocd-renamed"
		Expect(k8sClient.Update(ctx, app)).To(Succeed())

		app = reconcileOK()
		Expect(app.Status.SecretName).To(Equal("argocd-renamed"))
		renamed := &corev1.Secret{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: "argocd-renamed", Namespace: DEFAULT}, renamed)).To(Succeed())
		Expect(string(renamed.Data[oauthKeyClientID])).To(Equal("client-1"))
		Expect(renamed.Data[oauthKeyClientSecret]).NotTo(BeEmpty())
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, secretKey, &corev1.Secret{}))).To(BeTrue())
	})

	It("keeps spec.secretLabels on the Secret, including one written again, and removes the ones dropped", func() {
		const partOf = "app.kubernetes.io/part-of"
		newApp(func(a *hyperspikeiov1.OAuthApp) {
			a.Spec.SecretLabels = map[string]string{partOf: "argocd", "team": "platform"}
		})
		reconcileOK()
		s := getSecret()
		Expect(s.Labels).To(HaveKeyWithValue(partOf, "argocd"))
		Expect(s.Labels).To(HaveKeyWithValue("team", "platform"))

		s.Labels["mine"] = "kept"
		Expect(k8sClient.Update(ctx, s)).To(Succeed())
		app := &hyperspikeiov1.OAuthApp{}
		Expect(k8sClient.Get(ctx, key, app)).To(Succeed())
		app.Spec.SecretLabels = map[string]string{partOf: "argocd"}
		Expect(k8sClient.Update(ctx, app)).To(Succeed())
		reconcileOK()
		s = getSecret()
		Expect(s.Labels).To(HaveKeyWithValue(partOf, "argocd"))
		Expect(s.Labels).NotTo(HaveKey("team"), "a label the spec drops is removed")
		Expect(s.Labels).To(HaveKeyWithValue("mine", "kept"), "labels added some other way are left alone")

		Expect(k8sClient.Delete(ctx, s)).To(Succeed())
		reconcileOK()
		Expect(getSecret().Labels).To(HaveKeyWithValue(partOf, "argocd"), "a Secret written again is labelled again")
	})

	It("refuses to overwrite a Secret it doesn't own", func() {
		Expect(k8sClient.Create(ctx, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: secretKey.Name, Namespace: DEFAULT},
			Data:       map[string][]byte{"mine": []byte("keep")},
		})).To(Succeed())
		newApp(nil)
		_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: key})
		Expect(err).To(MatchError(ContainSubstring("doesn't belong to the OAuthApp")))
		creates, _, _ := f.counts()
		Expect(creates).To(BeZero(), "nothing is created whose secret couldn't be kept")
		Expect(getSecret().Data).To(HaveKeyWithValue("mine", []byte("keep")))
	})

	It("deletes the application from the forge when the OAuthApp is deleted", func() {
		newApp(nil)
		app := reconcileOK()
		Expect(k8sClient.Delete(ctx, app)).To(Succeed())

		_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: key})
		Expect(err).NotTo(HaveOccurred())
		_, _, apps := f.counts()
		Expect(apps).To(BeZero())
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, key, &hyperspikeiov1.OAuthApp{}))).To(BeTrue())
	})

	It("waits for a Gitea instance that does not exist", func() {
		Expect(k8sClient.Create(ctx, &hyperspikeiov1.OAuthApp{
			ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace},
			Spec: hyperspikeiov1.OAuthAppSpec{
				Instance:     hyperspikeiov1.InstanceType{Name: "missing"},
				RedirectURIs: []string{"https://argocd.example.com/auth/callback"},
			},
		})).To(Succeed())
		res, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: key})
		app := &hyperspikeiov1.OAuthApp{}
		Expect(k8sClient.Get(ctx, key, app)).To(Succeed())
		expectWaiting(res, err, app.Status.Conditions, reasonGiteaNotFound)

		Expect(k8sClient.Delete(ctx, app)).To(Succeed())
		_, err = r.Reconcile(ctx, reconcile.Request{NamespacedName: key})
		Expect(err).NotTo(HaveOccurred())
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, key, app))).To(BeTrue(), "nothing to delete without a Gitea")
	})

	It("requires at least one redirect URI", func() {
		err := k8sClient.Create(ctx, &hyperspikeiov1.OAuthApp{
			ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace},
			Spec:       hyperspikeiov1.OAuthAppSpec{Instance: hyperspikeiov1.InstanceType{Name: "any"}},
		})
		Expect(err).To(HaveOccurred())
	})
})
