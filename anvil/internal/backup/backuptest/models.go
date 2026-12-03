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

// Package backuptest checks, in each backend's tests, that the backend links
// every forge package that registers database tables, so its database dump
// is complete.
package backuptest

import (
	"bytes"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// UnlinkedModels returns the packages of forge module that register database
// models (call db.RegisterModel) but aren't dependencies of the package in
// the current directory. The forge's dump only covers registered models, so
// each one is a table a backup would miss.
func UnlinkedModels(t *testing.T, module string) []string {
	t.Helper()
	dir := goList(t, "-m", "-f", "{{.Dir}}", module)
	if dir == "" {
		t.Fatalf("module %s not found", module)
	}
	deps := map[string]bool{}
	for _, p := range strings.Fields(goList(t, "-deps", ".")) {
		deps[p] = true
	}
	var missing []string
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			rel, _ := filepath.Rel(dir, path)
			// Tests, tooling and migrations register nothing at runtime.
			if rel != "." && (strings.HasPrefix(d.Name(), ".") || slices.Contains([]string{"tests", "contrib", "build", "node_modules", "migrations", "gitea_migrations", "forgejo_migrations"}, d.Name())) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(path) // #nosec G304 G122 -- reading the forge's module source in a test
		if err != nil {
			return err
		}
		if !bytes.Contains(src, []byte("db.RegisterModel(")) && !bytes.Contains(src, []byte("\tRegisterModel(")) {
			return nil
		}
		rel, _ := filepath.Rel(dir, filepath.Dir(path))
		pkg := module + "/" + filepath.ToSlash(rel)
		if rel == "." {
			pkg = module
		}
		if strings.HasSuffix(pkg, "/models/db") {
			return nil // defines RegisterModel
		}
		if !deps[pkg] && !slices.Contains(missing, pkg) {
			missing = append(missing, pkg)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(missing)
	return missing
}

func goList(t *testing.T, args ...string) string {
	t.Helper()
	cmd := exec.Command("go", append([]string{"list"}, args...)...) // #nosec G204 -- fixed go list arguments
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list %v: %v", args, err)
	}
	return strings.TrimSpace(string(out))
}
