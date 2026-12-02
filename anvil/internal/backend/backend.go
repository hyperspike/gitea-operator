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

// Package backend defines the operations gitea-spoon performs against the
// forge (Gitea or Forgejo) database. Gitea and Forgejo have diverged since the
// Forgejo hard fork, so each is implemented in its own Go module under
// backends/ and linked into its own binary.
package backend

import "context"

// ConfigPath is the app.ini location shared by the Gitea and Forgejo images.
const ConfigPath = "/data/gitea/conf/app.ini"

// OAuth2Source describes an OAuth2 login source to create.
type OAuth2Source struct {
	Name             string
	Provider         string
	ClientID         string
	ClientSecret     string
	Scopes           []string
	AutoDiscoveryURL string
	GroupClaimName   string
}

// Backend is implemented once per forge.
type Backend interface {
	// Name identifies the forge, e.g. "gitea" or "forgejo".
	Name() string
	// InitDB loads the database settings from ConfigPath and connects.
	InitDB(ctx context.Context) error
	// SetUserPassword sets a user's password and clears must_change_password.
	SetUserPassword(ctx context.Context, username, password string) error
	// CreateOAuth2Source adds an active OAuth2 login source.
	CreateOAuth2Source(ctx context.Context, src OAuth2Source) error
	// DeleteOAuth2Source deletes the login source with the given ID.
	DeleteOAuth2Source(ctx context.Context, id int64) error
}
