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

package local

import (
	"os"
	"path/filepath"
	"testing"
)

func TestAdminPassword(t *testing.T) {
	file := filepath.Join(t.TempDir(), "password")

	t.Setenv("GITEA_ADMIN_PASSWORD", "from-env")
	t.Setenv("GITEA_ADMIN_PASSWORD_FILE", file)
	if got, err := adminPassword(); err != nil || got != "from-env" {
		t.Fatalf("without the file: got %q, %v; want the env var", got, err)
	}

	if err := os.WriteFile(file, []byte("from-secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := adminPassword(); err != nil || got != "from-secret" {
		t.Fatalf("with the file: got %q, %v; want the file's", got, err)
	}

	// The kubelet updates a mounted Secret in place.
	if err := os.WriteFile(file, []byte("rotated"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, _ := adminPassword(); got != "rotated" {
		t.Fatalf("after the Secret changed: got %q, want rotated", got)
	}

	t.Setenv("GITEA_ADMIN_PASSWORD", "")
	t.Setenv("GITEA_ADMIN_PASSWORD_FILE", "")
	if _, err := adminPassword(); err == nil {
		t.Fatal("with neither set: want an error")
	}
}
