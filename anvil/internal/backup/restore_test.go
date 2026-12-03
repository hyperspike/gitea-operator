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
	"context"
	"encoding/json"
	"errors"
	"io"
	"iter"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// fakeRestorer restores into a fresh data directory and records the
// statements run against its database.
type fakeRestorer struct {
	fakeForge
	tables     []string
	statements []string
	committed  bool
}

func (f *fakeRestorer) ConfigPath() string {
	return filepath.Join(f.layout.DataPath, appINI)
}

func (f *fakeRestorer) DatabaseTables(context.Context) ([]string, error) { return f.tables, nil }

func (f *fakeRestorer) RestoreDatabase(_ context.Context, statements iter.Seq2[string, error]) error {
	var got []string
	for s, err := range statements {
		if err != nil {
			return err // rolled back
		}
		got = append(got, s)
	}
	f.statements, f.committed = got, true
	return nil
}

func (f *fakeRestorer) BackupSource(context.Context, Source) (Store, error) {
	return nil, errors.New("unused")
}

const newINI = `APP_NAME = Gitea

[database]
HOST = new-db:5432

[security]
INSTALL_LOCK = true
SECRET_KEY = new-secret
INTERNAL_TOKEN = new-token

[server]
DOMAIN = new.example.com
`

// restoreTarget is a new instance: a data directory holding only the app.ini
// its init container wrote, and empty object stores.
func restoreTarget(t *testing.T) *fakeRestorer {
	t.Helper()
	data := t.TempDir()
	writeFiles(t, data, map[string]string{appINI: newINI})
	return &fakeRestorer{fakeForge: fakeForge{layout: &Layout{
		Database: testDB,
		DataPath: data,
		RepoPath: filepath.Join(data, "git/gitea-repositories"),
		Stores: map[string]Store{
			storeLFS:    newMemStore(nil),
			storeAttach: newMemStore(nil),
			storeAvatar: newMemStore(nil),
		},
	}}}
}

// backupOf writes a backup of testLayout to a store.
func backupOf(t *testing.T) *memStore {
	t.Helper()
	dest := newMemStore(nil)
	if _, err := Write(context.Background(), &fakeForge{layout: testLayout(t)}, dest, time.Now()); err != nil {
		t.Fatal(err)
	}
	return dest
}

func TestRestore(t *testing.T) {
	src := backupOf(t)
	target := restoreTarget(t)
	data := target.layout.DataPath

	if err := Restore(context.Background(), target, src); err != nil {
		t.Fatal(err)
	}

	read := func(rel string) string {
		b, err := os.ReadFile(filepath.Join(data, rel))
		if err != nil {
			t.Fatalf("restored %s: %v", rel, err)
		}
		return string(b)
	}
	if read("ssh/gitea.rsa") != "host key" || read("jwt/private.pem") != "jwt key" {
		t.Error("data directory not restored")
	}
	if read("git/gitea-repositories/org/repo.git/HEAD") != headRef {
		t.Error("repositories not restored")
	}
	if link, err := os.Readlink(filepath.Join(data, "app.ini")); err != nil || link != appINI {
		t.Errorf("symlink app.ini = %q, %v", link, err)
	}
	ini := read(appINI)
	if !strings.Contains(ini, "SECRET_KEY = s3cr3t") || strings.Contains(ini, "new-secret") {
		t.Errorf("app.ini doesn't carry the backup's SECRET_KEY:\n%s", ini)
	}
	if !strings.Contains(ini, "HOST = new-db:5432") || !strings.Contains(ini, "INTERNAL_TOKEN = new-token") {
		t.Errorf("app.ini lost the new instance's settings, or a secret the backup didn't have:\n%s", ini)
	}
	if got := target.layout.Stores[storeLFS].(*memStore).objects["ab/cd/oid"]; string(got) != lfsObject {
		t.Errorf("lfs object = %q", got)
	}
	if !target.committed || len(target.statements) != 1 || !strings.HasPrefix(target.statements[0], "INSERT INTO user") {
		t.Errorf("database statements = %q", target.statements)
	}
	if _, err := os.Stat(filepath.Join(data, MarkerFile)); err != nil {
		t.Errorf("no restore marker: %v", err)
	}

	// Restarting the pod finds the marker and restores nothing again, even
	// with the database now in use.
	target.tables, target.statements, target.committed = []string{"user"}, nil, false
	if err := Restore(context.Background(), target, src); err != nil {
		t.Fatalf("restore after restore: %v", err)
	}
	if target.committed {
		t.Error("restored the database twice")
	}
}

