package main

import (
	"crypto/tls"
	"errors"
	"path/filepath"

	"sigs.k8s.io/controller-runtime/pkg/certwatcher"
	"sigs.k8s.io/controller-runtime/pkg/metrics/filters"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
)

// metricsConfig is how the manager serves /metrics.
type metricsConfig struct {
	// addr to bind; "0" turns the endpoint off.
	addr string
	// secure serves HTTPS, allowing only callers the API server authenticates
	// and authorizes to get /metrics (the metrics-reader ClusterRole); the
	// manager needs the metrics-auth ClusterRole to ask it.
	secure bool
	// certPath is a directory holding certName and keyName, e.g. a mounted
	// cert-manager Secret. Empty means a self-signed certificate generated in
	// memory.
	certPath, certName, keyName string
}

// metricsOptions builds the metrics server's options. With a certificate
// path it also returns the watcher that reloads the certificate when it
// is renewed; the caller adds it to the manager. A certificate that can't
// be read is an error rather than a silent fallback to a self-signed one,
// so a scraper that verifies the certificate doesn't start failing unnoticed;
// so is a certificate path given while serving plain HTTP.
func metricsOptions(
	cfg metricsConfig, tlsOpts []func(*tls.Config),
) (metricsserver.Options, *certwatcher.CertWatcher, error) {
	opts := metricsserver.Options{
		BindAddress:   cfg.addr,
		SecureServing: cfg.secure,
		TLSOpts:       tlsOpts,
	}
	if cfg.secure {
		opts.FilterProvider = filters.WithAuthenticationAndAuthorization
	}
	if !cfg.secure {
		if cfg.certPath != "" {
			return opts, nil, errors.New("--metrics-cert-path needs --metrics-secure")
		}
		return opts, nil, nil
	}
	if cfg.certPath == "" {
		return opts, nil, nil
	}
	watcher, err := certwatcher.New(
		filepath.Join(cfg.certPath, cfg.certName),
		filepath.Join(cfg.certPath, cfg.keyName),
	)
	if err != nil {
		return opts, nil, err
	}
	opts.TLSOpts = append(append([]func(*tls.Config){}, tlsOpts...), func(c *tls.Config) {
		c.GetCertificate = watcher.GetCertificate
	})
	return opts, watcher, nil
}
