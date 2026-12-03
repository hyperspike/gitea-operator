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

// Package backup writes a backup of a forge: what "gitea dump" and "forgejo
// dump" write, as separate compressed parts in object storage rather than one
// zip, plus the object stores the dump commands leave out (avatars, Actions
// logs and artifacts).
//
// A backup at <path> in the backup bucket is:
//
//	database.sql.gz       the forge's own SQL dump of its tables
//	data.tar.gz           the data directory (APP_DATA_PATH), including
//	                      custom/ and conf/app.ini, without the parts below,
//	                      logs, indexers, file sessions or repository archives
//	repos.tar.gz          the repositories (REPOSITORY ROOT), with wikis
//	storage/<name>.tar.gz each object store, read through the forge's storage
//	                      layer, so local or in a bucket alike
//	manifest.json         written last: a backup without one is incomplete
//
// The parts are taken one after another while the forge runs, as the dump
// commands do, so the repositories can be slightly ahead of the database.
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
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// FormatVersion is the version of the backup layout, recorded in the
// manifest. Raise it when the layout changes incompatibly.
const FormatVersion = 1

// Part names.
const (
	DatabasePart = "database.sql.gz"
	DataPart     = "data.tar.gz"
	ReposPart    = "repos.tar.gz"
	StoragePart  = "storage/"
	ManifestPart = "manifest.json"
)

// Store is an object store of the forge, or the backup destination.
type Store interface {
	// Iterate calls fn for every object in the store with its path, size
	// and contents.
	Iterate(fn func(path string, size int64, r io.Reader) error) error
	// Save writes path from r, of size bytes or -1 when unknown, and
	// returns the bytes written.
	Save(path string, r io.Reader, size int64) (int64, error)
	// Open reads path.
	Open(path string) (io.ReadCloser, error)
}

// Layout is where the forge keeps what a backup holds.
type Layout struct {
	// Database is the database type, e.g. "postgres".
	Database string
	// DataPath is the data directory, APP_DATA_PATH.
	DataPath string
	// RepoPath is the repository root.
	RepoPath string
	// Exclude are absolute paths left out of the data directory's part:
	// paths backed up as their own part, and what the forge rebuilds.
	Exclude []string
	// Stores are the forge's object stores by name, e.g. "lfs".
	Stores map[string]Store
}

// Forge is what a backup needs from the forge. Each backend implements it
// with the forge's own packages, the ones its dump command uses.
type Forge interface {
	// BackupLayout loads the forge's settings and opens its object stores.
	BackupLayout(ctx context.Context) (*Layout, error)
	// DumpDatabase writes the forge's tables to w as SQL, as the dump
	// command does.
	DumpDatabase(ctx context.Context, w io.Writer) error
	// BackupDestination opens bucket with the forge's own object storage
	// settings and credentials, saving under prefix.
	BackupDestination(ctx context.Context, bucket, prefix string) (Store, error)
}

// Part describes one written part.
type Part struct {
	Name string `json:"name"`
	// Size is the compressed size in bytes.
	Size int64 `json:"size"`
	// SHA256 is the hex SHA-256 of the part as stored.
	SHA256 string `json:"sha256"`
	// Files is how many files and objects the part holds, for archives.
	Files int64 `json:"files,omitempty"`
}

// Manifest describes a complete backup.
type Manifest struct {
	Format    int       `json:"format"`
	CreatedAt time.Time `json:"createdAt"`
	Database  string    `json:"database"`
	// Stores are the object stores backed up, by name.
	Stores []string `json:"stores"`
	Parts  []Part   `json:"parts"`
}

// Size is the total size of the backup's parts.
func (m *Manifest) Size() int64 {
	var n int64
	for _, p := range m.Parts {
		n += p.Size
	}
	return n
}

// Write writes a backup of the forge to dest.
func Write(ctx context.Context, f Forge, dest Store, now time.Time) (*Manifest, error) {
	layout, err := f.BackupLayout(ctx)
	if err != nil {
		return nil, fmt.Errorf("load forge settings: %w", err)
	}
	m := &Manifest{Format: FormatVersion, CreatedAt: now.UTC(), Database: layout.Database}

	add := func(name string, write func(w io.Writer) (int64, error)) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		slog.Info("backing up", slog.String("part", name))
		p, err := savePart(dest, name, write)
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		m.Parts = append(m.Parts, p)
		return nil
	}

	if err := add(DatabasePart, func(w io.Writer) (int64, error) {
		return 0, f.DumpDatabase(ctx, w)
	}); err != nil {
		return nil, err
	}
	exclude := slices.Clone(layout.Exclude)
	exclude = append(exclude, layout.RepoPath)
	if err := add(DataPart, func(w io.Writer) (int64, error) {
		return tarDir(ctx, w, layout.DataPath, exclude)
	}); err != nil {
		return nil, err
	}
	if err := add(ReposPart, func(w io.Writer) (int64, error) {
		return tarDir(ctx, w, layout.RepoPath, nil)
	}); err != nil {
		return nil, err
	}
	for _, name := range slices.Sorted(maps.Keys(layout.Stores)) {
		store := layout.Stores[name]
		if err := add(StoragePart+name+".tar.gz", func(w io.Writer) (int64, error) {
			return tarStore(ctx, w, store)
		}); err != nil {
			return nil, err
		}
		m.Stores = append(m.Stores, name)
	}

	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, err
	}
	if _, err := dest.Save(ManifestPart, bytes.NewReader(b), int64(len(b))); err != nil {
		return nil, fmt.Errorf("%s: %w", ManifestPart, err)
	}
	return m, nil
}

