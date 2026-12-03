package main

import (
	"crypto/tls"
	"os"
	"path/filepath"
	"testing"

	certutil "k8s.io/client-go/util/cert"
)

func TestMetricsOptionsSelfSigned(t *testing.T) {
	opts, watcher, err := metricsOptions(metricsConfig{addr: ":8443", secure: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if watcher != nil {
		t.Error("watcher without a certificate path")
	}
	if !opts.SecureServing || opts.FilterProvider == nil {
		t.Error("secure metrics should use HTTPS with authn/authz")
	}
}

func TestMetricsOptionsInsecure(t *testing.T) {
	opts, watcher, err := metricsOptions(metricsConfig{addr: ":8080"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if watcher != nil || opts.SecureServing || opts.FilterProvider != nil {
		t.Error("plain HTTP metrics should have no certificate or filter")
	}
}

func TestMetricsOptionsInsecureRejectsCertPath(t *testing.T) {
	_, _, err := metricsOptions(metricsConfig{
		addr: ":8080", certPath: t.TempDir(), certName: "tls.crt", keyName: "tls.key",
	}, nil)
	if err == nil {
		t.Error("a certificate path with plain HTTP metrics should be an error")
	}
}

func TestMetricsOptionsMissingCertificate(t *testing.T) {
	_, _, err := metricsOptions(metricsConfig{
		addr: ":8443", secure: true, certPath: t.TempDir(), certName: "tls.crt", keyName: "tls.key",
	}, nil)
	if err == nil {
		t.Error("a missing certificate should be an error")
	}
}

func TestMetricsOptionsCertificate(t *testing.T) {
	dir := t.TempDir()
	cert, key, err := certutil.GenerateSelfSignedCertKey("metrics", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "tls.crt"), cert, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "tls.key"), key, 0o600); err != nil {
		t.Fatal(err)
	}

	base := []func(*tls.Config){func(c *tls.Config) { c.NextProtos = []string{"http/1.1"} }}
	opts, watcher, err := metricsOptions(metricsConfig{
		addr: ":8443", secure: true, certPath: dir, certName: "tls.crt", keyName: "tls.key",
	}, base)
	if err != nil {
		t.Fatal(err)
	}
	if watcher == nil {
		t.Fatal("no certificate watcher")
	}
	if len(base) != 1 {
		t.Error("the caller's TLS options were modified")
	}
	c := &tls.Config{}
	for _, o := range opts.TLSOpts {
		o(c)
	}
	if c.GetCertificate == nil || len(c.NextProtos) != 1 {
		t.Fatalf("TLS options not applied: %+v", c)
	}
	got, err := c.GetCertificate(&tls.ClientHelloInfo{})
	if err != nil || got == nil {
		t.Fatalf("GetCertificate: %v, %v", got, err)
	}
}
