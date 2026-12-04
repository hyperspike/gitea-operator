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

package main

import (
	"context"
	"fmt"
	"slices"

	model "forgejo.org/models/auth"
	"forgejo.org/models/db"
	"forgejo.org/modules/setting"
	service "forgejo.org/services/auth"
	"forgejo.org/services/auth/source/oauth2"

	anvil "hyperspike.io/forge-operator/anvil/internal/backend"
)

// backend implements anvil.Backend against the Forgejo database.
type backend struct{}

var _ anvil.Backend = backend{}

func (backend) Name() string { return "forgejo" }

func (backend) InitDB(ctx context.Context) error {
	setting.InitCfgProvider(anvil.AppIni())
	setting.LoadDBSetting()

	if setting.Database.Type == "" {
		return fmt.Errorf(`database settings are missing from the configuration file: %q
Ensure you are running in the correct environment or set the correct configuration file with -c.
If this is the intended configuration file complete the [database] section`, setting.CustomConf)
	}
	if err := db.InitEngine(ctx); err != nil {
		return fmt.Errorf("unable to initialize the database using the configuration in %q: %w", setting.CustomConf, err)
	}
	return nil
}

func (backend) EnsureOAuth2Source(ctx context.Context, src anvil.OAuth2Source) (int64, anvil.SourceChange, error) {
	// Checked before the lookup: oauth2SourceMatches ignores settings
	// Forgejo doesn't have, so an existing source would look in sync and
	// the setting would be silently dropped.
	if err := checkSupported(src); err != nil {
		return 0, anvil.SourceChange{}, err
	}
	existing, has, err := getSourceByName(ctx, src.Name)
	if err != nil {
		return 0, anvil.SourceChange{}, fmt.Errorf("unable to look up login source %q: %w", src.Name, err)
	}
	if !has {
		cfg := &oauth2.Source{}
		if err := applyOAuth2Source(cfg, src); err != nil {
			return 0, anvil.SourceChange{}, err
		}
		source := &model.Source{
			Type:     model.OAuth2,
			Name:     src.Name,
			IsActive: true,
			Cfg:      cfg,
		}
		if err := model.CreateSource(ctx, source); err != nil {
			return 0, anvil.SourceChange{}, err
		}
		return source.ID, anvil.SourceChange{Written: true}, nil
	}

	cfg, ok := existing.Cfg.(*oauth2.Source)
	if !existing.IsOAuth2() || !ok {
		return existing.ID, anvil.SourceChange{}, fmt.Errorf("%w: %q", anvil.ErrNotOAuth2, src.Name)
	}
	if existing.IsActive && oauth2SourceMatches(cfg, src) {
		return existing.ID, anvil.SourceChange{}, nil
	}
	// An inactive source was never registered by the running forge; it
	// registers it on first use.
	needsRestart := existing.IsActive && anvil.ProviderChanged(registeredSettings(cfg), src)
	if err := applyOAuth2Source(cfg, src); err != nil {
		return existing.ID, anvil.SourceChange{}, err
	}
	existing.IsActive = true
	if err := model.UpdateSource(ctx, existing); err != nil {
		return existing.ID, anvil.SourceChange{}, err
	}
	return existing.ID, anvil.SourceChange{Written: true, NeedsRestart: needsRestart}, nil
}

func (backend) DeleteOAuth2Source(ctx context.Context, name string) (anvil.SourceChange, error) {
	existing, has, err := getSourceByName(ctx, name)
	if err != nil {
		return anvil.SourceChange{}, fmt.Errorf("unable to look up login source %q: %w", name, err)
	}
	// A source of another type with this name was never created by the Auth,
	// so leave it alone.
	if !has || !existing.IsOAuth2() {
		return anvil.SourceChange{}, nil
	}
	if err := service.DeleteSource(ctx, existing); err != nil {
		return anvil.SourceChange{}, err
	}
	return anvil.SourceChange{Written: true, NeedsRestart: existing.IsActive}, nil
}

// getSourceByName loads the login source with the given name. Names are
// unique: CreateSource and UpdateSource both reject duplicates.
func getSourceByName(ctx context.Context, name string) (*model.Source, bool, error) {
	source := new(model.Source)
	has, err := db.GetEngine(ctx).Where("name=?", name).Get(source)
	if err != nil || !has {
		return nil, false, err
	}
	return source, true, nil
}