func TestRestoreRefusesAnInstanceInUse(t *testing.T) {
	target := restoreTarget(t)
	target.tables = []string{"user", "repository"}
	err := Restore(context.Background(), target, backupOf(t))
	if err == nil || !strings.Contains(err.Error(), "already has 2 tables") {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(target.layout.RepoPath, "org")); !errors.Is(err, os.ErrNotExist) {
		t.Error("restored files over an instance in use")
	}
}

func TestRestoreCorruptPart(t *testing.T) {
	for name, tc := range map[string]struct {
		corrupt func(src *memStore)
		want    string
	}{
		"damaged bytes": {
			corrupt: func(src *memStore) {
				b := slices.Clone(src.objects[DatabasePart])
				b[len(b)/2] ^= 0xff
				src.objects[DatabasePart] = b
			},
		},
		"checksum mismatch": {
			corrupt: func(src *memStore) {
				var m Manifest
				if err := json.Unmarshal(src.objects[ManifestPart], &m); err != nil {
					t.Fatal(err)
				}
				for i := range m.Parts {
					if m.Parts[i].Name == DatabasePart {
						m.Parts[i].SHA256 = strings.Repeat("0", 64)
					}
				}
				b, err := json.Marshal(m)
				if err != nil {
					t.Fatal(err)
				}
				src.objects[ManifestPart] = b
			},
			want: "corrupt",
		},
	} {
		t.Run(name, func(t *testing.T) {
			src := backupOf(t)
			tc.corrupt(src)
			target := restoreTarget(t)
			err := Restore(context.Background(), target, src)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want one containing %q", err, tc.want)
			}
			if target.committed {
				t.Error("committed a corrupt database dump")
			}
			if _, err := os.Stat(filepath.Join(target.layout.DataPath, MarkerFile)); !errors.Is(err, os.ErrNotExist) {
				t.Error("marked a failed restore done")
			}
		})
	}
}

func TestRestoreIncompleteBackup(t *testing.T) {
	src := backupOf(t)
	delete(src.objects, ManifestPart)
	if err := Restore(context.Background(), restoreTarget(t), src); err == nil || !strings.Contains(err.Error(), "incomplete") {
		t.Fatalf("err = %v", err)
	}
}

func TestUntarDirRefusesEscapes(t *testing.T) {
	dir := t.TempDir()
	outside := t.TempDir()
	// A link in the archive, then a file written through it.
	var buf strings.Builder
	if err := newTestTar(&buf, []testEntry{
		{name: "link", link: outside},
		{name: "link/pwned", body: "x"},
	}); err != nil {
		t.Fatal(err)
	}
	err := untarDir(context.Background(), strings.NewReader(buf.String()), dir, nil)
	if err == nil {
		t.Error("wrote through a symlink out of the directory")
	}
	if _, err := os.Stat(filepath.Join(outside, "pwned")); !errors.Is(err, os.ErrNotExist) {
		t.Error("a file escaped the directory")
	}

	buf.Reset()
	if err := newTestTar(&buf, []testEntry{{name: "../up", body: "x"}}); err != nil {
		t.Fatal(err)
	}
	if err := untarDir(context.Background(), strings.NewReader(buf.String()), dir, nil); err == nil {
		t.Error("accepted ../up")
	}
}

