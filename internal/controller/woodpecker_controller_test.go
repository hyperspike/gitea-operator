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
	"net/http"
	"strings"
	"time"

	g "code.gitea.io/sdk/gitea"
	certv1 "github.com/cert-manager/cert-manager/pkg/apis/certmanager/v1"
	cnpgv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	netv1 "k8s.io/api/networking/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	hyperspikeiov1 "hyperspike.io/forge-operator/api/v1"
	hclient "hyperspike.io/forge-operator/internal/client"
)

const testWoodpeckerURL = "https://ci.example.com"

var _ = Describe("Woodpecker", func() {
	ctx := context.Background()
	key := types.NamespacedName{Name: "ci", Namespace: DEFAULT}
	const giteaName = "wp-gitea"
	newWoodpecker := func(spec hyperspikeiov1.WoodpeckerSpec) *hyperspikeiov1.Woodpecker {
		return &hyperspikeiov1.Woodpecker{ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace}, Spec: spec}
	}
	instance := &hyperspikeiov1.InstanceType{Name: giteaName}
	reconciler := func() *WoodpeckerReconciler {
		return &WoodpeckerReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: events.NewFakeRecorder(100)}
	}

	AfterEach(func() {
		cleanup(ctx, &hyperspikeiov1.Woodpecker{ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace}})
		cleanup(ctx, &hyperspikeiov1.Forge{ObjectMeta: metav1.ObjectMeta{Name: giteaName, Namespace: DEFAULT}})
		for _, obj := range []client.Object{&cnpgv1.Database{}, &cnpgv1.DatabaseRole{}, &corev1.Secret{}} {
			Expect(k8sClient.DeleteAllOf(ctx, obj, client.InNamespace(DEFAULT),
				client.HasLabels{woodpeckerOwnerLabel})).To(Succeed())
		}
		cleanup(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: key.Name + "-db", Namespace: DEFAULT}})
		cleanup(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: key.Name + "-oauth", Namespace: DEFAULT}})
	})

	It("validates its spec", func() {
		for spec, msg := range map[*hyperspikeiov1.WoodpeckerSpec]string{
			{URL: testWoodpeckerURL}: "exactly one of instance and org",
			{URL: testWoodpeckerURL, Instance: instance, Org: &hyperspikeiov1.OrgRef{Name: testOrgName}}: "exactly one of instance and org",
			{URL: "https://ci.example.com/path", Instance: instance}:                                     "spec.url",
			{URL: testWoodpeckerURL, Instance: &hyperspikeiov1.InstanceType{Connection: &hyperspikeiov1.GiteaConnection{
				URL: "https://git.example.com", TokenSecretRef: corev1.SecretKeySelector{Key: runnerTokenKey}}}}: "a Gitea the operator deploys",
		} {
			Expect(k8sClient.Create(ctx, newWoodpecker(*spec))).To(MatchError(ContainSubstring(msg)))
		}
	})

	It("waits while its Gitea is not ready", func() {
		newGitea(ctx, giteaName)
		Expect(k8sClient.Create(ctx, newWoodpecker(hyperspikeiov1.WoodpeckerSpec{URL: testWoodpeckerURL, Instance: instance}))).To(Succeed())
		res, err := reconciler().Reconcile(ctx, reconcile.Request{NamespacedName: key})
		wp := &hyperspikeiov1.Woodpecker{}
		Expect(k8sClient.Get(ctx, key, wp)).To(Succeed())
		expectWaiting(res, err, wp.Status.Conditions, reasonGiteaNotReady)
		Expect(wp.Finalizers).To(ContainElement(woodpeckerFinalizer))
	})

	It("keeps its database and role on the Gitea's cluster, and removes them with it", func() {
		git := &hyperspikeiov1.Forge{ObjectMeta: metav1.ObjectMeta{Name: giteaName, Namespace: DEFAULT},
			Spec: hyperspikeiov1.ForgeSpec{Postgres: hyperspikeiov1.PostgresSpec{Provider: Cnpg}}}
		Expect(k8sClient.Create(ctx, git)).To(Succeed())
		wp := newWoodpecker(hyperspikeiov1.WoodpeckerSpec{URL: testWoodpeckerURL, Instance: instance})
		Expect(k8sClient.Create(ctx, wp)).To(Succeed())
		r := reconciler()

		ready, err := r.upsertWoodpeckerDatabase(ctx, wp, git)
		Expect(err).NotTo(HaveOccurred())
		Expect(ready).To(BeFalse())
		Expect(meta.FindStatusCondition(wp.Status.Conditions, conditionReady).Reason).To(Equal("DatabaseNotReady"))

		pgName, objName := woodpeckerDBName(wp)
		Expect(pgName).To(HavePrefix("woodpecker_"))
		objKey := types.NamespacedName{Name: objName, Namespace: DEFAULT}
		role := &cnpgv1.DatabaseRole{}
		Expect(k8sClient.Get(ctx, objKey, role)).To(Succeed())
		Expect(role.Spec.Name).To(Equal(pgName))
		Expect(role.Spec.Login).To(BeTrue())
		Expect(role.Spec.ClusterRef.Name).To(Equal(giteaName + "-db"))
		Expect(role.Spec.ReclaimPolicy).To(Equal(cnpgv1.DatabaseRoleReclaimDelete))
		db := &cnpgv1.Database{}
		Expect(k8sClient.Get(ctx, objKey, db)).To(Succeed())
		Expect(db.Spec.Owner).To(Equal(pgName))
		Expect(db.Spec.ReclaimPolicy).To(Equal(cnpgv1.DatabaseReclaimDelete))
		roleSecret := &corev1.Secret{}
		Expect(k8sClient.Get(ctx, objKey, roleSecret)).To(Succeed())
		Expect(roleSecret.Type).To(Equal(corev1.SecretTypeBasicAuth))

		// CloudNativePG reports both applied.
		role.Status.Applied = new(true)
		Expect(k8sClient.Status().Update(ctx, role)).To(Succeed())
		db.Status.Applied = new(true)
		Expect(k8sClient.Status().Update(ctx, db)).To(Succeed())
		ready, err = r.upsertWoodpeckerDatabase(ctx, wp, git)
		Expect(err).NotTo(HaveOccurred())
		Expect(ready).To(BeTrue())
		dsn := &corev1.Secret{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: key.Name + "-db", Namespace: DEFAULT}, dsn)).To(Succeed())
		Expect(string(dsn.Data[woodpeckerDatasourceKey])).To(And(
			HavePrefix("postgres://"+pgName+":"),
			ContainSubstring("@"+giteaName+"-db-rw."+DEFAULT+".svc:5432/"+pgName),
			HaveSuffix("sslmode=require")))

		// The password is kept across reconciles.
		before := string(roleSecret.Data[corev1.BasicAuthPasswordKey])
		_, err = r.upsertWoodpeckerDatabase(ctx, wp, git)
		Expect(err).NotTo(HaveOccurred())
		Expect(k8sClient.Get(ctx, objKey, roleSecret)).To(Succeed())
		Expect(string(roleSecret.Data[corev1.BasicAuthPasswordKey])).To(Equal(before))

		Expect(k8sClient.Get(ctx, key, wp)).To(Succeed())
		wp.Finalizers = []string{woodpeckerFinalizer}
		Expect(r.finalizeWoodpecker(ctx, wp)).To(Succeed())
		for _, obj := range []client.Object{&cnpgv1.DatabaseRole{}, &cnpgv1.Database{}, &corev1.Secret{}} {
			err := k8sClient.Get(ctx, objKey, obj)
			if err == nil {
				// The API server keeps objects with CloudNativePG's own
				// finalizers until it runs; envtest has no CloudNativePG.
				Expect(obj.GetDeletionTimestamp()).NotTo(BeNil())
				continue
			}
			Expect(apierrors.IsNotFound(err)).To(BeTrue())
		}
	})

	It("keeps the forge's OAuth2 application and its credentials", func() {
		wp := newWoodpecker(hyperspikeiov1.WoodpeckerSpec{URL: "https://ci.example.com/", Instance: instance})
		Expect(k8sClient.Create(ctx, wp)).To(Succeed())
		name := woodpeckerOAuthName(wp)
		app := g.Oauth2{ID: 7, Name: name, ClientID: "cid", ClientSecret: "csecret",
			RedirectURIs: []string{"https://ci.example.com/authorize"}}
		f := newFakeGitea(map[string]fakeResponse{
			"GET /api/v1/user/applications/oauth2":  {http.StatusOK, []g.Oauth2{}},
			"POST /api/v1/user/applications/oauth2": {http.StatusCreated, app},
		})
		defer f.Close()
		h := &hclient.Client{Client: f.client()}
		r := reconciler()

		oauth, err := r.upsertWoodpeckerOAuth(ctx, wp, h)
		Expect(err).NotTo(HaveOccurred())
		Expect(oauth.clientID).To(Equal("cid"))
		Expect(wp.Status.OAuthApplicationID).To(Equal(int64(7)))
		w := f.writes()
		Expect(w).To(HaveLen(1))
		Expect(w[0].body).To(HaveKeyWithValue("redirect_uris", ConsistOf("https://ci.example.com/authorize")))
		Expect(w[0].body).To(HaveKeyWithValue("confidential_client", true))
		secret := &corev1.Secret{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: key.Name + "-oauth", Namespace: DEFAULT}, secret)).To(Succeed())
		Expect(secret.Data).To(HaveKeyWithValue(woodpeckerClientSecret, []byte("csecret")))
		Expect(secret.Annotations).To(HaveKeyWithValue(oauthApplicationIDAnnotation, "7"))

		// A matching application is left alone: an update would regenerate
		// its secret.
		shown := app
		shown.ClientSecret = ""
		same := newFakeGitea(map[string]fakeResponse{
			"GET /api/v1/user/applications/oauth2/7": {http.StatusOK, shown},
		})
		defer same.Close()
		held, err := r.upsertWoodpeckerOAuth(ctx, wp, &hclient.Client{Client: same.client()})
		Expect(err).NotTo(HaveOccurred())
		Expect(same.writes()).To(BeEmpty())
		Expect(held.clientSecret).To(Equal([]byte("csecret")))

		// A new url updates the redirect in place, which regenerates the
		// client secret; the new one is written to the Secret.
		moved := shown
		moved.RedirectURIs = []string{"https://old.example.com/authorize"}
		rotated := app
		rotated.ClientSecret = "csecret2"
		f2 := newFakeGitea(map[string]fakeResponse{
			"GET /api/v1/user/applications/oauth2/7":   {http.StatusOK, moved},
			"PATCH /api/v1/user/applications/oauth2/7": {http.StatusOK, rotated},
		})
		defer f2.Close()
		updated, err := r.upsertWoodpeckerOAuth(ctx, wp, &hclient.Client{Client: f2.client()})
		Expect(err).NotTo(HaveOccurred())
		Expect(f2.writes()).To(HaveLen(1))
		Expect(f2.writes()[0].route).To(Equal("PATCH /api/v1/user/applications/oauth2/7"))
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: key.Name + "-oauth", Namespace: DEFAULT}, secret)).To(Succeed())
		Expect(secret.Data).To(HaveKeyWithValue(woodpeckerClientSecret, []byte("csecret2")))
		Expect(updated.hash()).NotTo(Equal(held.hash()), "a new client secret rolls the server")

		// A Secret that lost its client secret, as when writing a new one
		// failed, gets one by updating the application, keeping its client
		// ID.
		delete(secret.Data, woodpeckerClientSecret)
		Expect(k8sClient.Update(ctx, secret)).To(Succeed())
		rotated.ClientSecret = "csecret3"
		lost := newFakeGitea(map[string]fakeResponse{
			"GET /api/v1/user/applications/oauth2/7":   {http.StatusOK, shown},
			"PATCH /api/v1/user/applications/oauth2/7": {http.StatusOK, rotated},
		})
		defer lost.Close()
		_, err = r.upsertWoodpeckerOAuth(ctx, wp, &hclient.Client{Client: lost.client()})
		Expect(err).NotTo(HaveOccurred())
		Expect(lost.writes()).To(HaveLen(1))
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: key.Name + "-oauth", Namespace: DEFAULT}, secret)).To(Succeed())
		Expect(secret.Data).To(HaveKeyWithValue(woodpeckerClientSecret, []byte("csecret3")))
		Expect(secret.Data).To(HaveKeyWithValue(woodpeckerClientKey, []byte("cid")))

		// Without the Secret, the application is replaced, since the forge
		// doesn't return its secret again.
		Expect(k8sClient.Delete(ctx, secret)).To(Succeed())
		f3 := newFakeGitea(map[string]fakeResponse{
			"GET /api/v1/user/applications/oauth2":      {http.StatusOK, []g.Oauth2{app}},
			"DELETE /api/v1/user/applications/oauth2/7": {http.StatusNoContent, nil},
			"POST /api/v1/user/applications/oauth2":     {http.StatusCreated, app},
		})
		defer f3.Close()
		_, err = r.upsertWoodpeckerOAuth(ctx, wp, &hclient.Client{Client: f3.client()})
		Expect(err).NotTo(HaveOccurred())
		writes := f3.writes()
		routes := make([]string, 0, len(writes))
		for _, w := range writes {
			routes = append(routes, w.route)
		}
		Expect(routes).To(Equal([]string{"DELETE /api/v1/user/applications/oauth2/7", "POST /api/v1/user/applications/oauth2"}))
	})

	It("configures the server through files, not its environment", func() {
		wp := newWoodpecker(hyperspikeiov1.WoodpeckerSpec{URL: testWoodpeckerURL, Admins: []string{"alice", "bob"}, Open: true})
		wp.Name = key.Name
		git := &hyperspikeiov1.Forge{ObjectMeta: metav1.ObjectMeta{Name: giteaName, Namespace: DEFAULT},
			Spec: hyperspikeiov1.ForgeSpec{Ingress: hyperspikeiov1.IngressSpec{Host: "git.wp.example"}}}
		tmpl := woodpeckerServerPod(wp, &woodpeckerForge{h: &hclient.Client{}, git: git, org: testOrgName}, woodpeckerOAuth{clientID: "cid"}, []byte("shared"), false)
		env := map[string]string{}
		for _, e := range tmpl.Spec.Containers[0].Env {
			Expect(e.ValueFrom).To(BeNil(), e.Name)
			env[e.Name] = e.Value
		}
		Expect(env).To(HaveKeyWithValue("WOODPECKER_HOST", testWoodpeckerURL))
		Expect(env).To(HaveKeyWithValue("WOODPECKER_ORGS", testOrgName))
		Expect(env).To(HaveKeyWithValue("WOODPECKER_ADMIN", "alice,bob"))
		Expect(env).To(HaveKeyWithValue("WOODPECKER_OPEN", "true"))
		Expect(env).To(HaveKeyWithValue("WOODPECKER_EXPERT_FORGE_OAUTH_HOST", "https://git.wp.example"))
		Expect(env).To(HaveKeyWithValue("WOODPECKER_DATABASE_DRIVER", "postgres"))
		for k, v := range env {
			if strings.HasSuffix(k, "_FILE") {
				Expect(v).To(HavePrefix(woodpeckerSecretsDir + "/"))
			}
		}
		Expect(tmpl.Labels).To(HaveKeyWithValue(roleLabel, roleWoodpecker))
		Expect(*tmpl.Spec.Containers[0].SecurityContext.ReadOnlyRootFilesystem).To(BeTrue())
	})

	It("serves TLS on the Ingress only for an https url", func() {
		wp := newWoodpecker(hyperspikeiov1.WoodpeckerSpec{URL: testWoodpeckerURL, Ingress: &hyperspikeiov1.WoodpeckerIngress{}})
		ing, err := woodpeckerIngress(wp)
		Expect(err).NotTo(HaveOccurred())
		Expect(ing.Spec.Rules[0].Host).To(Equal("ci.example.com"))
		Expect(ing.Spec.TLS).To(HaveLen(1))
		Expect(*ing.Spec.IngressClassName).To(Equal("nginx"))
		wp.Spec.URL = "http://ci.example.com"
		ing, err = woodpeckerIngress(wp)
		Expect(err).NotTo(HaveOccurred())
		Expect(ing.Spec.TLS).To(BeEmpty())
	})

	It("rejects a grpc spec without exactly one of ingress and gateway, or on url's host", func() {
		for grpc, msg := range map[*hyperspikeiov1.WoodpeckerGRPC]string{
			{Host: "grpc.example.com"}: "exactly one of ingress and gateway",
			{Host: "grpc.example.com", Ingress: &hyperspikeiov1.WoodpeckerGRPCIngress{},
				Gateway: &hyperspikeiov1.WoodpeckerGRPCGateway{ParentRefs: []gwv1.ParentReference{{Name: "gw"}}}}: "exactly one of ingress and gateway",
			{Host: "ci.example.com", Ingress: &hyperspikeiov1.WoodpeckerGRPCIngress{}}: "must differ from url's host",
		} {
			err := k8sClient.Create(ctx, newWoodpecker(hyperspikeiov1.WoodpeckerSpec{URL: testWoodpeckerURL, Instance: instance, GRPC: grpc}))
			Expect(err).To(MatchError(ContainSubstring(msg)))
		}
		// url's host is compared without its port and case.
		for _, url := range []string{"https://ci.example.com:8443", "https://CI.Example.com/"} {
			err := k8sClient.Create(ctx, newWoodpecker(hyperspikeiov1.WoodpeckerSpec{URL: url, Instance: instance,
				GRPC: &hyperspikeiov1.WoodpeckerGRPC{Host: "ci.example.com", Ingress: &hyperspikeiov1.WoodpeckerGRPCIngress{}}}))
			Expect(err).To(MatchError(ContainSubstring("must differ from url's host")), url)
		}
	})

	It("records an event each time GRPCReady changes", func() {
		rec := events.NewFakeRecorder(10)
		r := &WoodpeckerReconciler{Recorder: rec}
		wp := &hyperspikeiov1.Woodpecker{}
		pending := &gatewayReadiness{}
		pending.pending("CertificatePending", "waiting for the certificate")
		r.setGRPCCondition(wp, pending, "")
		r.setGRPCCondition(wp, pending, "")
		r.setGRPCCondition(wp, &gatewayReadiness{}, "the Ingress serves it")
		Expect(rec.Events).To(HaveLen(2))
		Expect(<-rec.Events).To(HavePrefix("Warning CertificatePending"))
		Expect(<-rec.Events).To(HavePrefix("Normal " + reasonSynced))
		Expect(meta.IsStatusConditionTrue(wp.Status.Conditions, conditionGRPCReady)).To(BeTrue())
	})

	It("exposes gRPC through an Ingress or a GRPCRoute, and removes them when dropped", func() {
		const host = "grpc.ci.example.com"
		wp := newWoodpecker(hyperspikeiov1.WoodpeckerSpec{URL: testWoodpeckerURL, Instance: instance,
			GRPC: &hyperspikeiov1.WoodpeckerGRPC{Host: host, Ingress: &hyperspikeiov1.WoodpeckerGRPCIngress{
				Annotations: map[string]string{"example.com/a": "b"}},
				Certificate: &hyperspikeiov1.CertificateIssuerSpec{Issuer: "acme"}}})
		Expect(k8sClient.Create(ctx, wp)).To(Succeed())
		git := &hyperspikeiov1.Forge{Spec: hyperspikeiov1.ForgeSpec{CertIssuer: "selfsigned"}}
		r := reconciler()
		grpcKey := types.NamespacedName{Name: key.Name + "-grpc", Namespace: DEFAULT}
		certKey := types.NamespacedName{Name: key.Name + "-grpc-tls", Namespace: DEFAULT}
		DeferCleanup(func() {
			cleanup(ctx, &netv1.Ingress{ObjectMeta: metav1.ObjectMeta{Name: grpcKey.Name, Namespace: DEFAULT}})
			cleanup(ctx, &gwv1.GRPCRoute{ObjectMeta: metav1.ObjectMeta{Name: grpcKey.Name, Namespace: DEFAULT}})
			cleanup(ctx, &certv1.Certificate{ObjectMeta: metav1.ObjectMeta{Name: certKey.Name, Namespace: DEFAULT}})
			cleanup(ctx, &gwv1.ReferenceGrant{ObjectMeta: metav1.ObjectMeta{Name: certKey.Name, Namespace: DEFAULT}})
		})

		Expect(r.upsertWoodpeckerGRPC(ctx, wp, git)).To(Succeed())
		Expect(wp.Status.ExternalGRPCAddress).To(Equal(host + ":443"))
		ing := &netv1.Ingress{}
		Expect(k8sClient.Get(ctx, grpcKey, ing)).To(Succeed())
		Expect(ing.Annotations).To(HaveKeyWithValue(nginxBackendProtocol, "GRPC"))
		Expect(ing.Annotations).To(HaveKeyWithValue("example.com/a", "b"))
		Expect(ing.Spec.Rules[0].Host).To(Equal(host))
		Expect(ing.Spec.Rules[0].HTTP.Paths[0].Backend.Service.Port.Name).To(Equal("grpc"))
		Expect(ing.Spec.TLS).To(ConsistOf(netv1.IngressTLS{Hosts: []string{host}, SecretName: certKey.Name}))
		cert := &certv1.Certificate{}
		Expect(k8sClient.Get(ctx, certKey, cert)).To(Succeed())
		Expect(cert.Spec.DNSNames).To(ConsistOf(host))
		Expect(cert.Spec.IssuerRef.Name).To(Equal("acme"))
		// The Certificate isn't issued in envtest.
		c := meta.FindStatusCondition(wp.Status.Conditions, conditionGRPCReady)
		Expect(c).NotTo(BeNil())
		Expect(c.Reason).To(Equal("CertificatePending"))

		// To a Gateway in another namespace: the Ingress goes, and the
		// Gateway may read the certificate.
		Expect(k8sClient.Get(ctx, key, wp)).To(Succeed())
		ns := gwv1.Namespace("gateways")
		wp.Spec.GRPC.Ingress = nil
		wp.Spec.GRPC.Gateway = &hyperspikeiov1.WoodpeckerGRPCGateway{
			ParentRefs: []gwv1.ParentReference{{Name: "public", Namespace: &ns, SectionName: new(gwv1.SectionName("https"))}}}
		Expect(k8sClient.Update(ctx, wp)).To(Succeed())
		Expect(r.upsertWoodpeckerGRPC(ctx, wp, git)).To(Succeed())
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, grpcKey, &netv1.Ingress{}))).To(BeTrue())
		route := &gwv1.GRPCRoute{}
		Expect(k8sClient.Get(ctx, grpcKey, route)).To(Succeed())
		Expect(route.Spec.Hostnames).To(ConsistOf(gwv1.Hostname(host)))
		Expect(route.Spec.Rules[0].BackendRefs[0].Name).To(BeEquivalentTo(key.Name))
		Expect(*route.Spec.Rules[0].BackendRefs[0].Port).To(BeEquivalentTo(woodpeckerGRPCPort))
		grant := &gwv1.ReferenceGrant{}
		Expect(k8sClient.Get(ctx, certKey, grant)).To(Succeed())
		Expect(grant.Spec.From).To(ConsistOf(HaveField("Namespace", ns)))
		Expect(*grant.Spec.To[0].Name).To(BeEquivalentTo(certKey.Name))
		// Reconciling again changes nothing: the route compares equal
		// once the API server has defaulted it.
		rv := route.ResourceVersion
		Expect(r.upsertWoodpeckerGRPC(ctx, wp, git)).To(Succeed())
		Expect(k8sClient.Get(ctx, grpcKey, route)).To(Succeed())
		Expect(route.ResourceVersion).To(Equal(rv))

		Expect(k8sClient.Get(ctx, key, wp)).To(Succeed())
		wp.Spec.GRPC = nil
		Expect(k8sClient.Update(ctx, wp)).To(Succeed())
		Expect(r.upsertWoodpeckerGRPC(ctx, wp, git)).To(Succeed())
		for _, obj := range []client.Object{&gwv1.GRPCRoute{ObjectMeta: metav1.ObjectMeta{Name: grpcKey.Name, Namespace: DEFAULT}},
			&certv1.Certificate{ObjectMeta: metav1.ObjectMeta{Name: certKey.Name, Namespace: DEFAULT}},
			&gwv1.ReferenceGrant{ObjectMeta: metav1.ObjectMeta{Name: certKey.Name, Namespace: DEFAULT}}} {
			Expect(apierrors.IsNotFound(k8sClient.Get(ctx, client.ObjectKeyFromObject(obj), obj))).To(BeTrue(), "%T is deleted", obj)
		}
		Expect(meta.FindStatusCondition(wp.Status.Conditions, conditionGRPCReady)).To(BeNil())
		Expect(wp.Status.ExternalGRPCAddress).To(BeEmpty())
	})
})

