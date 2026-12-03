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

// Package forgeinit prepares a forge's data volume and app.ini before it
// starts. The operator runs it from anvil's init containers, so the forge
// image needs no shell or tools of its own.
package forgeinit

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

// Dirs are the paths InitDirs prepares.
type Dirs struct {
	// Data is the forge's data volume.
	Data string
	// Temp is the forge's temporary directory (GITEA_TEMP).
	Temp string
	// UID owns the data volume. The forge images run as this user.
	UID int
}

// InitDirs creates the directories the forge expects on its data volume.
// Run as root, as in a rootful pod, it gives the volume to d.UID and makes it
// private to that user. Run as d.UID, as in a rootless pod where fsGroup
// grants access, it tightens the SSH files that user owns: a previous
// root-mode pod may have left root-owned files that only root could change.
func InitDirs(d Dirs) error {
	ssh := filepath.Join(d.Data, "git", ".ssh")
	for _, dir := range []string{ssh, filepath.Join(d.Data, "ssh"), filepath.Join(d.Data, "gitea", "conf"), d.Temp} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	if err := addMode(d.Temp, 0o770); err != nil {
		return err
	}
	if os.Geteuid() != 0 {
		return privateOwned(ssh, os.Geteuid())
	}
	// /data/git/.ssh is under /data, so one walk makes both private.
	if err := walkNoFollow(d.Data, func(path string, info fs.FileInfo) error {
		if info.Mode()&fs.ModeSymlink == 0 {
			// Owner only; files keep the execute bit git hooks need.
			if err := os.Chmod(path, 0o700); err != nil { // #nosec G302 -- private to the git user; hooks must stay executable
				return err
			}
		}
		return os.Lchown(path, d.UID, -1)
	}); err != nil {
		return err
	}
	return os.Chown(d.Temp, d.UID, d.UID)
}

// privateOwned removes group and other access from the files under root that
// uid owns.
func privateOwned(root string, uid int) error {
	return walkNoFollow(root, func(path string, info fs.FileInfo) error {
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok || int(st.Uid) != uid || info.Mode()&fs.ModeSymlink != 0 {
			return nil
		}
		return os.Chmod(path, info.Mode().Perm()&^0o077)
	})
}

// walkNoFollow calls fn for root and everything under it, without following
// symbolic links.
func walkNoFollow(root string, fn func(string, fs.FileInfo) error) error {
	return filepath.WalkDir(root, func(path string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := e.Info()
		if err != nil {
			return err
		}
		return fn(path, info)
	})
}

func addMode(path string, mode fs.FileMode) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	return os.Chmod(path, info.Mode().Perm()|mode)
}

// Settings returns the app.ini settings to apply, as GITEA__section__KEY=value,
// in the order they apply, so later ones win:
//
//   - secrets, the generated secrets a new app.ini needs, when exists is
//     false. An existing app.ini keeps its secrets: changing them would sign
//     everyone out and break what they encrypt.
//   - the files in each of dirs, one per section (see InlineSettings).
//   - the GITEA__ variables in environ, such as the database settings.
//
// When the app.ini exists, the secret settings are dropped from the files
// and the environment too, so nothing replaces the secrets it holds.
func Settings(exists bool, secrets []string, environ []string, dirs ...string) ([]string, error) {
	var out []string
	if !exists {
		out = append(out, secrets...)
	}
	inline, err := InlineSettings(dirs...)
	if err != nil {
		return nil, err
	}
	keep := func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		return !exists || !slices.Contains(secretNames, strings.ToUpper(name))
	}
	for _, kv := range inline {
		if keep(kv) {
			out = append(out, kv)
		}
	}
	for _, kv := range environ {
		name, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(name, envPrefix) && keep(kv) {
			out = append(out, kv)
		}
	}
	return out, nil
}

// secretNames are the settings NewSecrets generates.
var secretNames = []string{
	"GITEA__SECURITY__INTERNAL_TOKEN",
	"GITEA__SECURITY__SECRET_KEY",
	"GITEA__OAUTH2__JWT_SECRET",
	"GITEA__SERVER__LFS_JWT_SECRET",
}

const (
	envPrefix = "GITEA__"
	// rootSection names the file whose settings go before any section.
	rootSection = "_generals_"
)

// InlineSettings reads the config sources in dirs: each file is named after
// an app.ini section ("_generals_" for the root) and holds KEY=value lines.
// A missing directory is skipped. Secret and ConfigMap volumes keep their
// bookkeeping in entries starting with "..", which are skipped. The settings
// are returned as GITEA__section__KEY=value, with keys upper-cased and "."
// and "-" in section names escaped, as the forge's environment-to-ini reads
// them.
func InlineSettings(dirs ...string) ([]string, error) {
	var out []string
	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), "..") {
				continue
			}
			path := filepath.Join(dir, e.Name())
			b, err := os.ReadFile(path) // #nosec G304 -- the operator's config mount
			if err != nil {
				return nil, err
			}
			section := e.Name()
			if section == rootSection {
				section = ""
			}
			settings, err := sectionSettings(section, string(b))
			if err != nil {
				return nil, fmt.Errorf("%s: %w", path, err)
			}
			out = append(out, settings...)
		}
	}
	return out, nil
}

func sectionSettings(section, content string) ([]string, error) {
	prefix := envPrefix + encodeSection(section) + "__"
	var out []string
	for n, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		key = strings.TrimSpace(key)
		if !ok || key == "" {
			return nil, fmt.Errorf("line %d: invalid setting", n+1)
		}
		out = append(out, prefix+strings.ToUpper(key)+"="+strings.TrimLeft(value, " \t"))
	}
	return out, nil
}

// encodeSection escapes the characters an environment variable name can't
// hold the way the forge decodes them: "." as _0X2E_ and "-" as _0X2D_.
func encodeSection(section string) string {
	section = strings.ReplaceAll(section, ".", "_0X2E_")
	section = strings.ReplaceAll(section, "-", "_0X2D_")
	return strings.ToUpper(section)
}