func TestSplitSQL(t *testing.T) {
	big := strings.Repeat("x", 200_000)
	dump := "/*Generated by xorm 2026-12-02, from postgres to postgres*/\n\n" +
		"CREATE TABLE IF NOT EXISTS \"user\" (\"id\" BIGSERIAL PRIMARY KEY);\n" +
		"-- a comment; with a semicolon\n" +
		"INSERT INTO \"issue\" (\"content\") VALUES ('it''s; -- not /* a comment */');\n" +
		"INSERT INTO \"issue\" (\"content\") VALUES ('line' || e'\\x0a' || 'two');\n" +
		"INSERT INTO \"attachment\" (\"blob\") VALUES ('\\x00ff');\n" +
		"INSERT INTO \"issue\" (\"content\") VALUES ('" + big + "');\n" +
		"INSERT INTO \"version\" (\"id\", \"version\") VALUES (1, 321)"
	var got []string
	for s, err := range SplitSQL(strings.NewReader(dump)) {
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, s)
	}
	want := []string{
		`CREATE TABLE IF NOT EXISTS "user" ("id" BIGSERIAL PRIMARY KEY)`,
		`INSERT INTO "issue" ("content") VALUES ('it''s; -- not /* a comment */')`,
		`INSERT INTO "issue" ("content") VALUES ('line' || e'\x0a' || 'two')`,
		`INSERT INTO "attachment" ("blob") VALUES ('\x00ff')`,
		`INSERT INTO "issue" ("content") VALUES ('` + big + `')`,
		`INSERT INTO "version" ("id", "version") VALUES (1, 321)`,
	}
	if !slices.Equal(got, want) {
		for i := range max(len(got), len(want)) {
			var g, w string
			if i < len(got) {
				g = got[i][:min(len(got[i]), 80)]
			}
			if i < len(want) {
				w = want[i][:min(len(want[i]), 80)]
			}
			t.Errorf("statement %d = %q, want %q", i, g, w)
		}
	}
}

func TestSplitSQLErrors(t *testing.T) {
	for name, tc := range map[string]struct {
		r    io.Reader
		want string
	}{
		"unterminated string":  {strings.NewReader("INSERT INTO t VALUES ('oops);"), "inside a string"},
		"unterminated comment": {strings.NewReader("/* never closed"), "inside a comment"},
		"read error":           {io.MultiReader(strings.NewReader("SELECT 1;"), errReader{}), "disk on fire"},
	} {
		t.Run(name, func(t *testing.T) {
			var err error
			for _, e := range SplitSQL(tc.r) {
				if e != nil {
					err = e
				}
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("disk on fire") }

func TestSetvalSQL(t *testing.T) {
	got := SetvalSQL(`"user"`, `"id"`, "public.user_id_seq")
	want := `SELECT setval('public.user_id_seq', COALESCE((SELECT MAX("id") FROM "user"), 0) + 1, false)`
	if got != want {
		t.Errorf("SetvalSQL = %s", got)
	}
}

func TestMergeSecrets(t *testing.T) {
	old := `[security]
SECRET_KEY=old-secret
INTERNAL_TOKEN = old-token

[oauth2]
JWT_SECRET = old-jwt

[server]
LFS_JWT_SECRET = old-lfs
DOMAIN = old.example.com
`
	got := MergeSecrets(newINI, old)
	for _, want := range []string{
		"SECRET_KEY = old-secret", "INTERNAL_TOKEN = old-token", "LFS_JWT_SECRET = old-lfs",
		"[oauth2]\nJWT_SECRET = old-jwt", "DOMAIN = new.example.com", "HOST = new-db:5432", "INSTALL_LOCK = true",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("merged app.ini lacks %q:\n%s", want, got)
		}
	}
	for _, gone := range []string{"new-secret", "new-token", "old.example.com"} {
		if strings.Contains(got, gone) {
			t.Errorf("merged app.ini has %q:\n%s", gone, got)
		}
	}
	// The LFS secret goes in [server], not after [security]'s keys.
	server := got[strings.Index(got, "[server]"):]
	if !strings.Contains(server, "LFS_JWT_SECRET") {
		t.Errorf("LFS_JWT_SECRET outside [server]:\n%s", got)
	}
	if MergeSecrets(newINI, "") != newINI {
		t.Error("a backup without secrets changed app.ini")
	}
}

type testEntry struct{ name, body, link string }

// newTestTar writes a gzip-free tar archive of entries to w.
func newTestTar(w io.Writer, entries []testEntry) error {
	tw := tar.NewWriter(w)
	for _, e := range entries {
		hdr := &tar.Header{Name: e.name, Mode: 0o644, Size: int64(len(e.body)), Typeflag: tar.TypeReg}
		if e.link != "" {
			hdr = &tar.Header{Name: e.name, Linkname: e.link, Typeflag: tar.TypeSymlink}
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if _, err := io.WriteString(tw, e.body); err != nil {
			return err
		}
	}
	return tw.Close()
}
