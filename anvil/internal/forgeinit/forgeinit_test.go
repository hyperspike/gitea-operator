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

package forgeinit

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// writeFiles writes name -> content into a new directory and returns it.
func writeFiles(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestInlineSettings(t *testing.T) {
	dir := writeFiles(t, map[string]string{
		"_generals_":  "",
		"server":      "ROOT_URL = https://git.example.com/\n  domain=git.example.com  \n\n",
		"storage.lfs": "STORAGE_TYPE=minio\nMINIO_ENDPOINT=s3.amazonaws.com", // no trailing newline
		"cache-x":     "ADAPTER=redis\nHOST=redis://:p=w@valkey:6379/0",
		"..data":      "SKIPPED=1",
	})
	got, err := InlineSettings(dir, filepath.Join(dir, "missing"))
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(got)
	want := []string{
		"GITEA__CACHE_0X2D_X__ADAPTER=redis",
		"GITEA__CACHE_0X2D_X__HOST=redis://:p=w@valkey:6379/0",
		"GITEA__SERVER__DOMAIN=git.example.com",
		"GITEA__SERVER__ROOT_URL=https://git.example.com/",
		"GITEA__STORAGE_0X2E_LFS__MINIO_ENDPOINT=s3.amazonaws.com",
		"GITEA__STORAGE_0X2E_LFS__STORAGE_TYPE=minio",
	}
	if !slices.Equal(got, want) {
		t.Errorf("InlineSettings =\n%q\nwant\n%q", got, want)
	}

	root, err := InlineSettings(writeFiles(t, map[string]string{"_generals_": "APP_NAME=Forge"}))
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"GITEA____APP_NAME=Forge"}; !slices.Equal(root, want) {
		t.Errorf("root section = %q, want %q", root, want)
	}

	for _, bad := range []string{"NO_EQUALS", "=value"} {
		if _, err := InlineSettings(writeFiles(t, map[string]string{"server": bad})); err == nil {
			t.Errorf("InlineSettings(%q) succeeded, want an error", bad)
		}
	}
}

func TestSettings(t *testing.T) {
	const dbHost = "GITEA__DATABASE__HOST=db:5432"
	dir := writeFiles(t, map[string]string{"security": "INSTALL_LOCK=true\nSECRET_KEY=from-file"})
	secrets := []string{"GITEA__SECURITY__SECRET_KEY=generated"}
	environ := []string{
		"HOME=/data/gitea/git",
		dbHost,
		"GITEA__SECURITY__SECRET_KEY=from-env",
	}

	fresh, err := Settings(false, secrets, environ, dir)
	if err != nil {
		t.Fatal(err)
	}
	// Generated secrets go first, so the environment overrides them.
	if want := []string{
		"GITEA__SECURITY__SECRET_KEY=generated",
		"GITEA__SECURITY__INSTALL_LOCK=true",
		"GITEA__SECURITY__SECRET_KEY=from-file",
		dbHost,
		"GITEA__SECURITY__SECRET_KEY=from-env",
	}; !slices.Equal(fresh, want) {
		t.Errorf("Settings for a new app.ini =\n%q\nwant\n%q", fresh, want)
	}

	existing, err := Settings(true, secrets, environ, dir)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{
		"GITEA__SECURITY__INSTALL_LOCK=true",
		dbHost,
	}; !slices.Equal(existing, want) {
		t.Errorf("Settings for an existing app.ini =\n%q\nwant\n%q", existing, want)
	}
}

func TestInitDirs(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("covers the rootless path; root would chown the temp dir")
	}
	data := t.TempDir()
	ssh := filepath.Join(data, "git", ".ssh")
	if err := os.MkdirAll(ssh, 0o755); err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(ssh, "authorized_keys")
	if err := os.WriteFile(key, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	temp := filepath.Join(t.TempDir(), "gitea")

	if err := InitDirs(Dirs{Data: data, Temp: temp, UID: os.Geteuid()}); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{filepath.Join(data, "ssh"), filepath.Join(data, "gitea", "conf"), temp} {
		if info, err := os.Stat(dir); err != nil || !info.IsDir() {
			t.Errorf("%s was not created: %v", dir, err)
		}
	}
	for path, want := range map[string]os.FileMode{ssh: 0o700, key: 0o600, temp: 0o770} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != want {
			t.Errorf("%s mode = %o, want %o", path, got, want)
		}
	}
}
