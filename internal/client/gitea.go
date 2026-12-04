package client

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"code.gitea.io/sdk/gitea"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	rclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	certv1 "github.com/cert-manager/cert-manager/pkg/apis/certmanager/v1"
	cmetav1 "github.com/cert-manager/cert-manager/pkg/apis/meta/v1"
	hyperv1 "hyperspike.io/forge-operator/api/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

type Client struct {
	*gitea.Client
	Instance   *hyperv1.Gitea
	httpClient *http.Client
	CA         []byte
	token      string
	url        string
}

// ServiceURL returns the base URL the operator reaches a Gitea instance at:
// its in-cluster Service. It is a variable so integration tests can point the
// controllers at a forge running outside a cluster.
var ServiceURL = func(git *hyperv1.Gitea) string {
	scheme := "http://"
	if git.Spec.TLS {
		scheme = "https://"
	}
	return scheme + git.Name + "." + git.Namespace + ".svc"
}

func BuildFromOrg(ctx context.Context, r rclient.Client, instance *hyperv1.OrgRef, ns string) (*Client, *hyperv1.Gitea, *hyperv1.Org, error) {
	logger := log.FromContext(ctx)
	if instance == nil {
		return nil, nil, nil, errors.New("an org reference is required")
	}
	orgName := instance.Name
	orgNamespace := instance.Namespace
	if orgNamespace == "" {
		orgNamespace = ns
	}
	org := &hyperv1.Org{}
	if err := r.Get(ctx, types.NamespacedName{Name: orgName, Namespace: orgNamespace}, org); err != nil {
		logger.Error(err, "failed to get gitea org "+orgName)
		return nil, nil, nil, err
	}
	if org.Spec.Instance.Namespace == "" {
		org.Spec.Instance.Namespace = org.Namespace
	}
	c, forge, err := Build(ctx, r, &org.Spec.Instance, "")
	return c, forge, org, err
}

// Build returns a client for instance, with the Gitea resource it refers
// to. For a connection there is no Gitea resource, so it is nil. A nil
// client and error mean an operator-managed Gitea isn't ready yet.
func Build(ctx context.Context, r rclient.Client, instance *hyperv1.InstanceType, ns string) (*Client, *hyperv1.Gitea, error) {
	logger := log.FromContext(ctx)

	if instance.Connection != nil {
		namespace := instance.Namespace
		if namespace == "" {
			namespace = ns
		}
		c, err := buildFromConnection(ctx, r, instance.Connection, namespace)
		return c, nil, err
	}

	name := instance.Name
	namespace := instance.Namespace
	if namespace == "" {
		namespace = ns
	}
	git := &hyperv1.Gitea{}
	if err := r.Get(ctx, types.NamespacedName{Name: name, Namespace: namespace}, git); err != nil {
		logger.Error(err, "failed to get gitea instance "+name+" in namespace "+namespace)
		return nil, nil, err
	}
	if !git.Status.Ready {
		return nil, nil, nil
	}
	var err error
	c := Client{}
	url := ServiceURL(git)
	if git.Spec.TLS {
		var ready bool
		c.CA, ready, err = getCACertificate(ctx, r, git)
		if err != nil {
			logger.Error(err, "failed to get ca certificate")
			return nil, nil, err
		}
		if !ready {
			// Until cert-manager has issued the certificate the forge can't
			// be reached over TLS: wait, as for a Gitea that isn't ready.
			return nil, nil, nil
		}
		c.httpClient = httpClient(ctx, c.CA)
	} else {
		c.httpClient = httpClient(ctx, nil)
	}
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      git.Name + "-admin",
			Namespace: git.Namespace,
		},
	}
	if err := r.Get(ctx, types.NamespacedName{Name: git.Name + "-admin", Namespace: git.Namespace}, secret); err != nil {
		logger.Error(err, "failed getting admin secret "+git.Name+"-admin ")
		return nil, nil, err
	}
	c.token = string(secret.Data["token"])
	g, err := gitea.NewClient(url, gitea.SetContext(ctx), gitea.SetToken(c.token), gitea.SetHTTPClient(c.httpClient))
	if err != nil {
		logger.Error(err, "failed to create client for "+url)
		return nil, nil, err
	}
	_, _, err = g.ServerVersion()
	if err != nil {
		logger.Error(err, "failed to get server version "+url)
		return nil, nil, err
	}

	c.Client = g
	c.Instance = git
	c.url = url
	return &c, git, nil
}

// buildFromConnection builds a client for a forge the operator doesn't
// deploy, from the token and CA Secrets in ns, and checks it answers.
func buildFromConnection(ctx context.Context, r rclient.Client, conn *hyperv1.GiteaConnection, ns string) (*Client, error) {
	token, err := secretKey(ctx, r, ns, &conn.TokenSecretRef)
	if err != nil {
		return nil, err
	}
	c := Client{token: string(token), url: strings.TrimSuffix(conn.URL, "/")}
	if conn.CASecretRef != nil {
		if c.CA, err = secretKey(ctx, r, ns, conn.CASecretRef); err != nil {
			return nil, err
		}
	}
	c.httpClient = httpClient(ctx, c.CA)
	// NewClient asks the forge for its version, so an unreachable or
	// untrusted forge fails here.
	g, err := gitea.NewClient(c.url, gitea.SetContext(ctx), gitea.SetToken(c.token), gitea.SetHTTPClient(c.httpClient))
	if err != nil {
		return nil, fmt.Errorf("connecting to %s: %w", c.url, err)
	}
	c.Client = g
	return &c, nil
}