// countingWriter counts and hashes what passes through it.
type countingWriter struct {
	w    io.Writer
	n    int64
	hash io.Writer
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	_, _ = c.hash.Write(p[:n])
	return n, err
}

// savePart streams write's output, gzipped, to dest as name. write returns
// how many files it wrote, if it writes an archive.
func savePart(dest Store, name string, write func(w io.Writer) (int64, error)) (Part, error) {
	pr, pw := io.Pipe()
	h := sha256.New()
	counter := &countingWriter{w: pw, hash: h}
	done := make(chan int64, 1)
	go func() {
		gz := gzip.NewWriter(counter)
		n, err := write(gz)
		err = errors.Join(err, gz.Close())
		_ = pw.CloseWithError(err)
		done <- n
	}()
	if _, err := dest.Save(name, pr, -1); err != nil {
		// Unblock the writer if Save gave up early.
		_ = pr.CloseWithError(err)
		return Part{}, err
	}
	files := <-done
	return Part{Name: name, Size: counter.n, SHA256: hex.EncodeToString(h.Sum(nil)), Files: files}, nil
}

// excluded reports whether path is one of exclude or under one.
func excluded(path string, exclude []string) bool {
	for _, e := range exclude {
		if e == "" {
			continue
		}
		e = filepath.Clean(e)
		if path == e || strings.HasPrefix(path, e+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

// tarDir writes the tree at dir, but not the paths in exclude, to w as a tar
// archive with paths relative to dir. A missing dir is an empty archive.
// Files the running forge removes while the archive is written are skipped.
//
// The forge can write dir, so everything is reached through an os.Root: a
// directory or file swapped for a symlink mid-walk can't lead outside dir.
// Symlinks inside dir are archived as links, not followed.
func tarDir(ctx context.Context, w io.Writer, dir string, exclude []string) (int64, error) {
	tw := tar.NewWriter(w)
	dir = filepath.Clean(dir)
	root, err := os.OpenRoot(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, tw.Close()
	}
	if err != nil {
		return 0, err
	}
	defer func() { _ = root.Close() }()
	var files int64
	err = fs.WalkDir(root.FS(), ".", func(rel string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		if excluded(filepath.Join(dir, filepath.FromSlash(rel)), exclude) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		n, err := tarEntry(tw, root, rel, d)
		files += n
		return err
	})
	if err != nil {
		return files, err
	}
	return files, tw.Close()
}

// tarEntry writes one entry of tarDir, and returns 1 for a regular file.
func tarEntry(tw *tar.Writer, root *os.Root, rel string, d fs.DirEntry) (int64, error) {
	info, err := d.Info()
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	switch {
	case info.Mode()&fs.ModeSymlink != 0:
		link, err := root.Readlink(rel)
		if err != nil {
			return 0, nil //nolint:nilerr // removed while walking
		}
		return 0, writeHeader(tw, info, link, rel)
	case info.IsDir():
		return 0, writeHeader(tw, info, "", rel)
	case !info.Mode().IsRegular():
		return 0, nil // sockets, pipes and devices aren't data
	}
	file, err := root.Open(rel)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	defer func() { _ = file.Close() }()
	// What was opened may not be what was listed: check it is still a
	// regular file (reading a pipe would block), and take its size now.
	if info, err = file.Stat(); err != nil {
		return 0, err
	}
	if !info.Mode().IsRegular() {
		return 0, nil
	}
	if err := writeHeader(tw, info, "", rel); err != nil {
		return 0, err
	}
	return 1, copyExactly(tw, file, info.Size(), rel)
}

func writeHeader(tw *tar.Writer, info fs.FileInfo, link, rel string) error {
	hdr, err := tar.FileInfoHeader(info, link)
	if err != nil {
		return err
	}
	hdr.Name = rel
	if info.IsDir() {
		hdr.Name += "/"
	}
	// Owners are the forge's UID either way; names would only differ.
	hdr.Uname, hdr.Gname = "", ""
	return tw.WriteHeader(hdr)
}

// copyExactly copies size bytes of r, which the header promised. A file that
// shrank after it was stat'ed is padded, and one that grew is cut, so the
// archive stays readable; either is logged, as the file is then inconsistent.
func copyExactly(w io.Writer, r io.Reader, size int64, name string) error {
	n, err := io.Copy(w, io.LimitReader(r, size))
	if err != nil {
		return err
	}
	if n < size {
		slog.Warn("file shrank while backing it up", slog.String("file", name))
		_, err = io.CopyN(w, zeros{}, size-n)
	}
	return err
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

// tarStore writes every object in store to w as a tar archive.
func tarStore(ctx context.Context, w io.Writer, store Store) (int64, error) {
	tw := tar.NewWriter(w)
	var files int64
	err := store.Iterate(func(path string, size int64, r io.Reader) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := tw.WriteHeader(&tar.Header{
			Typeflag: tar.TypeReg,
			Name:     strings.TrimPrefix(filepath.ToSlash(path), "/"),
			Size:     size,
			Mode:     0o640,
		}); err != nil {
			return err
		}
		files++
		return copyExactly(tw, r, size, path)
	})
	if err != nil {
		return files, err
	}
	return files, tw.Close()
}