// registeredSettings returns the provider settings the forge registered the
// source with.
func registeredSettings(cfg *oauth2.Source) anvil.OAuth2Source {
	return anvil.OAuth2Source{
		Provider:         cfg.Provider,
		ClientID:         cfg.ClientID,
		ClientSecret:     cfg.ClientSecret,
		AutoDiscoveryURL: cfg.OpenIDConnectAutoDiscoveryURL,
		CustomURLs:       customURLs(cfg.CustomURLMapping),
		Scopes:           cfg.Scopes,
	}
}

// checkSupported rejects settings Forgejo's OAuth2 source doesn't have.
func checkSupported(src anvil.OAuth2Source) error {
	if src.ExternalIDClaim != "" {
		return fmt.Errorf("%w: externalIDClaim is Gitea only", anvil.ErrUnsupported)
	}
	return nil
}

// applyOAuth2Source sets the fields an Auth manages, keeping the rest.
func applyOAuth2Source(cfg *oauth2.Source, src anvil.OAuth2Source) error {
	groupTeamMap, err := anvil.EncodeGroupTeamMap(src.GroupTeamMap)
	if err != nil {
		return err
	}
	cfg.GroupTeamMap = groupTeamMap
	cfg.GroupTeamMapRemoval = src.GroupTeamMapRemoval
	cfg.Provider = src.Provider
	cfg.ClientID = src.ClientID
	cfg.ClientSecret = src.ClientSecret
	cfg.Scopes = slices.Clone(src.Scopes)
	cfg.OpenIDConnectAutoDiscoveryURL = src.AutoDiscoveryURL
	cfg.GroupClaimName = src.GroupClaimName
	cfg.CustomURLMapping = customURLMapping(src.CustomURLs)
	cfg.IconURL = src.IconURL
	cfg.RequiredClaimName = src.RequiredClaimName
	cfg.RequiredClaimValue = src.RequiredClaimValue
	cfg.AdminGroup = src.AdminGroup
	cfg.RestrictedGroup = src.RestrictedGroup
	cfg.SkipLocalTwoFA = src.SkipLocalTwoFactor
	cfg.AttributeSSHPublicKey = src.SSHPublicKeyClaim
	return nil
}

func oauth2SourceMatches(cfg *oauth2.Source, src anvil.OAuth2Source) bool {
	return cfg.Provider == src.Provider &&
		cfg.ClientID == src.ClientID &&
		cfg.ClientSecret == src.ClientSecret &&
		slices.Equal(cfg.Scopes, src.Scopes) &&
		cfg.OpenIDConnectAutoDiscoveryURL == src.AutoDiscoveryURL &&
		cfg.GroupClaimName == src.GroupClaimName &&
		anvil.GroupTeamMapEqual(cfg.GroupTeamMap, src.GroupTeamMap) &&
		cfg.GroupTeamMapRemoval == src.GroupTeamMapRemoval &&
		customURLs(cfg.CustomURLMapping) == src.CustomURLs &&
		cfg.IconURL == src.IconURL &&
		cfg.RequiredClaimName == src.RequiredClaimName &&
		cfg.RequiredClaimValue == src.RequiredClaimValue &&
		cfg.AdminGroup == src.AdminGroup &&
		cfg.RestrictedGroup == src.RestrictedGroup &&
		cfg.SkipLocalTwoFA == src.SkipLocalTwoFactor &&
		cfg.AttributeSSHPublicKey == src.SSHPublicKeyClaim
}

// customURLs reads the forge's stored custom URLs, nil meaning none.
func customURLs(m *oauth2.CustomURLMapping) anvil.CustomURLs {
	if m == nil {
		return anvil.CustomURLs{}
	}
	return anvil.CustomURLs{
		AuthURL:    m.AuthURL,
		TokenURL:   m.TokenURL,
		ProfileURL: m.ProfileURL,
		EmailURL:   m.EmailURL,
		Tenant:     m.Tenant,
	}
}

// customURLMapping stores custom URLs the way the forge's admin form does:
// nil when nothing is overridden.
func customURLMapping(c anvil.CustomURLs) *oauth2.CustomURLMapping {
	if c.IsZero() {
		return nil
	}
	return &oauth2.CustomURLMapping{
		AuthURL:    c.AuthURL,
		TokenURL:   c.TokenURL,
		ProfileURL: c.ProfileURL,
		EmailURL:   c.EmailURL,
		Tenant:     c.Tenant,
	}
}
