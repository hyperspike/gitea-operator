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
	"os"
	"path/filepath"
	"strings"
)

// carriedSecrets are the app.ini settings a restore takes from the backup:
// the forge generates them once, and encrypts or signs with them what the
// database and data directory hold (2FA secrets, mirror and webhook
// credentials, tokens). The rest of app.ini is the new instance's: its
// database, object storage and URLs. The operator's init script keeps these
// four in an existing app.ini, so they survive later restarts.
var carriedSecrets = [][2]string{
	{"security", "SECRET_KEY"},
	{"security", "INTERNAL_TOKEN"},
	{"oauth2", "JWT_SECRET"},
	{"server", "LFS_JWT_SECRET"},
}

// mergeConfig sets the carried secrets in the app.ini at path to their values
// in old, an app.ini from a backup.
func mergeConfig(path string, old []byte) error {
	current, err := os.ReadFile(path) // #nosec G304 -- the forge's app.ini
	if err != nil {
		return err
	}
	merged := MergeSecrets(string(current), string(old))
	tmp, err := os.CreateTemp(filepath.Dir(path), ".app.ini-*")
	if err != nil {
		return err
	}
	if _, err := tmp.WriteString(merged); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmp.Name())
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// MergeSecrets returns current with each carried secret set in old replaced,
// or added, with old's value. Secrets old doesn't set are left as they are.
func MergeSecrets(current, old string) string {
	values := iniValues(old)
	lines := strings.Split(current, "\n")
	for _, s := range carriedSecrets {
		value, ok := values[s]
		if !ok {
			continue
		}
		lines = setINI(lines, s[0], s[1], value)
	}
	return strings.Join(lines, "\n")
}

// iniValues reads the carried secrets from an app.ini.
func iniValues(ini string) map[[2]string]string {
	out := map[[2]string]string{}
	section := ""
	for _, line := range strings.Split(ini, "\n") {
		if name, ok := iniSection(line); ok {
			section = name
			continue
		}
		key, value, ok := iniKey(line)
		if !ok {
			continue
		}
		for _, s := range carriedSecrets {
			if s[0] == section && s[1] == key {
				out[s] = value
			}
		}
	}
	return out
}

func iniSection(line string) (string, bool) {
	t := strings.TrimSpace(line)
	if strings.HasPrefix(t, "[") && strings.HasSuffix(t, "]") {
		return strings.ToLower(strings.TrimSpace(t[1 : len(t)-1])), true
	}
	return "", false
}

func iniKey(line string) (string, string, bool) {
	t := strings.TrimSpace(line)
	if t == "" || t[0] == ';' || t[0] == '#' {
		return "", "", false
	}
	key, value, ok := strings.Cut(t, "=")
	if !ok {
		return "", "", false
	}
	return strings.ToUpper(strings.TrimSpace(key)), strings.TrimSpace(value), true
}

// setINI sets key in section to value: replacing it where it is, or adding it
// at the end of the section, or adding the section at the end.
func setINI(lines []string, section, key, value string) []string {
	entry := key + " = " + value
	current, end := "", -1
	for i, line := range lines {
		if name, ok := iniSection(line); ok {
			if current == section {
				break
			}
			current = name
			if name == section {
				end = i + 1
			}
			continue
		}
		if current != section {
			continue
		}
		if k, _, ok := iniKey(line); ok {
			if k == key {
				lines[i] = entry
				return lines
			}
			end = i + 1
		}
	}
	if end < 0 {
		for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
			lines = lines[:len(lines)-1]
		}
		return append(lines, "", "["+section+"]", entry, "")
	}
	return append(lines[:end], append([]string{entry}, lines[end:]...)...)
}
