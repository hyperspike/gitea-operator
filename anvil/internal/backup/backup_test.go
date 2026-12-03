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

package backup

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// Names shared by the backup and restore tests.
const (
	// appINI is where the forge's config sits in its data directory.
	appINI      = "gitea/conf/app.ini"
	testDB      = "postgres"
	headRef     = "ref: refs/heads/main\n"
	lfsObject   = "lfs object"
	storeLFS    = "lfs"
	storeAttach = "attachments"
	storeAvatar = "avatars"
)

// memStore is an in-memory object store.
type memStore struct {
	mu      sync.Mutex
	objects map[string][]byte
	// failOn makes Save of that path fail after reading it.
	failOn string
}

func newMemStore(objects map[string]string) *memStore {
	m := &memStore{objects: map[string][]byte{}}
	for k, v := range objects {
		m.objects[k] = []byte(v)
	}
	return m
}

func (m *memStore) Iterate(fn func(path string, size int64, r io.Reader) error) error {
	for _, k := range slices.Sorted(maps.Keys(m.objects)) {
		if err := fn(k, int64(len(m.objects[k])), bytes.NewReader(m.objects[k])); err != nil {
			return err
		}
	}
	return nil
}

func (m *memStore) Open(path string) (io.ReadCloser, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.objects[path]
	if !ok {
		return nil, os.ErrNotExist
	}
	return io.NopCloser(bytes.NewReader(b)), nil
}

