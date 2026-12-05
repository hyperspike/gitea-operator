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

package main

import (
	"context"
	"crypto/tls"
	"flag"
	"os"

	// Import all Kubernetes client auth plugins (e.g. Azure, GCP, OIDC, etc.)
	// to ensure that exec-entrypoint and run can make use of them.
	_ "k8s.io/client-go/plugin/pkg/client/auth"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	"sigs.k8s.io/controller-runtime/pkg/webhook"

	certv1 "github.com/cert-manager/cert-manager/pkg/apis/certmanager/v1"
	cnpgv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	monitoringv1 "github.com/prometheus-operator/prometheus-operator/pkg/apis/monitoring/v1"
	zalandov1 "github.com/zalando/postgres-operator/pkg/apis/acid.zalan.do/v1"
	valkeyv1 "hyperspike.io/valkey-operator/api/v1"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"
	gwv1a2 "sigs.k8s.io/gateway-api/apis/v1alpha2"
	gwv1b1 "sigs.k8s.io/gateway-api/apis/v1beta1"

	hyperspikeiov1 "hyperspike.io/forge-operator/api/v1"
	hclient "hyperspike.io/forge-operator/internal/client"
	"hyperspike.io/forge-operator/internal/controller"
	"hyperspike.io/forge-operator/internal/crds"
	// +kubebuilder:scaffold:imports
)

var (
	scheme   = runtime.NewScheme()
	setupLog = ctrl.Log.WithName("setup")
)

func init() {
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))

	utilruntime.Must(apiextensionsv1.AddToScheme(scheme))
	utilruntime.Must(certv1.AddToScheme(scheme))
	utilruntime.Must(zalandov1.AddToScheme(scheme))
	utilruntime.Must(monitoringv1.AddToScheme(scheme))
	utilruntime.Must(hyperspikeiov1.AddToScheme(scheme))
	utilruntime.Must(cnpgv1.AddToScheme(scheme))
	utilruntime.Must(valkeyv1.AddToScheme(scheme))
	utilruntime.Must(gwv1.Install(scheme))
	utilruntime.Must(gwv1a2.Install(scheme))
	utilruntime.Must(gwv1b1.Install(scheme))
	// +kubebuilder:scaffold:scheme
}

