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

// Package backend defines the operations anvil performs against the
// forge (Gitea or Forgejo) database. Gitea and Forgejo have diverged since the
// Forgejo hard fork, so each is implemented in its own Go module under
// backends/ and linked into its own binary.
package backend

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
)

// ConfigPath is the app.ini location shared by the Gitea and Forgejo images.
const ConfigPath = "/data/gitea/conf/app.ini"

// AppIni is the app.ini the forge reads: GITEA_APP_INI, as the forge reads
// it, or ConfigPath. Everything in anvil that reads or writes app.ini uses
// it, so the init containers and the sidecar agree on the file.
func AppIni() string {
	if p := os.Getenv("GITEA_APP_INI"); p != "" {
		return p
	}
	return ConfigPath
}

// OAuth2Source describes the OAuth2 login source an Auth manages. Name
// identifies the source in the forge.
type OAuth2Source struct {
	Name             string
	Provider         string
	ClientID         string
	ClientSecret     string
	Scopes           []string
	AutoDiscoveryURL string
	GroupClaimName   string
	// GroupTeamMap maps an identity provider group to Gitea org -> teams.
	GroupTeamMap map[string]map[string][]string
	// GroupTeamMapRemoval removes users from mapped teams when they leave
	// the group.
	GroupTeamMapRemoval bool

	// CustomURLs override a built-in provider's endpoints or tenant.
	CustomURLs CustomURLs
	IconURL    string
	// RequiredClaimName and RequiredClaimValue restrict sign-in to users
	// whose token carries the claim (with the value, when set).
	RequiredClaimName  string
	RequiredClaimValue string
	AdminGroup         string
	RestrictedGroup    string
	// ExternalIDClaim identifies the user instead of sub. Gitea only.
	ExternalIDClaim string
	// SSHPublicKeyClaim lists the user's SSH public keys, synced at sign-in.
	SSHPublicKeyClaim string
	// SkipLocalTwoFactor skips the forge's own second factor for this
	// source.
	SkipLocalTwoFactor bool
}

// CustomURLs are a built-in provider's endpoints, as the forge's
// CustomURLMapping stores them. The zero value uses the provider's defaults.
type CustomURLs struct {
	AuthURL    string
	TokenURL   string
	ProfileURL string
	EmailURL   string
	Tenant     string
}

// IsZero reports whether no URL is overridden.
func (c CustomURLs) IsZero() bool { return c == CustomURLs{} }

