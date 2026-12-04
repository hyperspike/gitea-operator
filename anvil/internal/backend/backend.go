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
	"os"
	"reflect"
	"slices"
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
}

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
	// ResetAdmin sets the admin's password, makes it an active admin free
	// to sign in, and clears must_change_password: everything the web UI
	// can change that would lock the operator out of the API.
	ResetAdmin(ctx context.Context, username, password string) error
	// EnsureOAuth2Source creates an active OAuth2 login source named
	// src.Name, or updates the existing one when the fields it manages
	// differ. Fields it doesn't manage (e.g. an icon URL set in the web UI)
	// are kept. It returns the source's ID and what changed. A source with
	// that name that isn't OAuth2 is an error.
	EnsureOAuth2Source(ctx context.Context, src OAuth2Source) (id int64, change SourceChange, err error)
	// DeleteOAuth2Source deletes the login source with the given name. A
	// missing source is not an error. NeedsRestart is set when the deleted
	// source was active: the running forge keeps its provider registered
	// under that name, and would use the old settings if a source with the
	// same name were created again.
	DeleteOAuth2Source(ctx context.Context, name string) (SourceChange, error)

	// NewSecrets generates the secrets a new app.ini needs (the internal
	// token, secret key and JWT secrets), as GITEA__section__KEY settings
	// in the form EnvironmentToConfig takes.
	NewSecrets() ([]string, error)
	// ApplyConfig sets each GITEA__section__KEY=value setting in the app.ini
	// at path, creating the file when it's missing, the way the forge's own
	// environment-to-ini does. Later settings win.
	ApplyConfig(path string, settings []string) error
	// EnsureAdmin creates username as an active admin with password, or,
	// when the user exists, makes it an admin, sets its password and clears
	// must_change_password. The database schema must already be migrated.
	EnsureAdmin(ctx context.Context, username, password string) error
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
	// (group claims and mappings), doesn't need one.
	NeedsRestart bool
}

// ProviderChanged reports whether the settings the forge registers a provider
// with (provider, client credentials, discovery URL, scopes) differ.
func ProviderChanged(have, want OAuth2Source) bool {
	return have.Provider != want.Provider ||
		have.ClientID != want.ClientID ||
		have.ClientSecret != want.ClientSecret ||
		have.AutoDiscoveryURL != want.AutoDiscoveryURL ||
		!slices.Equal(have.Scopes, want.Scopes)
}

// ErrNotOAuth2 is returned by EnsureOAuth2Source when a login source with the
// requested name exists but isn't an OAuth2 source.
var ErrNotOAuth2 = errors.New("login source exists and is not an OAuth2 source")
