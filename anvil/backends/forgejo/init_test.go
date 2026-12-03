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
	"strings"
	"testing"

	"forgejo.org/modules/setting"
)

// TestApplyConfig checks that the settings anvil's env-to-ini builds land in
// the sections the forge reads, and that an existing app.ini keeps the rest.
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