func main() {
	var metricsAddr string
	var enableLeaderElection bool
	var probeAddr string
	var secureMetrics bool
	var metricsCertPath, metricsCertName, metricsCertKey string
	var enableHTTP2 bool
	var watchNamespaces string
	var eksClusterName, eksClusterRegion, issuer string
	var runnerWebhookAddr, runnerWebhookURL string
	var imageRegistry string
	flag.StringVar(&eksClusterName, "eks-cluster-name", os.Getenv("EKS_CLUSTER_NAME"),
		"The EKS cluster the operator runs in, for Gitea object storage using EKS Pod Identity.")
	flag.StringVar(&eksClusterRegion, "eks-cluster-region", os.Getenv("EKS_CLUSTER_REGION"),
		"The region of --eks-cluster-name. Empty means the bucket's region.")
	flag.StringVar(&hclient.AWS.PermissionsBoundary, "aws-permissions-boundary", os.Getenv("AWS_PERMISSIONS_BOUNDARY"),
		"The ARN of a managed policy to set as the permissions boundary of the IAM users and roles the "+
			"operator creates for Gitea object storage of type s3.")
	flag.StringVar(&issuer, "oidc-issuer", os.Getenv("OIDC_ISSUER"),
		"The cluster's service account token issuer, for Gitea object storage using IRSA. "+
			"Empty (the default) reads it from the API server.")
	flag.StringVar(&hclient.Azure.SubscriptionID, "azure-subscription-id", os.Getenv("AZURE_SUBSCRIPTION_ID"),
		"The Azure subscription that holds Gitea object storage of type azure.")
	flag.StringVar(&hclient.Azure.ResourceGroup, "azure-resource-group", os.Getenv("AZURE_RESOURCE_GROUP"),
		"The resource group the operator creates storage accounts in, for object storage of type azure.")
	flag.StringVar(&hclient.Azure.KeyVault, "azure-key-vault", os.Getenv("AZURE_KEY_VAULT_ID"),
		"The resource ID of the Key Vault the operator creates storage account keys in. It needs purge "+
			"protection. Not needed when every azure Gitea sets spec.objectStorage.kmsKey.")
	flag.StringVar(&hclient.Azure.EncryptionIdentity, "azure-encryption-identity",
		os.Getenv("AZURE_ENCRYPTION_IDENTITY_ID"),
		"The resource ID of the user-assigned managed identity storage accounts reach their Key Vault key with.")
	var azureSubnets, azureIPRanges string
	flag.StringVar(&azureSubnets, "azure-subnets", os.Getenv("AZURE_SUBNETS"),
		"Comma-separated resource IDs of the subnets, with the Microsoft.Storage service endpoint, that may "+
			"reach azure storage accounts; Gitea's nodes must be in one. Every other network is denied.")
	flag.StringVar(&azureIPRanges, "azure-ip-ranges", os.Getenv("AZURE_IP_RANGES"),
		"Comma-separated public IP addresses or CIDRs that may reach azure storage accounts, such as the "+
			"cluster's egress addresses, as well as --azure-subnets.")
	flag.StringVar(&watchNamespaces, "watch-namespaces", os.Getenv("WATCH_NAMESPACE"),
		"Comma-separated list of namespaces to watch. Empty (the default) watches all namespaces. "+
			"Defaults to the WATCH_NAMESPACE environment variable. When restricted, the cert-manager "+
			"namespace is always included.")
	flag.StringVar(&imageRegistry, "image-registry", os.Getenv("IMAGE_REGISTRY"),
		"Registry, with an optional path such as registry.internal/mirror, to pull the images the operator "+
			"deploys by default from, keeping their repository path and tag. Images set in a resource's spec "+
			"are used as given. Empty (the default) pulls from the upstream registries.")
	flag.StringVar(&metricsAddr, "metrics-bind-address", "0", "The address the metrics endpoint binds to. "+
		"Use :8443 for HTTPS or :8080 for HTTP. 0 (the default) disables the metrics server.")
	flag.StringVar(&probeAddr, "health-probe-bind-address", ":8081", "The address the probe endpoint binds to.")
	flag.BoolVar(&enableLeaderElection, "leader-elect", false,
		"Enable leader election for controller manager. "+
			"Enabling this will ensure there is only one active controller manager.")
	flag.BoolVar(&secureMetrics, "metrics-secure", true,
		"Serve the metrics endpoint over HTTPS, allowing only callers authorized to get /metrics. "+
			"Use --metrics-secure=false to serve it over plain HTTP to anyone.")
	flag.StringVar(&metricsCertPath, "metrics-cert-path", "",
		"The directory holding the metrics server's certificate, e.g. a mounted cert-manager Secret. "+
			"Empty (the default) serves a self-signed certificate generated in memory.")
	flag.StringVar(&metricsCertName, "metrics-cert-name", "tls.crt", "The certificate file in --metrics-cert-path.")
	flag.StringVar(&metricsCertKey, "metrics-cert-key", "tls.key", "The key file in --metrics-cert-path.")
	flag.StringVar(&runnerWebhookURL, "runner-webhook-url", os.Getenv("RUNNER_WEBHOOK_URL"),
		"The URL forges reach the operator's runner webhook at, such as "+
			"http://forge-operator-runner-webhook.forge-operator-system.svc:9444. "+
			"Set, Ephemeral org Runners get an org webhook that starts their pods as soon as a job is queued; managed Giteas "+
			"allow webhooks to its host. Empty, they only poll the queue.")
	flag.StringVar(&runnerWebhookAddr, "runner-webhook-bind-address", ":9444",
		"The address the runner webhook listens on, when --runner-webhook-url is set.")
	flag.BoolVar(&enableHTTP2, "enable-http2", false,
		"If set, HTTP/2 will be enabled for the metrics and webhook servers")
	// Production logging (JSON, info level) unless --zap-devel and the other
	// --zap-* flags say otherwise.
	opts := zap.Options{}
	opts.BindFlags(flag.CommandLine)
	flag.Parse()
	hclient.Azure.Subnets = splitList(azureSubnets)
	hclient.Azure.IPRanges = splitList(azureIPRanges)

	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&opts)))
	mustSetImageRegistry(imageRegistry)

	// if the enable-http2 flag is false (the default), http/2 should be disabled
	// due to its vulnerabilities. More specifically, disabling http/2 will
	// prevent from being vulnerable to the HTTP/2 Stream Cancellation and
	// Rapid Reset CVEs. For more information see:
	// - https://github.com/advisories/GHSA-qppj-fm5r-hxr3
	// - https://github.com/advisories/GHSA-4374-p667-p6c8
	disableHTTP2 := func(c *tls.Config) {
		setupLog.Info("disabling http/2")
		c.NextProtos = []string{"http/1.1"}
	}

	tlsOpts := []func(*tls.Config){}
	if !enableHTTP2 {
		tlsOpts = append(tlsOpts, disableHTTP2)
	}

	webhookServer := webhook.NewServer(webhook.Options{
		TLSOpts: tlsOpts,
	})

	defaultNamespaces := cacheNamespaces(watchNamespaces)
	if len(defaultNamespaces) == 0 {
		setupLog.Info("watching all namespaces")
	} else {
		setupLog.Info("watching restricted namespaces", "namespaces", watchNamespaces)
	}

	restConfig := ctrl.GetConfigOrDie()
	openShift, err := isOpenShift(restConfig)
	if err != nil {
		setupLog.Error(err, "unable to detect OpenShift; assuming it isn't")
	}
	setupLog.Info("platform", "openshift", openShift)
	if issuer == "" {
		if issuer, err = oidcIssuer(context.Background(), restConfig); err != nil {
			setupLog.Error(err, "unable to read the cluster's OIDC issuer; Gitea using IRSA will not reconcile")
		}
	}

	metricsOpts, metricsCertWatcher, err := metricsOptions(metricsConfig{
		addr:     metricsAddr,
		secure:   secureMetrics,
		certPath: metricsCertPath,
		certName: metricsCertName,
		keyName:  metricsCertKey,
	}, tlsOpts)
	if err != nil {
		setupLog.Error(err, "unable to load the metrics certificate", "path", metricsCertPath)
		os.Exit(1)
	}

	mgr, err := ctrl.NewManager(restConfig, ctrl.Options{
		Scheme:  scheme,
		Metrics: metricsOpts,
		Cache: controller.CacheOptions(cache.Options{
			DefaultNamespaces: defaultNamespaces,
		}),
		Client: client.Options{
			Cache: &client.CacheOptions{DisableFor: controller.UncachedObjects()},
		},
		WebhookServer:          webhookServer,
		HealthProbeBindAddress: probeAddr,
		LeaderElection:         enableLeaderElection,
		LeaderElectionID:       "2eaf144b.hyperspike.io",
		// Step down as soon as the manager stops, so the other replica takes
		// over without waiting out the lease. Safe because main exits as soon
		// as the manager stops.
		LeaderElectionReleaseOnCancel: true,
	})
	if err != nil {
		setupLog.Error(err, "unable to start manager")
		os.Exit(1)
	}
	if metricsCertWatcher != nil {
		if err := mgr.Add(metricsCertWatcher); err != nil {
			setupLog.Error(err, "unable to add the metrics certificate watcher")
			os.Exit(1)
		}
	}

	// The operator installs its own CRDs; the bundle and chart don't ship
	// them. They go in before the controllers are set up, which index and
	// watch the operator's kinds, so a cluster that never had them works.
	// A client without the cache, which hasn't started yet.
	crdClient, err := client.New(mgr.GetConfig(), client.Options{Scheme: scheme})
	if err != nil {
		setupLog.Error(err, "unable to create a client for CRDs")
		os.Exit(1)
	}
	crdCtx := ctrl.LoggerInto(context.Background(), setupLog)
	if err := crds.Apply(crdCtx, crdClient, controller.ReleaseVersion()); err != nil {
		setupLog.Error(err, "unable to apply CRDs")
		os.Exit(1)
	}

	var webhookHost string
	if runnerWebhookURL != "" {
		if webhookHost, err = controller.WebhookHost(runnerWebhookURL); err != nil {
			setupLog.Error(err, "invalid --runner-webhook-url")
			os.Exit(1)
		}
		if err := mgr.Add(&controller.RunnerWebhookServer{
			Client: mgr.GetClient(), Reader: mgr.GetAPIReader(), Addr: runnerWebhookAddr,
		}); err != nil {
			setupLog.Error(err, "unable to add the runner webhook server")
			os.Exit(1)
		}
	}
	forgeReconciler := &controller.ForgeReconciler{
		Client:             mgr.GetClient(),
		APIReader:          mgr.GetAPIReader(),
		Scheme:             mgr.GetScheme(),
		Recorder:           mgr.GetEventRecorder("forge-controller"),
		OpenShift:          openShift,
		OperatorNamespace:  operatorNamespace(),
		EKSClusterName:     eksClusterName,
		EKSClusterRegion:   eksClusterRegion,
		OIDCIssuer:         issuer,
		WebhookAllowedHost: webhookHost,
	}
	if err = forgeReconciler.SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "Forge")
		os.Exit(1)
	}
	if err = (&controller.GiteaReconciler{
		Client:    mgr.GetClient(),
		APIReader: mgr.GetAPIReader(),
		Recorder:  mgr.GetEventRecorder("gitea-controller"),
		Forge:     forgeReconciler,
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "Gitea")
		os.Exit(1)
	}
	if err = (&controller.UserReconciler{
		Client:   mgr.GetClient(),
		Scheme:   mgr.GetScheme(),
		Recorder: mgr.GetEventRecorder("gitea-user-controller"),
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "User")
		os.Exit(1)
	}
	if err = (&controller.OrgReconciler{
		Client:   mgr.GetClient(),
		Scheme:   mgr.GetScheme(),
		Recorder: mgr.GetEventRecorder("gitea-org-controller"),
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "Org")
		os.Exit(1)
	}
	if err = (&controller.RepoReconciler{
		Client: mgr.GetClient(),
		Scheme: mgr.GetScheme(),
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "Repo")
		os.Exit(1)
	}
	if err = (&controller.RunnerReconciler{
		Client:     mgr.GetClient(),
		Scheme:     mgr.GetScheme(),
		Recorder:   mgr.GetEventRecorder("gitea-runner-controller"),
		WebhookURL: runnerWebhookURL,
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "Runner")
		os.Exit(1)
	}
	if err = (&controller.WoodpeckerReconciler{
		Client:    mgr.GetClient(),
		Scheme:    mgr.GetScheme(),
		Recorder:  mgr.GetEventRecorder("gitea-woodpecker-controller"),
		OpenShift: openShift,
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "Woodpecker")
		os.Exit(1)
	}
	if err = (&controller.WoodpeckerAgentReconciler{
		Client:    mgr.GetClient(),
		Scheme:    mgr.GetScheme(),
		Recorder:  mgr.GetEventRecorder("gitea-woodpecker-agent-controller"),
		OpenShift: openShift,
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "WoodpeckerAgent")
		os.Exit(1)
	}
	if err = (&controller.AuthReconciler{
		Client: mgr.GetClient(),
		Scheme: mgr.GetScheme(),
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "Auth")
		os.Exit(1)
	}
	if err := (&controller.OAuthAppReconciler{
		Client:   mgr.GetClient(),
		Scheme:   mgr.GetScheme(),
		Recorder: mgr.GetEventRecorder("gitea-oauthapp-controller"),
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "OAuthApp")
		os.Exit(1)
	}
	if err := (&controller.MigrateRepoReconciler{
		Client:   mgr.GetClient(),
		Scheme:   mgr.GetScheme(),
		Recorder: mgr.GetEventRecorder("gitea-migraterepo-controller"),
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "MigrateRepo")
		os.Exit(1)
	}
	if err := (&controller.BackupReconciler{
		Client:   mgr.GetClient(),
		Scheme:   mgr.GetScheme(),
		Recorder: mgr.GetEventRecorder("gitea-backup-controller"),
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "Backup")
		os.Exit(1)
	}
	// +kubebuilder:scaffold:builder

	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		setupLog.Error(err, "unable to set up health check")
		os.Exit(1)
	}
	if err := mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		setupLog.Error(err, "unable to set up ready check")
		os.Exit(1)
	}

	setupLog.Info("starting manager")
	if err := mgr.Start(ctrl.SetupSignalHandler()); err != nil {
		setupLog.Error(err, "problem running manager")
		os.Exit(1)
	}
}

// mustSetImageRegistry applies --image-registry, exiting when it isn't a
// registry host and path.
func mustSetImageRegistry(registry string) {
	if err := controller.SetImageRegistry(registry); err != nil {
		setupLog.Error(err, "invalid --image-registry")
		os.Exit(1)
	}
}