var _ = Describe("WoodpeckerAgent", func() {
	ctx := context.Background()
	key := types.NamespacedName{Name: "agents", Namespace: DEFAULT}
	const pipelines = "wp-pipelines"
	tokenRef := corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: "agent-token"}, Key: runnerTokenKey}
	reconciler := func() *WoodpeckerAgentReconciler {
		return &WoodpeckerAgentReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: events.NewFakeRecorder(100)}
	}

	// allowPipelines sets the pipeline namespace's list of the namespaces
	// whose agents may run pipelines in it.
	allowPipelines := func(namespaces string) {
		ns := &corev1.Namespace{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: pipelines}, ns)).To(Succeed())
		ns.Annotations = map[string]string{woodpeckerPipelinesAnnotation: namespaces}
		Expect(k8sClient.Update(ctx, ns)).To(Succeed())
	}

	BeforeEach(func() {
		ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: pipelines}}
		Expect(client.IgnoreAlreadyExists(k8sClient.Create(ctx, ns))).To(Succeed())
		allowPipelines("")
	})
	AfterEach(func() {
		cleanup(ctx, &hyperspikeiov1.WoodpeckerAgent{ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace}})
		cleanup(ctx, &hyperspikeiov1.Woodpecker{ObjectMeta: metav1.ObjectMeta{Name: "ci", Namespace: DEFAULT}})
		cleanup(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: tokenRef.Name, Namespace: DEFAULT}})
		cleanup(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "ci-agent", Namespace: DEFAULT}})
		cleanup(ctx, &appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: DEFAULT}})
		for _, ns := range []string{DEFAULT, pipelines} {
			Expect(k8sClient.DeleteAllOf(ctx, &rbacv1.Role{}, client.InNamespace(ns), client.HasLabels{woodpeckerAgentOwnerLabel})).To(Succeed())
			Expect(k8sClient.DeleteAllOf(ctx, &rbacv1.RoleBinding{}, client.InNamespace(ns), client.HasLabels{woodpeckerAgentOwnerLabel})).To(Succeed())
		}
	})

	It("validates its spec", func() {
		server := &hyperspikeiov1.WoodpeckerServer{Address: "grpc.example.com:443", TokenSecretRef: tokenRef}
		for spec, msg := range map[*hyperspikeiov1.WoodpeckerAgentSpec]string{
			{}: "exactly one of woodpecker and server",
			{Server: server, Woodpecker: &hyperspikeiov1.WoodpeckerRef{Name: "ci"}}: "exactly one of woodpecker and server",
			{Server: server, Replicas: new(int32(2))}:                               "at most one replica",
			{Server: &hyperspikeiov1.WoodpeckerServer{Address: "grpc.example.com:443", TokenSecretRef: tokenRef,
				CASecretRef: &tokenRef}}: "caSecretRef needs secure",
		} {
			err := k8sClient.Create(ctx, &hyperspikeiov1.WoodpeckerAgent{
				ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace}, Spec: *spec})
			Expect(err).To(MatchError(ContainSubstring(msg)))
		}
	})

	It("runs agents against a remote server, with pipeline RBAC in another namespace", func() {
		Expect(k8sClient.Create(ctx, &hyperspikeiov1.WoodpeckerAgent{
			ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace},
			Spec: hyperspikeiov1.WoodpeckerAgentSpec{
				Server:       &hyperspikeiov1.WoodpeckerServer{Address: "grpc.example.com:443", TokenSecretRef: tokenRef, Secure: true},
				Labels:       map[string]string{"zone": "b", "cluster": "east"},
				MaxWorkflows: new(int32(3)),
				Pipelines:    &hyperspikeiov1.WoodpeckerPipelines{Namespace: pipelines, ReadWriteMany: new(false)},
			},
		})).To(Succeed())
		r := reconciler()
		res, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: key})
		agent := &hyperspikeiov1.WoodpeckerAgent{}
		Expect(k8sClient.Get(ctx, key, agent)).To(Succeed())
		expectWaiting(res, err, agent.Status.Conditions, "SecretNotFound")

		Expect(k8sClient.Create(ctx, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: tokenRef.Name, Namespace: DEFAULT},
			Data:       map[string][]byte{runnerTokenKey: []byte("t")},
		})).To(Succeed())
		// Another namespace has to let the agents' namespace in.
		res, err = r.Reconcile(ctx, reconcile.Request{NamespacedName: key})
		Expect(err).NotTo(HaveOccurred())
		Expect(res.RequeueAfter).NotTo(BeZero())
		Expect(k8sClient.Get(ctx, key, agent)).To(Succeed())
		Expect(meta.FindStatusCondition(agent.Status.Conditions, conditionReady).Reason).To(Equal("PipelineNamespaceNotAllowed"))
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, types.NamespacedName{Name: pipelineRBACName(agent), Namespace: pipelines},
			&rbacv1.Role{}))).To(BeTrue())

		allowPipelines("other, " + DEFAULT)
		_, err = r.Reconcile(ctx, reconcile.Request{NamespacedName: key})
		Expect(err).NotTo(HaveOccurred())
		Expect(k8sClient.Get(ctx, key, agent)).To(Succeed())
		Expect(meta.IsStatusConditionTrue(agent.Status.Conditions, conditionReady)).To(BeTrue())

		sts := &appsv1.StatefulSet{}
		Expect(k8sClient.Get(ctx, key, sts)).To(Succeed())
		env := map[string]string{}
		for _, e := range sts.Spec.Template.Spec.Containers[0].Env {
			env[e.Name] = e.Value
		}
		Expect(env).To(HaveKeyWithValue("WOODPECKER_SERVER", "grpc.example.com:443"))
		Expect(env).To(HaveKeyWithValue("WOODPECKER_GRPC_SECURE", "true"))
		Expect(env).To(HaveKeyWithValue("WOODPECKER_GRPC_SKIP_VERIFY", "false"))
		Expect(env).To(HaveKeyWithValue("WOODPECKER_AGENT_LABELS", "cluster=east,zone=b"))
		Expect(env).To(HaveKeyWithValue("WOODPECKER_MAX_WORKFLOWS", "3"))
		Expect(env).To(HaveKeyWithValue("WOODPECKER_BACKEND_K8S_NAMESPACE", pipelines))
		Expect(env).To(HaveKeyWithValue("WOODPECKER_BACKEND_K8S_STORAGE_RWX", "false"))
		Expect(sts.Spec.Template.Spec.Volumes).To(ContainElement(HaveField("Secret.SecretName", tokenRef.Name)))
		// Stateless agents: no agent.conf, so no volume.
		Expect(sts.Spec.Template.Spec.Containers[0].Args).To(Equal([]string{"--agent-config="}))
		Expect(env).NotTo(HaveKey("WOODPECKER_AGENT_CONFIG_FILE"))
		Expect(sts.Spec.VolumeClaimTemplates).To(BeEmpty())
		Expect(env).To(HaveKeyWithValue("WOODPECKER_BACKEND_K8S_POD_LABELS", MatchJSON(
			`{"`+woodpeckerAgentOwnerLabel+`":"`+agentOwner(agent)+`","`+woodpeckerAgentPodLabel+`":"$(POD_UID)"}`)))

		name := pipelineRBACName(agent)
		role := &rbacv1.Role{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: pipelines}, role)).To(Succeed())
		Expect(role.Rules).To(Equal(woodpeckerPipelineRules()))
		rb := &rbacv1.RoleBinding{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: pipelines}, rb)).To(Succeed())
		Expect(rb.Subjects).To(ConsistOf(rbacv1.Subject{Kind: "ServiceAccount", Name: key.Name, Namespace: DEFAULT}))
		Expect(sts.Spec.Template.Annotations).To(HaveKeyWithValue(woodpeckerAgentSecretHash, shortHash([]byte("t"))))

		// Withdrawing the consent takes the rights away.
		allowPipelines("other")
		_, err = r.Reconcile(ctx, reconcile.Request{NamespacedName: key})
		Expect(err).NotTo(HaveOccurred())
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: pipelines}, &rbacv1.Role{}))).To(BeTrue())
		allowPipelines("*")
		_, err = r.Reconcile(ctx, reconcile.Request{NamespacedName: key})
		Expect(err).NotTo(HaveOccurred())
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: pipelines}, role)).To(Succeed())

		Expect(k8sClient.Delete(ctx, agent)).To(Succeed())
		_, err = r.Reconcile(ctx, reconcile.Request{NamespacedName: key})
		Expect(err).NotTo(HaveOccurred())
		err = k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: pipelines}, &rbacv1.Role{})
		Expect(apierrors.IsNotFound(err)).To(BeTrue())
	})

	It("replaces a StatefulSet that kept agent.conf on a volume", func() {
		Expect(k8sClient.Create(ctx, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: tokenRef.Name, Namespace: DEFAULT},
			Data:       map[string][]byte{runnerTokenKey: []byte("t")},
		})).To(Succeed())
		agent := &hyperspikeiov1.WoodpeckerAgent{
			ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace},
			Spec: hyperspikeiov1.WoodpeckerAgentSpec{
				Server: &hyperspikeiov1.WoodpeckerServer{Address: "grpc.example.com:443", TokenSecretRef: tokenRef},
			},
		}
		Expect(k8sClient.Create(ctx, agent)).To(Succeed())
		l := woodpeckerLabels(key.Name)
		old := &appsv1.StatefulSet{
			ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace, Labels: l},
			Spec: appsv1.StatefulSetSpec{
				Selector: &metav1.LabelSelector{MatchLabels: l},
				VolumeClaimTemplates: []corev1.PersistentVolumeClaim{{
					ObjectMeta: metav1.ObjectMeta{Name: dataVolume},
					Spec: corev1.PersistentVolumeClaimSpec{
						AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
						Resources: corev1.VolumeResourceRequirements{
							Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("64Mi")}},
					},
				}},
				Template: corev1.PodTemplateSpec{
					ObjectMeta: metav1.ObjectMeta{Labels: l},
					Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "agent", Image: woodpeckerAgentImage}}},
				},
			},
		}
		Expect(k8sClient.Create(ctx, old)).To(Succeed())

		r := reconciler()
		_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: key})
		Expect(err).NotTo(HaveOccurred())
		sts := &appsv1.StatefulSet{}
		err = k8sClient.Get(ctx, key, sts)
		Expect(apierrors.IsNotFound(err) || !sts.DeletionTimestamp.IsZero()).To(BeTrue(), "the old StatefulSet is deleted")
		Expect(k8sClient.Get(ctx, key, agent)).To(Succeed())
		ready := meta.FindStatusCondition(agent.Status.Conditions, conditionReady)
		Expect(ready).NotTo(BeNil())
		Expect(ready.Status).To(Equal(metav1.ConditionFalse))
		Expect(ready.Reason).To(Equal("Replacing"))

		cleanup(ctx, &appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: DEFAULT}})
		_, err = r.Reconcile(ctx, reconcile.Request{NamespacedName: key})
		Expect(err).NotTo(HaveOccurred())
		Expect(k8sClient.Get(ctx, key, sts)).To(Succeed())
		Expect(sts.Spec.VolumeClaimTemplates).To(BeEmpty())
	})

	It("deletes what agents that are gone left in the pipeline namespace", func() {
		agent := &hyperspikeiov1.WoodpeckerAgent{
			ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace},
			Spec:       hyperspikeiov1.WoodpeckerAgentSpec{Pipelines: &hyperspikeiov1.WoodpeckerPipelines{Namespace: pipelines}},
		}
		container := []corev1.Container{{Name: "c", Image: "busybox"}}
		live := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: key.Name + "-0", Namespace: DEFAULT, Labels: woodpeckerLabels(key.Name)},
			Spec:       corev1.PodSpec{Containers: container},
		}
		Expect(k8sClient.Create(ctx, live)).To(Succeed())
		DeferCleanup(func() { cleanup(ctx, live) })

		step := func(name, agentUID, task string, extra func(*corev1.Pod)) *corev1.Pod {
			p := &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: pipelines, Labels: map[string]string{
					woodpeckerAgentOwnerLabel: agentOwner(agent),
					woodpeckerAgentPodLabel:   agentUID,
					woodpeckerTaskUUIDLabel:   task,
				}},
				Spec: corev1.PodSpec{Containers: container},
			}
			if extra != nil {
				extra(p)
			}
			Expect(k8sClient.Create(ctx, p)).To(Succeed())
			return p
		}
		obj := func(o client.Object) client.Object {
			o.SetNamespace(pipelines)
			Expect(k8sClient.Create(ctx, o)).To(Succeed())
			return o
		}
		svc := func(name string) *corev1.Service {
			return &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: corev1.ServiceSpec{
				ClusterIP: "None", Ports: []corev1.ServicePort{{Port: 80}}}}
		}

		pvc := func(name string) *corev1.PersistentVolumeClaim {
			return &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: corev1.PersistentVolumeClaimSpec{
				AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
				Resources:   corev1.VolumeResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("1Gi")}},
			}}
		}
		mount := func(claims ...string) func(*corev1.Pod) {
			return func(p *corev1.Pod) {
				for _, c := range claims {
					p.Spec.Volumes = append(p.Spec.Volumes, corev1.Volume{Name: c, VolumeSource: corev1.VolumeSource{
						PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: c}}})
				}
			}
		}
		// Workflow volumes, wp-<ulid>-<workflow ID>-default.
		const volA, volB = "wp-01jd2x8k4m5n6p7q8r9s0t1v2w-a-default", "wp-01jd2x8k4m5n6p7q8r9s0t1v2w-b-default"

		// Task "a" has steps on the live agent and on a dead one, as when
		// a retried workflow reuses its names: its headless Service and
		// volume stay. Task "b" was only on the dead one. "cache" is a
		// user's claim a step mounts.
		kept := step("wp-live", string(live.UID), "a", mount(volA))
		obj(svc(woodpeckerHeadlessServiceName + "a"))
		keptVolA := obj(pvc(volA))
		cache := obj(pvc("cache"))
		gone := []client.Object{
			step("wp-dead-a", "dead-uid", "a", mount(volA)),
			step("wp-dead-b", "dead-uid", "b", func(p *corev1.Pod) {
				p.Labels[woodpeckerServiceLabel] = "wp-svc-b-db"
				mount(volB, "cache")(p)
				p.Spec.Volumes = append(p.Spec.Volumes, []corev1.Volume{
					{Name: "s", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: "wp-dead-b-step-secret"}}},
					{Name: "u", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: "users-own"}}},
				}...)
				p.Spec.ImagePullSecrets = []corev1.LocalObjectReference{{Name: "wp-dead-b"}}
			}),
			obj(svc(woodpeckerHeadlessServiceName + "b")),
			obj(svc("wp-svc-b-db")),
			obj(&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "wp-dead-b-step-secret"}}),
			obj(&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "wp-dead-b"}}),
			obj(pvc(volB)),
		}
		usersOwn := obj(&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "users-own"}})
		DeferCleanup(func() {
			for _, o := range append(gone, kept, usersOwn, keptVolA, cache, &corev1.Service{ObjectMeta: metav1.ObjectMeta{
				Name: woodpeckerHeadlessServiceName + "a", Namespace: pipelines}}) {
				cleanup(ctx, o)
			}
		})

		r := reconciler()
		Expect(r.collectLeftovers(ctx, agent)).To(Succeed())
		deleted := func(o client.Object) bool {
			err := k8sClient.Get(ctx, client.ObjectKeyFromObject(o), o)
			// A volume's protection finalizer holds it while terminating.
			return apierrors.IsNotFound(err) || (err == nil && !o.GetDeletionTimestamp().IsZero())
		}
		for _, o := range gone {
			Expect(deleted(o)).To(BeTrue(), "%T %s is deleted", o, o.GetName())
		}
		for _, o := range []client.Object{kept, usersOwn, keptVolA, cache, &corev1.Service{ObjectMeta: metav1.ObjectMeta{
			Name: woodpeckerHeadlessServiceName + "a", Namespace: pipelines}}} {
			Expect(deleted(o)).To(BeFalse(), "%T %s is kept", o, o.GetName())
		}

		// A WoodpeckerAgent being deleted takes everything its agents started.
		agent.DeletionTimestamp = &metav1.Time{Time: time.Now()}
		Expect(r.collectLeftovers(ctx, agent)).To(Succeed())
		Expect(deleted(kept)).To(BeTrue())
		Expect(deleted(keptVolA)).To(BeTrue())
		Expect(deleted(cache)).To(BeFalse(), "a user's claim is kept")
	})

	It("tells Woodpecker's workflow volumes from users' claims", func() {
		const ulid = "01jd2x8k4m5n6p7q8r9s0t1v2w"
		Expect(isWorkflowVolume("wp-"+ulid+"-42-default", "42")).To(BeTrue())
		Expect(isWorkflowVolume("wp-"+ulid+"-ab-default", "AB")).To(BeTrue())
		for _, claim := range []string{"cache", "wp-cache-42-default", "wp-" + ulid + "-43-default", "wp-" + ulid + "-42-data",
			"wp-" + strings.ToUpper(ulid) + "-42-default", "wp-x" + ulid + "-42-default"} {
			Expect(isWorkflowVolume(claim, "42")).To(BeFalse(), claim)
		}
		Expect(isWorkflowVolume("wp-"+ulid+"--default", "")).To(BeFalse())
	})

	It("registers with a managed Woodpecker through its agent secret", func() {
		wp := &hyperspikeiov1.Woodpecker{ObjectMeta: metav1.ObjectMeta{Name: "ci", Namespace: DEFAULT},
			Spec: hyperspikeiov1.WoodpeckerSpec{URL: testWoodpeckerURL, Instance: &hyperspikeiov1.InstanceType{Name: "git"}}}
		Expect(k8sClient.Create(ctx, wp)).To(Succeed())
		Expect(k8sClient.Create(ctx, &hyperspikeiov1.WoodpeckerAgent{
			ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace},
			Spec:       hyperspikeiov1.WoodpeckerAgentSpec{Woodpecker: &hyperspikeiov1.WoodpeckerRef{Name: "ci"}},
		})).To(Succeed())
		r := reconciler()
		res, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: key})
		agent := &hyperspikeiov1.WoodpeckerAgent{}
		Expect(k8sClient.Get(ctx, key, agent)).To(Succeed())
		expectWaiting(res, err, agent.Status.Conditions, "WoodpeckerNotReady")

		Expect(k8sClient.Create(ctx, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "ci-agent", Namespace: DEFAULT},
			Data:       map[string][]byte{woodpeckerAgentSecretKey: []byte("shared")},
		})).To(Succeed())
		wp.Status.GRPCAddress = "ci.default.svc:9000"
		wp.Status.AgentSecretName = "ci-agent"
		Expect(k8sClient.Status().Update(ctx, wp)).To(Succeed())
		_, err = r.Reconcile(ctx, reconcile.Request{NamespacedName: key})
		Expect(err).NotTo(HaveOccurred())

		copied := &corev1.Secret{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: key.Name + "-secret", Namespace: DEFAULT}, copied)).To(Succeed())
		Expect(copied.Data).To(HaveKeyWithValue(woodpeckerAgentSecretKey, []byte("shared")))
		Expect(k8sClient.Get(ctx, key, agent)).To(Succeed())
		Expect(agent.Status.Server).To(Equal("ci.default.svc:9000"))
	})
})