// EncodeGroupTeamMap renders a group team map the way the forge stores it: a
// JSON object, or "" when empty.
func EncodeGroupTeamMap(m map[string]map[string][]string) (string, error) {
	if len(m) == 0 {
		return "", nil
	}
	b, err := json.Marshal(m)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// GroupTeamMapEqual reports whether the forge's stored map (JSON, possibly
// formatted differently or empty) holds the same mapping as m.
func GroupTeamMapEqual(stored string, m map[string]map[string][]string) bool {
	if strings.TrimSpace(stored) == "" {
		return len(m) == 0
	}
	var have map[string]map[string][]string
	if err := json.Unmarshal([]byte(stored), &have); err != nil {
		return false
	}
	if len(have) == 0 && len(m) == 0 {
		return true
	}
	return reflect.DeepEqual(have, m)
}

// Backend is implemented once per forge.
type Backend interface {
	// Name identifies the forge, e.g. "gitea" or "forgejo".
	Name() string
	// InitDB loads the database settings from AppIni and connects.
	InitDB(ctx context.Context) error
	// ResetAdmin sets the admin account's password, makes it an active
	// admin free to sign in, and clears must_change_password: everything
	// the web UI can change that would lock the operator out of the API.
	// It neither creates nor renames the account, which EnsureAdmin does.
	ResetAdmin(ctx context.Context, a Admin) error
	// EnsureOAuth2Source creates an active OAuth2 login source named
	// src.Name, or updates the existing one when the fields it manages
	// differ. Fields it doesn't manage (e.g. Gitea's full name claim or
	// Forgejo's quota groups, set in the web UI) are kept. It returns the
	// source's ID and what changed. A source with that name that isn't
	// OAuth2 is an error, and so is a setting this forge doesn't have
	// (ErrUnsupported), whether or not the source exists yet.
	EnsureOAuth2Source(ctx context.Context, src OAuth2Source) (id int64, change SourceChange, err error)
	// DeleteOAuth2Source deletes the login source with the given name. A
	// missing source is not an error. NeedsRestart is set when the deleted
	// source was active: the running forge keeps its provider registered
	// under that name, and would use the old settings if a source with the
	// same name were created again.
	DeleteOAuth2Source(ctx context.Context, name string) (SourceChange, error)

	// NewSecrets generates the secrets a new app.ini needs (the internal
	// token, secret key and JWT secrets), as GITEA__section__KEY settings
	// in the form EnvironmentToConfig takes. They are the GeneratedSecrets.
	NewSecrets() ([]string, error)
	// ApplyConfig rewrites the app.ini at path from the GITEA__section__KEY=value
	// settings, the way the forge's own environment-to-ini reads them; later
	// settings win. Of the existing file only the GeneratedSecrets are kept,
	// so a setting removed from the Forge's config leaves app.ini too.
	ApplyConfig(path string, settings []string) error
	// EnsureAdmin creates the admin account, or finds it, renames it back
	// if it was renamed, and resets it as ResetAdmin does. It never makes
	// an account the admin that wasn't the admin already. The database
	// schema must already be migrated.
	EnsureAdmin(ctx context.Context, a Admin) error
}

// IniKey names a key in an app.ini section ("" for the root).
type IniKey struct {
	Section string
	Key     string
}

// Setting is the key's name as a GITEA__section__KEY setting.
func (k IniKey) Setting() string {
	return "GITEA__" + strings.ToUpper(k.Section) + "__" + k.Key
}

// GeneratedSecrets returns the app.ini keys NewSecrets generates for a new
// app.ini. Gitea and Forgejo also write them to app.ini themselves when
// they are missing, and they are the only keys either writes there that
// the operator doesn't set. ApplyConfig carries them over when it rewrites
// app.ini: regenerating them would sign every session, token and LFS link
// out. Each call returns a new slice, so no caller can change the list
// restore, env-to-ini and ApplyConfig all rely on.
func GeneratedSecrets() []IniKey {
	return []IniKey{
		{Section: "security", Key: "INTERNAL_TOKEN"},
		{Section: "security", Key: "SECRET_KEY"},
		{Section: "oauth2", Key: "JWT_SECRET"},
		{Section: "server", Key: "LFS_JWT_SECRET"},
	}
}

// Admin is the operator's admin account, as its Secret <name>-admin
// describes it.
type Admin struct {
	// ID is the account's user ID, which the operator records in the
	// Secret once the account exists. 0 until then.
	ID       int64
	Username string
	Password string
}

// AdminIDEnv is the environment variable that carries Admin.ID, from the
// admin Secret's id key. It's empty until the operator records the ID.
const AdminIDEnv = "GITEA_ADMIN_ID"

// AdminID reads Admin.ID from AdminIDEnv, 0 when it's unset.
func AdminID() (int64, error) {
	v := strings.TrimSpace(os.Getenv(AdminIDEnv))
	if v == "" {
		return 0, nil
	}
	id, err := strconv.ParseInt(v, 10, 64)
	if err != nil || id <= 0 {
		return 0, fmt.Errorf("%s=%q isn't a user ID", AdminIDEnv, v)
	}
	return id, nil
}

// AdminEmail is the email address the admin account is created with.
const AdminEmail = "gitea@local.domain"

// SourceChange says what EnsureOAuth2Source wrote.
type SourceChange struct {
	// Written is true when the source was created or updated.
	Written bool
	// NeedsRestart is true when the provider settings of a source that was
	// already active changed. The forge registers each provider once, when
	// it starts or when a source is first used, and keeps the old settings
	// until it restarts. A new source, or a change to settings read at sign-in
	// (icon, required claim, group claims, admin and restricted groups,
	// mappings, two-factor policy), doesn't need one.
	NeedsRestart bool
}

// ProviderChanged reports whether the settings the forge registers a provider
// with (provider, client credentials, discovery URL, custom URLs, scopes and
// the external ID claim) differ.
func ProviderChanged(have, want OAuth2Source) bool {
	return have.Provider != want.Provider ||
		have.ClientID != want.ClientID ||
		have.ClientSecret != want.ClientSecret ||
		have.AutoDiscoveryURL != want.AutoDiscoveryURL ||
		have.CustomURLs != want.CustomURLs ||
		have.ExternalIDClaim != want.ExternalIDClaim ||
		!slices.Equal(have.Scopes, want.Scopes)
}

// ErrUnsupported is returned by EnsureOAuth2Source when the source asks for a
// setting the forge doesn't have.
var ErrUnsupported = errors.New("not supported by this forge")

// ErrNotOAuth2 is returned by EnsureOAuth2Source when a login source with the
// requested name exists but isn't an OAuth2 source.
var ErrNotOAuth2 = errors.New("login source exists and is not an OAuth2 source")
