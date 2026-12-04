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
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	hclient "hyperspike.io/forge-operator/internal/client"
)

// The SDK's OAuth2 calls don't carry skip_secondary_authorization, so the
// OAuthApp controller calls the forge's API itself.

// oauthApplication is an OAuth2 application as the forge returns it.
type oauthApplication struct {
	ID                 int64    `json:"id"`
	Name               string   `json:"name"`
	ClientID           string   `json:"client_id"`
	ClientSecret       string   `json:"client_secret"`
	RedirectURIs       []string `json:"redirect_uris"`
	ConfidentialClient bool     `json:"confidential_client"`
	// SkipSecondaryAuthorization is nil when the forge doesn't have the
	// setting: Forgejo, and Gitea before 1.23.
	SkipSecondaryAuthorization *bool `json:"skip_secondary_authorization,omitempty"`
}

// oauthApplicationOptions creates or updates an OAuth2 application. The
// forge regenerates the client secret on every update.
type oauthApplicationOptions struct {
	Name                       string   `json:"name"`
	ConfidentialClient         bool     `json:"confidential_client"`
	SkipSecondaryAuthorization bool     `json:"skip_secondary_authorization,omitempty"`
	RedirectURIs               []string `json:"redirect_uris"`
}

// oidcEndpoints are the parts of the forge's OpenID Connect discovery
// document an OAuthApp's Secret carries.
type oidcEndpoints struct {
	Issuer                string `json:"issuer"`
	AuthorizationEndpoint string `json:"authorization_endpoint"`
	TokenEndpoint         string `json:"token_endpoint"`
	UserinfoEndpoint      string `json:"userinfo_endpoint"`
}

const oauthAppsPath = "/api/v1/user/applications/oauth2"

func oauthAppPath(id int64) string {
	return fmt.Sprintf("%s/%d", oauthAppsPath, id)
}

// forgeJSON calls the forge's API at path, as the operator's admin, sending
// in and decoding the response into out when they aren't nil. It returns the
// response's status, and an error for a status of 300 or more.
func forgeJSON(ctx context.Context, h *hclient.Client, method, path string, in, out any) (int, error) {
	return doJSON(ctx, h.Do, h.URL(), method, path, in, out)
}

// forgeCaller calls the forge's API as forgeJSON does.
type forgeCaller func(ctx context.Context, method, path string, in, out any) (int, error)

// callerFor returns a forgeCaller for h.
func callerFor(h *hclient.Client) forgeCaller {
	return func(ctx context.Context, method, path string, in, out any) (int, error) {
		return forgeJSON(ctx, h, method, path, in, out)
	}
}

// doJSON is forgeJSON for any way of sending a request to the forge at
// base.
func doJSON(ctx context.Context, do func(*http.Request) (*http.Response, error), base, method, path string,
	in, out any) (int, error) {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return 0, err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, base+path, body)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Accept", "application/json")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := do(req)
	if err != nil {
		return 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= http.StatusMultipleChoices {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return resp.StatusCode, fmt.Errorf("%s %s: %s %s", method, path, resp.Status, strings.TrimSpace(string(msg)))
	}
	if out != nil {
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			return resp.StatusCode, fmt.Errorf("%s %s: decoding the response: %w", method, path, err)
		}
	}
	return resp.StatusCode, nil
}

func (s *oauthAppSync) getApp(ctx context.Context, id int64) (*oauthApplication, int, error) {
	app := &oauthApplication{}
	status, err := forgeJSON(ctx, s.h, http.MethodGet, oauthAppPath(id), nil, app)
	if err != nil {
		return nil, status, fmt.Errorf("reading OAuth2 application %d: %w", id, err)
	}
	return app, status, nil
}

func (s *oauthAppSync) createApp(ctx context.Context, opt oauthApplicationOptions) (*oauthApplication, error) {
	app := &oauthApplication{}
	if _, err := forgeJSON(ctx, s.h, http.MethodPost, oauthAppsPath, opt, app); err != nil {
		return nil, fmt.Errorf("creating OAuth2 application: %w", err)
	}
	if app.ID == 0 || app.ClientID == "" || app.ClientSecret == "" {
		return nil, errors.New("creating OAuth2 application: the forge returned no credentials")
	}
	return app, nil
}

// updateApp updates the application, which regenerates its client secret.
func (s *oauthAppSync) updateApp(ctx context.Context, id int64, opt oauthApplicationOptions) (*oauthApplication, error) {
	app := &oauthApplication{}
	if _, err := forgeJSON(ctx, s.h, http.MethodPatch, oauthAppPath(id), opt, app); err != nil {
		return nil, fmt.Errorf("updating OAuth2 application %d: %w", id, err)
	}
	if app.ClientID == "" || app.ClientSecret == "" {
		return nil, fmt.Errorf("updating OAuth2 application %d: the forge returned no credentials", id)
	}
	return app, nil
}

// discover reads the forge's OpenID Connect discovery document. Its issuer
// is the forge's ROOT_URL, the address users reach it at, even though the
// operator reaches the forge at another.
func (s *oauthAppSync) discover(ctx context.Context) (*oidcEndpoints, error) {
	ep := &oidcEndpoints{}
	if _, err := forgeJSON(ctx, s.h, http.MethodGet, "/.well-known/openid-configuration", nil, ep); err != nil {
		return nil, fmt.Errorf("reading the forge's OpenID Connect discovery document "+
			"(is [oauth2] ENABLED set to false?): %w", err)
	}
	if ep.Issuer == "" {
		return nil, errors.New("the forge's OpenID Connect discovery document has no issuer")
	}
	return ep, nil
}
