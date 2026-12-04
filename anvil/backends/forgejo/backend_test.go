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
	"errors"
	"testing"

	"forgejo.org/services/auth/source/oauth2"

	anvil "hyperspike.io/forge-operator/anvil/internal/backend"
)

func fullSource() anvil.OAuth2Source {
	return anvil.OAuth2Source{
		Name:                "sso",
		Provider:            "github",
		ClientID:            "id",
		ClientSecret:        "secret",
		Scopes:              []string{"read:org"},
		GroupClaimName:      "groups",
		GroupTeamMap:        map[string]map[string][]string{"g": {"o": {"t"}}},
		GroupTeamMapRemoval: true,
		CustomURLs: anvil.CustomURLs{
			AuthURL:    "https://ghe.example/login/oauth/authorize",
			TokenURL:   "https://ghe.example/login/oauth/access_token",
			ProfileURL: "https://ghe.example/api/v3/user",
			EmailURL:   "https://ghe.example/api/v3/user/emails",
		},
		IconURL:            "https://ghe.example/icon.svg",
		RequiredClaimName:  "hd",
		RequiredClaimValue: "example.com",
		AdminGroup:         "admins",
		RestrictedGroup:    "contractors",
		SSHPublicKeyClaim:  "ssh_keys",
		SkipLocalTwoFactor: true,
	}
}

func TestApplyOAuth2SourceRoundTrip(t *testing.T) {
	want := fullSource()
	cfg := &oauth2.Source{QuotaGroupClaimName: "set in the web UI"}
	if err := applyOAuth2Source(cfg, want); err != nil {
		t.Fatal(err)
	}
	if !oauth2SourceMatches(cfg, want) {
		t.Fatalf("source doesn't match what was applied: %+v", cfg)
	}
	if cfg.QuotaGroupClaimName != "set in the web UI" {
		t.Errorf("unmanaged field overwritten: %q", cfg.QuotaGroupClaimName)
	}

	for name, change := range map[string]func(*anvil.OAuth2Source){
		"custom URL":  func(s *anvil.OAuth2Source) { s.CustomURLs.TokenURL = "https://other/token" },
		"icon":        func(s *anvil.OAuth2Source) { s.IconURL = "" },
		"claim name":  func(s *anvil.OAuth2Source) { s.RequiredClaimName = "org" },
		"claim value": func(s *anvil.OAuth2Source) { s.RequiredClaimValue = "" },
		"admin":       func(s *anvil.OAuth2Source) { s.AdminGroup = "root" },
		"restricted":  func(s *anvil.OAuth2Source) { s.RestrictedGroup = "" },
		"ssh keys":    func(s *anvil.OAuth2Source) { s.SSHPublicKeyClaim = "" },
		"skip 2FA":    func(s *anvil.OAuth2Source) { s.SkipLocalTwoFactor = false },
	} {
		other := fullSource()
		change(&other)
		if oauth2SourceMatches(cfg, other) {
			t.Errorf("%s: change not detected", name)
		}
	}
}

func TestCustomURLMappingEmpty(t *testing.T) {
	cfg := &oauth2.Source{CustomURLMapping: &oauth2.CustomURLMapping{AuthURL: "https://old"}}
	src := fullSource()
	src.CustomURLs = anvil.CustomURLs{}
	if err := applyOAuth2Source(cfg, src); err != nil {
		t.Fatal(err)
	}
	if cfg.CustomURLMapping != nil {
		t.Errorf("CustomURLMapping = %+v, want nil when nothing is overridden", cfg.CustomURLMapping)
	}
	if !oauth2SourceMatches(cfg, src) {
		t.Error("cleared custom URLs don't match")
	}
	stored := &oauth2.Source{CustomURLMapping: &oauth2.CustomURLMapping{Tenant: "t"}}
	if got := registeredSettings(stored).CustomURLs.Tenant; got != "t" {
		t.Errorf("registeredSettings tenant = %q", got)
	}
}

func TestCheckSupportedExternalIDClaim(t *testing.T) {
	err := checkSupported(anvil.OAuth2Source{Provider: "openidConnect", ExternalIDClaim: "oid"})
	if !errors.Is(err, anvil.ErrUnsupported) {
		t.Fatalf("checkSupported = %v, want ErrUnsupported", err)
	}
	if err := checkSupported(anvil.OAuth2Source{Provider: "openidConnect"}); err != nil {
		t.Fatalf("checkSupported without externalIDClaim = %v", err)
	}
}
