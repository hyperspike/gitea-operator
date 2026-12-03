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
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"iter"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

// MarkerFile, in the data directory, records that a restore completed. Its
// presence makes later restores of the same pod no-ops.
const MarkerFile = ".anvil-restored"

// Restorer is what a restore needs from the forge, beyond what a backup does.
type Restorer interface {
	Forge
	// ConfigPath is the forge's app.ini.
	ConfigPath() string
	// DatabaseTables lists the tables in the forge's database.
	DatabaseTables(ctx context.Context) ([]string, error)
	// RestoreDatabase runs statements in one transaction and, on Postgres,
	// resets each serial sequence past the restored rows' ids (the dump
	// inserts ids explicitly, which doesn't advance them).
	RestoreDatabase(ctx context.Context, statements iter.Seq2[string, error]) error
	// BackupSource opens a backup's files for reading, with the forge's own
	// object storage credentials. Empty endpoint or region keep the forge's.
	BackupSource(ctx context.Context, src Source) (Store, error)
}

// Source is where a backup's files are.
type Source struct {
	Endpoint, Region, Bucket, Path string
	// Type is the object storage type, as in the Backup's destination.
	Type string
	// Token is the operator's token for the bucket, on Azure.
	Token string
}

// Restore restores the backup in src into a new forge: the data directory
// (keeping the new app.ini, with the backup's secrets merged in), the
// repositories, the object stores, then the database. It refuses a database
// that already has tables, so it can't overwrite a forge that's in use; the
// database goes last, in one transaction, so a failed restore can be retried.
func Restore(ctx context.Context, f Restorer, src Store) error {
	layout, err := f.BackupLayout(ctx)
	if err != nil {
		return fmt.Errorf("load forge settings: %w", err)
	}
	marker := filepath.Join(layout.DataPath, MarkerFile)
	if _, err := os.Stat(marker); err == nil {
		slog.Info("already restored", slog.String("marker", marker))
		return nil
	}
	m, err := readManifest(src)
	if err != nil {
		return err
	}
	if m.Database != layout.Database {
		return fmt.Errorf("the backup is of a %s database, and the forge uses %s", m.Database, layout.Database)
	}
	tables, err := f.DatabaseTables(ctx)
	if err != nil {
		return fmt.Errorf("list database tables: %w", err)
	}
	if len(tables) > 0 {
		return fmt.Errorf("the database already has %d tables; restore only into a new instance", len(tables))
	}

	config := f.ConfigPath()
	configRel, err := filepath.Rel(layout.DataPath, config)
	if err != nil || strings.HasPrefix(configRel, "..") {
		return fmt.Errorf("app.ini %s isn't in the data directory %s", config, layout.DataPath)
	}
	var oldConfig []byte
	if err := withPart(src, m, DataPart, func(r io.Reader) error {
		return untarDir(ctx, r, layout.DataPath, func(name string, r io.Reader) (bool, error) {
			if name != filepath.ToSlash(configRel) {
				return false, nil
			}
			oldConfig, err = io.ReadAll(r)
			return true, err
		})
	}); err != nil {
		return err
	}
	if oldConfig == nil {
		return fmt.Errorf("%s has no %s", DataPart, configRel)
	}
	if err := mergeConfig(config, oldConfig); err != nil {
		return fmt.Errorf("carry the backup's secrets into %s: %w", config, err)
	}
	if err := withPart(src, m, ReposPart, func(r io.Reader) error {
		return untarDir(ctx, r, layout.RepoPath, nil)
	}); err != nil {
		return err
	}
	for _, name := range m.Stores {
		store, ok := layout.Stores[name]
		if !ok {
			slog.Warn("skipping an object store the forge doesn't have enabled", slog.String("store", name))
			continue
		}
		if err := withPart(src, m, StoragePart+name+".tar.gz", func(r io.Reader) error {
			return untarStore(ctx, r, store)
		}); err != nil {
			return err
		}
	}
	if err := withPart(src, m, DatabasePart, func(r io.Reader) error {
		return f.RestoreDatabase(ctx, SplitSQL(r))
	}); err != nil {
		return err
	}
	return os.WriteFile(marker, []byte(time.Now().UTC().Format(time.RFC3339)+"\n"), 0o600)
}

func readManifest(src Store) (*Manifest, error) {
	r, err := src.Open(ManifestPart)
	if err != nil {
		return nil, fmt.Errorf("%s: %w (an incomplete backup has none)", ManifestPart, err)
	}
	defer func() { _ = r.Close() }()
	m := &Manifest{}
	if err := json.NewDecoder(r).Decode(m); err != nil {
		return nil, fmt.Errorf("%s: %w", ManifestPart, err)
	}
	if m.Format != FormatVersion {
		return nil, fmt.Errorf("backup format %d, anvil reads %d", m.Format, FormatVersion)
	}
	return m, nil
}