// secretKey reads the value at ref in ns. A missing key is reported as
// NotFound, like a missing Secret.
func secretKey(ctx context.Context, r rclient.Client, ns string, ref *corev1.SecretKeySelector) ([]byte, error) {
	secret := &corev1.Secret{}
	if err := r.Get(ctx, types.NamespacedName{Name: ref.Name, Namespace: ns}, secret); err != nil {
		return nil, err
	}
	v := secret.Data[ref.Key]
	if len(v) == 0 {
		return nil, apierrors.NewNotFound(corev1.Resource("secrets"), ref.Name+"/"+ref.Key)
	}
	return v, nil
}

// URL is the forge's base URL, as the operator reaches it.
func (c *Client) URL() string {
	return c.url
}

// Sudo returns a client that acts as user, through the admin token and the
// forge's Sudo header. The /user endpoints, such as a user's Actions
// secrets, apply to the authenticated user, so an admin reaches another
// user's this way.
func (c *Client) Sudo(ctx context.Context, user string) (*gitea.Client, error) {
	return gitea.NewClient(c.url, gitea.SetContext(ctx), gitea.SetToken(c.token),
		gitea.SetHTTPClient(c.httpClient), gitea.SetSudo(user), gitea.SetGiteaVersion(""))
}

// AsUser returns a client that signs in to the same forge as user with
// password. Creating and deleting access tokens needs this: the forge
// refuses them through a token, Sudo included.
func (c *Client) AsUser(ctx context.Context, user, password string) (*gitea.Client, error) {
	return gitea.NewClient(c.url, gitea.SetContext(ctx), gitea.SetBasicAuth(user, password),
		gitea.SetHTTPClient(c.httpClient), gitea.SetGiteaVersion(""))
}

func httpClient(ctx context.Context, CA []byte) *http.Client {
	logger := log.FromContext(ctx)
	httpClient := http.Client{
		Timeout: time.Second * 10,
	}
	// An issuer that isn't a private CA, such as ACME, leaves ca.crt empty;
	// the system pool trusts its certificates.
	if len(CA) > 0 {
		certpool, _ := x509.SystemCertPool()
		if certpool == nil {
			logger.Info("system cert pool is nil, creating new")
			certpool = x509.NewCertPool()
		}
		certpool.AppendCertsFromPEM(CA)
		httpClient.Transport = &http.Transport{
			TLSClientConfig: &tls.Config{
				RootCAs:    certpool,
				MinVersion: tls.VersionTLS12,
			},
		}
	}
	return &httpClient
}

// getCACertificate returns the CA of the Gitea's serving certificate, from
// the ca.crt of the Secret cert-manager issued it to, and whether the
// certificate is ready. A Certificate or Secret that doesn't exist yet, or a
// Certificate that isn't Ready, isn't an error: the Gitea controller creates
// the Certificate, and cert-manager issues it, after the Gitea exists.
func getCACertificate(ctx context.Context, r rclient.Client, instance *hyperv1.Gitea) ([]byte, bool, error) {
	cert := &certv1.Certificate{}
	if err := r.Get(ctx, types.NamespacedName{Namespace: instance.Namespace, Name: instance.Name}, cert); err != nil {
		return nil, false, rclient.IgnoreNotFound(err)
	}
	ready := false
	for _, cond := range cert.Status.Conditions {
		if cond.Type == certv1.CertificateConditionReady && cond.Status == cmetav1.ConditionTrue {
			ready = true
			break
		}
	}
	if !ready {
		return nil, false, nil
	}
	secret := &corev1.Secret{}
	if err := r.Get(ctx, types.NamespacedName{Namespace: instance.Namespace, Name: cert.Spec.SecretName}, secret); err != nil {
		return nil, false, rclient.IgnoreNotFound(err)
	}
	return secret.Data["ca.crt"], true, nil
}

func (c *Client) Get(url string) (resp *http.Response, err error) {
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return nil, err
	}

	req.Header.Set("User-Agent", "forge-operator/0.1.0")
	req.Header.Set("Authorization", "token "+c.token)

	return c.httpClient.Do(req)

}
func (c *Client) GetJSON(url string) (resp *http.Response, err error) {
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return nil, err
	}

	req.Header.Set("User-Agent", "forge-operator/0.1.0")
	req.Header.Set("Authorization", "token "+c.token)
	req.Header.Set("Accept", "application/json")

	return c.httpClient.Do(req)

}

func (c *Client) Post(url, contentType string, body io.Reader) (resp *http.Response, err error) {
	req, err := http.NewRequest("POST", url, body)
	if err != nil {
		return nil, err

	}

	req.Header.Set("Content-Type", contentType)
	req.Header.Set("User-Agent", "forge-operator/0.1.0")
	req.Header.Set("Authorization", "token "+c.token)

	return c.httpClient.Do(req)

}

func (c *Client) Do(req *http.Request) (*http.Response, error) {
	req.Header.Set("User-Agent", "forge-operator/0.1.0")
	req.Header.Set("Authorization", "token "+c.token)
	return c.httpClient.Do(req) // #nosec G704

}
