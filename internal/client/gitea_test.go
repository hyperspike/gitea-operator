/*
Copyright 2026.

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

package client

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	certv1 "github.com/cert-manager/cert-manager/pkg/apis/certmanager/v1"
	cmetav1 "github.com/cert-manager/cert-manager/pkg/apis/meta/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	rclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	hyperv1 "hyperspike.io/forge-operator/api/v1"
)

const (
	testNS    = "forge"
	testName  = "git"
	testToken = "tkn"
	tlsSecret = "git-tls"
)

// forgeServer is a TLS server answering the version call Build makes, and
// recording the Authorization header of each request.
type forgeServer struct {
	*httptest.Server
	mu    sync.Mutex
	auths []string
}

func newForgeServer(t *testing.T) *forgeServer {
	t.Helper()
	f := &forgeServer{}
	f.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.auths = append(f.auths, r.Header.Get("Authorization"))
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"version":"1.26.2"}`))
	}))
	t.Cleanup(f.Close)
	return f
}

// caPEM is the PEM of the server's self-signed certificate, which is its
// own CA.
func (f *forgeServer) caPEM() []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: f.Certificate().Raw})
}

// otherCA is the PEM of a CA that didn't sign the server's certificate.
// Every httptest server shares one certificate, so it is generated.
func otherCA(t *testing.T) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "another CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		KeyUsage:              x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func (f *forgeServer) authorizations() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.auths...)
}

// useServer points ServiceURL at url for the test.
func useServer(t *testing.T, url string) {
	t.Helper()
	original := ServiceURL
	ServiceURL = func(*hyperv1.Forge) string { return url }
	t.Cleanup(func() { ServiceURL = original })
}

func testScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	s := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{clientgoscheme.AddToScheme, hyperv1.AddToScheme, certv1.AddToScheme} {
		if err := add(s); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

func instance(tlsOn, ready bool) *hyperv1.Forge {
	return &hyperv1.Forge{
		ObjectMeta: metav1.ObjectMeta{Name: testName, Namespace: testNS},
		Spec:       hyperv1.ForgeSpec{TLS: tlsOn},
		Status:     hyperv1.ForgeStatus{Ready: ready},
	}
}

func adminSecret() *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: testName + "-admin", Namespace: testNS},
		Data:       map[string][]byte{"token": []byte(testToken)},
	}
}

func certificate(ready bool) *certv1.Certificate {
	status := cmetav1.ConditionFalse
	if ready {
		status = cmetav1.ConditionTrue
	}
	return &certv1.Certificate{
		ObjectMeta: metav1.ObjectMeta{Name: testName, Namespace: testNS},
		Spec:       certv1.CertificateSpec{SecretName: tlsSecret},
		Status: certv1.CertificateStatus{Conditions: []certv1.CertificateCondition{
			{Type: certv1.CertificateConditionReady, Status: status},
		}},
	}
}

func tlsSecretWithCA(ca []byte) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: tlsSecret, Namespace: testNS},
		Data:       map[string][]byte{"ca.crt": ca},
	}
}

func build(t *testing.T, objs ...rclient.Object) (*Client, *hyperv1.Forge, error) {
	t.Helper()
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(objs...).Build()
	return Build(context.Background(), c, &hyperv1.InstanceType{Name: testName}, testNS)
}

func TestBuildTrustsTheInstanceCA(t *testing.T) {
	srv := newForgeServer(t)
	useServer(t, srv.URL)

	c, git, err := build(t, instance(true, true), adminSecret(), certificate(true), tlsSecretWithCA(srv.caPEM()))
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if c == nil || git == nil {
		t.Fatal("Build returned no client for a ready instance")
	}
	if got := srv.authorizations(); len(got) == 0 || got[0] != "token "+testToken {
		t.Errorf("Authorization headers = %q, want the admin token", got)
	}
}

func TestBuildRejectsAServerTheCADidntSign(t *testing.T) {
	srv := newForgeServer(t)
	useServer(t, srv.URL)

	_, _, err := build(t, instance(true, true), adminSecret(), certificate(true), tlsSecretWithCA(otherCA(t)))
	if err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Fatalf("Build error = %v, want a certificate verification error", err)
	}
}

// Until cert-manager has issued the certificate, Build reports the instance
// as not ready rather than failing, or connecting without its CA.
func TestBuildWaitsForTheCertificate(t *testing.T) {
	srv := newForgeServer(t)
	useServer(t, srv.URL)

	for name, objs := range map[string][]rclient.Object{
		"no Certificate":        {instance(true, true), adminSecret()},
		"Certificate not Ready": {instance(true, true), adminSecret(), certificate(false)},
		"no Secret yet":         {instance(true, true), adminSecret(), certificate(true)},
	} {
		t.Run(name, func(t *testing.T) {
			c, git, err := build(t, objs...)
			if err != nil || c != nil || git != nil {
				t.Fatalf("Build = %v, %v, %v; want nil, nil, nil", c, git, err)
			}
		})
	}
	if got := srv.authorizations(); len(got) != 0 {
		t.Errorf("Build reached the server %d times before the certificate was issued", len(got))
	}
}

func TestBuildWaitsForTheInstance(t *testing.T) {
	c, git, err := build(t, instance(false, false), adminSecret())
	if err != nil || c != nil || git != nil {
		t.Fatalf("Build = %v, %v, %v; want nil, nil, nil", c, git, err)
	}
}

func TestBuildNeedsTheAdminSecret(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(srv.Close)
	useServer(t, srv.URL)

	_, _, err := build(t, instance(false, true))
	if !apierrors.IsNotFound(err) {
		t.Fatalf("Build error = %v, want NotFound for the admin Secret", err)
	}
}

// A publicly trusted issuer, such as ACME, leaves ca.crt empty: the client
// then uses the system pool, with the default transport.
func TestHTTPClientUsesTheSystemPoolWithoutACA(t *testing.T) {
	if c := httpClient(context.Background(), []byte{}); c.Transport != nil {
		t.Errorf("httpClient with an empty CA has transport %T, want the default", c.Transport)
	}
	if c := httpClient(context.Background(), newForgeServer(t).caPEM()); c.Transport == nil {
		t.Error("httpClient with a CA has the default transport")
	}
}

func TestRequestHelpersSendTheToken(t *testing.T) {
	srv := newForgeServer(t)
	c := &Client{token: testToken, httpClient: srv.Client()}

	calls := map[string]func() (*http.Response, error){
		"Get":     func() (*http.Response, error) { return c.Get(srv.URL) },
		"GetJSON": func() (*http.Response, error) { return c.GetJSON(srv.URL) },
		"Post":    func() (*http.Response, error) { return c.Post(srv.URL, "application/json", strings.NewReader("{}")) },
		"Do": func() (*http.Response, error) {
			req, err := http.NewRequest(http.MethodGet, srv.URL, nil)
			if err != nil {
				return nil, err
			}
			return c.Do(req)
		},
	}
	for name, call := range calls {
		resp, err := call()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		_ = resp.Body.Close()
		auths := srv.authorizations()
		if got := auths[len(auths)-1]; got != "token "+testToken {
			t.Errorf("%s sent Authorization %q, want %q", name, got, "token "+testToken)
		}
	}
}

func connection(url string, ca bool) *hyperv1.InstanceType {
	conn := &hyperv1.GiteaConnection{
		URL: url + "/",
		TokenSecretRef: corev1.SecretKeySelector{
			LocalObjectReference: corev1.LocalObjectReference{Name: "external"}, Key: "token"},
	}
	if ca {
		conn.CASecretRef = &corev1.SecretKeySelector{
			LocalObjectReference: corev1.LocalObjectReference{Name: "external-ca"}, Key: "ca.crt"}
	}
	return &hyperv1.InstanceType{Connection: conn}
}

func buildConnection(t *testing.T, instance *hyperv1.InstanceType, objs ...rclient.Object) (*Client, *hyperv1.Forge, error) {
	t.Helper()
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(objs...).Build()
	return Build(context.Background(), c, instance, testNS)
}

func TestBuildConnectsWithTheTokenAndCA(t *testing.T) {
	f := newForgeServer(t)
	h, git, err := buildConnection(t, connection(f.URL, true),
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "external", Namespace: testNS},
			Data: map[string][]byte{"token": []byte(testToken)}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "external-ca", Namespace: testNS},
			Data: map[string][]byte{"ca.crt": f.caPEM()}},
	)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if git != nil {
		t.Errorf("a connection has no Gitea resource, got %v", git)
	}
	if h.URL() != f.URL {
		t.Errorf("URL() = %q, want %q without the trailing slash", h.URL(), f.URL)
	}
	if got := f.authorizations(); len(got) == 0 || got[0] != "token "+testToken {
		t.Errorf("the forge saw %v, want the connection's token", got)
	}
}

func TestBuildConnectionNeedsItsSecrets(t *testing.T) {
	f := newForgeServer(t)
	if _, _, err := buildConnection(t, connection(f.URL, false)); !apierrors.IsNotFound(err) {
		t.Errorf("no token Secret: got %v, want NotFound", err)
	}
	empty := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "external", Namespace: testNS},
		Data: map[string][]byte{"other": []byte("x")}}
	if _, _, err := buildConnection(t, connection(f.URL, false), empty); !apierrors.IsNotFound(err) {
		t.Errorf("no token key: got %v, want NotFound", err)
	}
}

func TestBuildConnectionRejectsAnUntrustedCertificate(t *testing.T) {
	f := newForgeServer(t)
	_, _, err := buildConnection(t, connection(f.URL, false),
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "external", Namespace: testNS},
			Data: map[string][]byte{"token": []byte(testToken)}})
	if err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Errorf("got %v, want an error reaching the forge", err)
	}
}