// withPart calls fn with the uncompressed contents of a part, and fails if
// the part's SHA-256 isn't the manifest's. The check is made once fn has read
// everything, so fn must not commit anything it can't redo: the restore is
// retried from the start.
func withPart(src Store, m *Manifest, name string, fn func(io.Reader) error) error {
	var want *Part
	for i := range m.Parts {
		if m.Parts[i].Name == name {
			want = &m.Parts[i]
		}
	}
	if want == nil {
		return fmt.Errorf("the manifest has no %s", name)
	}
	slog.Info("restoring", slog.String("part", name))
	rc, err := src.Open(name)
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	defer func() { _ = rc.Close() }()
	h := sha256.New()
	gz, err := gzip.NewReader(io.TeeReader(rc, h))
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	vr := &verifyingReader{r: gz, raw: rc, h: h, want: want.SHA256, name: name}
	if err := fn(vr); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	// Drain what fn left, such as tar padding, so the whole part is hashed.
	if _, err := io.Copy(io.Discard, vr); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return vr.check()
}

// verifyingReader reads a gzipped part and, at its end, checks the hash of
// the compressed bytes, so a reader that consumes to EOF sees a corrupt part
// as an error before it finishes.
type verifyingReader struct {
	r    io.Reader
	raw  io.Reader
	h    hash.Hash
	want string
	name string
	done bool
}

func (v *verifyingReader) Read(p []byte) (int, error) {
	n, err := v.r.Read(p)
	if errors.Is(err, io.EOF) {
		if cerr := v.check(); cerr != nil {
			return n, cerr
		}
	}
	return n, err
}

func (v *verifyingReader) check() error {
	if v.done {
		return nil
	}
	// gzip stops at its trailer; hash anything after it too.
	if _, err := io.Copy(v.h, v.raw); err != nil {
		return err
	}
	v.done = true
	if got := hex.EncodeToString(v.h.Sum(nil)); got != v.want {
		return fmt.Errorf("%s is corrupt: sha256 %s, the manifest says %s", v.name, got, v.want)
	}
	return nil
}

// untarDir extracts a tar archive into dir, which it creates. take, if set,
// is offered each regular file first, by its slash-separated name; when it
// returns true the file isn't written. Everything is written through an
// os.Root, so no entry, nor a symlink an earlier entry made, can lead
// outside dir.
func untarDir(ctx context.Context, r io.Reader, dir string, take func(name string, r io.Reader) (bool, error)) error {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	tr := tar.NewReader(r)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		name := path.Clean(strings.TrimSuffix(hdr.Name, "/"))
		if name == "." || path.IsAbs(name) || name == ".." || strings.HasPrefix(name, "../") {
			return fmt.Errorf("refusing archive entry %q", hdr.Name)
		}
		rel := filepath.FromSlash(name)
		mode := hdr.FileInfo().Mode().Perm()
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := root.MkdirAll(rel, mode|0o700); err != nil {
				return err
			}
		case tar.TypeSymlink:
			if err := root.MkdirAll(filepath.Dir(rel), 0o750); err != nil {
				return err
			}
			if err := root.Remove(rel); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
			if err := root.Symlink(hdr.Linkname, rel); err != nil {
				return err
			}
		case tar.TypeReg:
			if take != nil {
				taken, err := take(name, tr)
				if err != nil {
					return err
				}
				if taken {
					continue
				}
			}
			if err := writeFile(root, rel, mode, tr); err != nil {
				return err
			}
			if err := root.Chtimes(rel, hdr.ModTime, hdr.ModTime); err != nil {
				return err
			}
		default:
			slog.Warn("skipping archive entry", slog.String("name", hdr.Name))
		}
	}
}

func writeFile(root *os.Root, rel string, mode fs.FileMode, r io.Reader) error {
	if err := root.MkdirAll(filepath.Dir(rel), 0o750); err != nil {
		return err
	}
	// A symlink left where the file goes would be followed: replace it.
	if info, err := root.Lstat(rel); err == nil && info.Mode()&fs.ModeSymlink != 0 {
		if err := root.Remove(rel); err != nil {
			return err
		}
	}
	f, err := root.OpenFile(rel, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode|0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, r); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// untarStore writes each file in a tar archive to store.
func untarStore(ctx context.Context, r io.Reader, store Store) error {
	tr := tar.NewReader(r)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		if _, err := store.Save(hdr.Name, tr, hdr.Size); err != nil {
			return fmt.Errorf("%s: %w", hdr.Name, err)
		}
	}
}
