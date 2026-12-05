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
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"forgejo.org/modules/setting"

	anvil "hyperspike.io/forge-operator/anvil/internal/backend"
)

// TestApplyConfig checks that the settings anvil's env-to-ini builds land in
// the sections the forge reads, and that of an existing app.ini only the
// generated secrets (here SECRET_KEY) survive.
func TestApplyConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.ini")
	if err := os.WriteFile(path, []byte("[security]\nSECRET_KEY = kept\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	b := backend{}
	secrets, err := b.NewSecrets()
	if err != nil {
		t.Fatal(err)
	}
	if len(secrets) != 4 {
		t.Fatalf("NewSecrets returned %d settings, want 4", len(secrets))
	}
	if err := b.ApplyConfig(path, []string{
		"GITEA____APP_NAME=Forge",
		"GITEA__STORAGE_0X2E_LFS__STORAGE_TYPE=minio",
		"GITEA__SECURITY__INSTALL_LOCK=true",
		"GITEA__DATABASE__HOST=db:5432",
		"GITEA__DATABASE__HOST=db-rw:5432",
	}); err != nil {
		t.Fatal(err)
	}
	cfg, err := setting.NewConfigProviderFromFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ section, key, want string }{
		{"", "APP_NAME", "Forge"},
		{"storage.lfs", "STORAGE_TYPE", "minio"},
		{"security", "INSTALL_LOCK", "true"},
		{"security", "SECRET_KEY", "kept"},
		{"database", "HOST", "db-rw:5432"},
	} {
		if got := cfg.Section(tc.section).Key(tc.key).String(); got != tc.want {
			t.Errorf("[%s] %s = %q, want %q", tc.section, tc.key, got, tc.want)
		}
	}
	for _, s := range secrets {
		if name, value, _ := strings.Cut(s, "="); value == "" {
			t.Errorf("NewSecrets: %s is empty", name)
		}
	}
}

// TestApplyConfigDropsRemovedSettings checks that a setting removed from the
// Forge's config leaves app.ini on the next start, while the secrets the
// first start generated stay as they were.
func TestApplyConfigDropsRemovedSettings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.ini")
	b := backend{}
	secrets, err := b.NewSecrets()
	if err != nil {
		t.Fatal(err)
	}
	a := []string{"GITEA____APP_NAME=Forge", "GITEA__SERVER__DOMAIN=forge.example.com"}
	removed := []string{"GITEA____RUN_MODE=dev", "GITEA__MAILER__ENABLED=true", "GITEA__SERVER__OFFLINE_MODE=true"}
	if err := b.ApplyConfig(path, slices.Concat(secrets, a, removed)); err != nil {
		t.Fatal(err)
	}
	first, err := setting.NewConfigProviderFromFile(path)
	if err != nil {
		t.Fatal(err)
	}
	want := map[anvil.IniKey]string{}
	for _, k := range anvil.GeneratedSecrets() {
		want[k] = first.Section(k.Section).Key(k.Key).String()
		if want[k] == "" {
			t.Fatalf("[%s] %s wasn't written", k.Section, k.Key)
		}
	}

	if err := b.ApplyConfig(path, a); err != nil {
		t.Fatal(err)
	}
	cfg, err := setting.NewConfigProviderFromFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range want {
		if got := cfg.Section(k.Section).Key(k.Key).String(); got != v {
			t.Errorf("[%s] %s = %q, want the generated %q", k.Section, k.Key, got, v)
		}
	}
	for _, tc := range []struct{ section, key, want string }{
		{"", "APP_NAME", "Forge"},
		{"server", "DOMAIN", "forge.example.com"},
	} {
		if got := cfg.Section(tc.section).Key(tc.key).String(); got != tc.want {
			t.Errorf("[%s] %s = %q, want %q", tc.section, tc.key, got, tc.want)
		}
	}
	for _, tc := range []struct{ section, key string }{
		{"", "RUN_MODE"},
		{"mailer", "ENABLED"},
		{"server", "OFFLINE_MODE"},
	} {
		if cfg.Section(tc.section).HasKey(tc.key) {
			t.Errorf("[%s] %s is still in app.ini after it was removed from the config", tc.section, tc.key)
		}
	}
	// Section above adds the section it's asked for, so read the file.
	if ini, err := os.ReadFile(path); err != nil {
		t.Fatal(err)
	} else if strings.Contains(string(ini), "[mailer]") {
		t.Error("[mailer] is still in app.ini after all its settings were removed")
	}
}