func (m *memStore) Save(path string, r io.Reader, _ int64) (int64, error) {
	b, err := io.ReadAll(r)
	if err != nil {
		return 0, err
	}
	if path == m.failOn {
		return 0, errors.New("bucket unavailable")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.objects[path] = b
	return int64(len(b)), nil
}

type fakeForge struct {
	layout *Layout
	dbErr  error
}

func (f *fakeForge) BackupLayout(context.Context) (*Layout, error) { return f.layout, nil }

func (f *fakeForge) DumpDatabase(_ context.Context, w io.Writer) error {
	if f.dbErr != nil {
		return f.dbErr
	}
	_, err := io.WriteString(w, "INSERT INTO user VALUES (1, 'gitea');\n")
	return err
}

func (f *fakeForge) BackupDestination(context.Context, string, string) (Store, error) {
	return nil, errors.New("unused")
}

func writeFiles(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// untar returns the regular files in a gzipped tar archive.
func untar(t *testing.T, b []byte) map[string]string {
	t.Helper()
	gz, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	out := map[string]string{}
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		switch hdr.Typeflag {
		case tar.TypeReg:
			c, err := io.ReadAll(tr)
			if err != nil {
				t.Fatal(err)
			}
			out[hdr.Name] = string(c)
		case tar.TypeSymlink:
			out[hdr.Name] = "-> " + hdr.Linkname
		}
	}
}

func gunzip(t *testing.T, b []byte) string {
	t.Helper()
	gz, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	c, err := io.ReadAll(gz)
	if err != nil {
		t.Fatal(err)
	}
	return string(c)
}

func testLayout(t *testing.T) *Layout {
	data := t.TempDir()
	writeFiles(t, data, map[string]string{
		appINI:                     "[security]\nSECRET_KEY = s3cr3t\n",
		"ssh/gitea.rsa":            "host key",
		"jwt/private.pem":          "jwt key",
		"git/.ssh/authorized_keys": "ssh-ed25519 AAAA",
		"git/gitea-repositories/org/repo.git/HEAD":   headRef,
		"git/gitea-repositories/org/repo.wiki.git/x": "wiki",
		"log/gitea.log":               "noise",
		"indexers/issues.bleve/store": "rebuildable",
		"sessions/abc":                "session",
		"tmp/upload":                  "transient",
		"lfs/ab/cd/oid":               "local lfs object",
	})
	if err := os.Symlink(appINI, filepath.Join(data, "app.ini")); err != nil {
		t.Fatal(err)
	}
	return &Layout{
		Database: testDB,
		DataPath: data,
		RepoPath: filepath.Join(data, "git/gitea-repositories"),
		Exclude: []string{
			filepath.Join(data, "log"),
			filepath.Join(data, "indexers"),
			filepath.Join(data, "sessions"),
			filepath.Join(data, "tmp"),
			filepath.Join(data, "lfs"),
			"",
		},
		Stores: map[string]Store{
			storeLFS:    newMemStore(map[string]string{"ab/cd/oid": lfsObject}),
			storeAttach: newMemStore(map[string]string{"1/2/uuid": "attachment"}),
			storeAvatar: newMemStore(nil),
		},
	}
}

func TestWrite(t *testing.T) {
	layout := testLayout(t)
	dest := newMemStore(nil)
	now := time.Date(2026, 12, 2, 3, 0, 0, 0, time.UTC)

	m, err := Write(context.Background(), &fakeForge{layout: layout}, dest, now)
	if err != nil {
		t.Fatal(err)
	}

	wantParts := []string{
		DatabasePart, DataPart, ReposPart,
		"storage/attachments.tar.gz", "storage/avatars.tar.gz", "storage/lfs.tar.gz",
		ManifestPart,
	}
	if got := slices.Sorted(maps.Keys(dest.objects)); !slices.Equal(got, slices.Sorted(slices.Values(wantParts))) {
		t.Fatalf("parts = %v, want %v", got, wantParts)
	}

	if got := gunzip(t, dest.objects[DatabasePart]); !strings.Contains(got, "INSERT INTO user") {
		t.Errorf("database part = %q", got)
	}

	data := untar(t, dest.objects[DataPart])
	for _, want := range []string{appINI, "ssh/gitea.rsa", "jwt/private.pem", "git/.ssh/authorized_keys"} {
		if _, ok := data[want]; !ok {
			t.Errorf("data part is missing %s", want)
		}
	}
	if data["app.ini"] != "-> "+appINI {
		t.Errorf("symlink app.ini = %q, want a link to gitea/conf/app.ini", data["app.ini"])
	}
	for name := range data {
		for _, left := range []string{"git/gitea-repositories/", "log/", "indexers/", "sessions/", "tmp/", "lfs/"} {
			if strings.HasPrefix(name, left) {
				t.Errorf("data part has excluded %s", name)
			}
		}
	}

	repos := untar(t, dest.objects[ReposPart])
	if repos["org/repo.git/HEAD"] != headRef || repos["org/repo.wiki.git/x"] != "wiki" {
		t.Errorf("repos part = %v", repos)
	}

	if lfs := untar(t, dest.objects["storage/lfs.tar.gz"]); lfs["ab/cd/oid"] != lfsObject {
		t.Errorf("lfs part = %v", lfs)
	}

	var got Manifest
	if err := json.Unmarshal(dest.objects[ManifestPart], &got); err != nil {
		t.Fatal(err)
	}
	if got.Format != FormatVersion || got.Database != testDB || !got.CreatedAt.Equal(now) {
		t.Errorf("manifest = %+v", got)
	}
	if !slices.Equal(got.Stores, []string{"attachments", "avatars", "lfs"}) {
		t.Errorf("manifest stores = %v", got.Stores)
	}
	if len(got.Parts) != len(wantParts)-1 {
		t.Fatalf("manifest parts = %v", got.Parts)
	}
	for _, p := range got.Parts {
		sum := sha256.Sum256(dest.objects[p.Name])
		if p.SHA256 != hex.EncodeToString(sum[:]) || p.Size != int64(len(dest.objects[p.Name])) {
			t.Errorf("manifest part %s: size %d sha256 %s don't match what was stored", p.Name, p.Size, p.SHA256)
		}
	}
	if m.Size() == 0 || m.Size() != got.Size() {
		t.Errorf("size = %d", m.Size())
	}
	if p := got.Parts[slices.IndexFunc(got.Parts, func(p Part) bool { return p.Name == ReposPart })]; p.Files != 2 {
		t.Errorf("repos part files = %d, want 2", p.Files)
	}
}

func TestWriteFailureLeavesNoManifest(t *testing.T) {
	for name, tc := range map[string]struct {
		forge *fakeForge
		dest  *memStore
	}{
		"database dump fails": {
			forge: &fakeForge{dbErr: errors.New("connection refused")},
			dest:  newMemStore(nil),
		},
		"upload fails": {
			forge: &fakeForge{},
			dest:  &memStore{objects: map[string][]byte{}, failOn: ReposPart},
		},
	} {
		t.Run(name, func(t *testing.T) {
			tc.forge.layout = testLayout(t)
			if _, err := Write(context.Background(), tc.forge, tc.dest, time.Now()); err == nil {
				t.Fatal("Write succeeded")
			}
			if _, ok := tc.dest.objects[ManifestPart]; ok {
				t.Error("a failed backup has a manifest")
			}
		})
	}
}

func TestWriteCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Write(ctx, &fakeForge{layout: testLayout(t)}, newMemStore(nil), time.Now()); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

func TestExcluded(t *testing.T) {
	ex := []string{"/data/log", "/data/git/gitea-repositories/"}
	for path, want := range map[string]bool{
		"/data/log":                          true,
		"/data/log/gitea.log":                true,
		"/data/logs":                         false,
		"/data/git/gitea-repositories/a.git": true,
		"/data/git/.ssh":                     false,
	} {
		if got := excluded(path, ex); got != want {
			t.Errorf("excluded(%q) = %v, want %v", path, got, want)
		}
	}
}

func TestCheckTables(t *testing.T) {
	const user = "user"
	if err := CheckTables([]string{user, "Repository", "version"}, []string{user, "repository"}); err != nil {
		t.Errorf("known tables: %v", err)
	}
	err := CheckTables([]string{user}, []string{user, "action_run", "action_task"})
	if err == nil || !strings.Contains(err.Error(), "action_run, action_task") {
		t.Errorf("err = %v, want it to name the missing tables", err)
	}
}

func TestSessionPath(t *testing.T) {
	if got := SessionPath("file", `{"ProviderConfig":"/data/sessions"}`); got != "/data/sessions" {
		t.Errorf("file sessions = %q", got)
	}
	if got := SessionPath("redis", `{"ProviderConfig":"redis://x"}`); got != "" {
		t.Errorf("redis sessions = %q, want none", got)
	}
}

// TestTarDirStaysInside archives links that point out of the directory as
// links: the forge can write the data directory, so it mustn't be able to
// make a backup carry files from elsewhere in anvil's container.
func TestTarDirStaysInside(t *testing.T) {
	outside := t.TempDir()
	writeFiles(t, outside, map[string]string{"secret": "not for backups"})
	data := t.TempDir()
	writeFiles(t, data, map[string]string{appINI: "ini"})
	if err := os.Symlink(filepath.Join(outside, "secret"), filepath.Join(data, "file-link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(data, "dir-link")); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	if _, err := tarDir(context.Background(), gz, data, nil); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	got := untar(t, buf.Bytes())
	for name, content := range got {
		if strings.Contains(content, "not for backups") {
			t.Errorf("%s carries a file from outside the data directory", name)
		}
	}
	if got["file-link"] != "-> "+filepath.Join(outside, "secret") || got["dir-link"] != "-> "+outside {
		t.Errorf("links = %q, %q; want them archived as links", got["file-link"], got["dir-link"])
	}
	if got[appINI] != "ini" {
		t.Errorf("app.ini = %q", got[appINI])
	}
}

func TestTarDirMissing(t *testing.T) {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	n, err := tarDir(context.Background(), gz, filepath.Join(t.TempDir(), "no-repos-yet"), nil)
	if err != nil || n != 0 {
		t.Fatalf("tarDir = %d, %v; want an empty archive", n, err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	if got := untar(t, buf.Bytes()); len(got) != 0 {
		t.Errorf("archive = %v, want empty", got)
	}
}
