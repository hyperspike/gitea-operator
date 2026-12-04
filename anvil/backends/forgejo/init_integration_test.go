//go:build integration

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
	"strings"
	"testing"

	"forgejo.org/models/db"
	"forgejo.org/models/user"

	anvil "hyperspike.io/gitea-operator/anvil/internal/backend"
	"hyperspike.io/gitea-operator/anvil/internal/forgetest"
)

// defaultImage is the rootless variant of the Forgejo image in gitea.yaml.
// FORGEJO_IMAGE overrides it.
const defaultImage = "codeberg.org/forgejo/forgejo:17.0.2-rootless"

// TestEnsureAdmin runs the configure init container's work against a
// database the forge image migrated: it creates the admin, then on a later
// start resets the password, hashing both with PASSWORD_HASH_ALGO.
func TestEnsureAdmin(t *testing.T) {
	image := forgetest.Image("FORGEJO_IMAGE", defaultImage)
	t.Setenv("GITEA_APP_INI", forgetest.MigratedDB(t, image, "PASSWORD_HASH_ALGO = argon2\n"))
	ctx := t.Context()
	b := backend{}
	if err := b.InitDB(ctx); err != nil {
		t.Fatal(err)
	}

	const name, first, second = "operator", "first-Passw0rd", "second p@ss $word"
	// admin reads only the columns checked, so the test also runs against
	// a forge release whose schema differs from anvil's.
	admin := func() *user.User {
		t.Helper()
		u := &user.User{}
		found, err := db.GetEngine(ctx).
			Cols("id", "is_admin", "is_active", "must_change_password", "passwd", "passwd_hash_algo", "salt").
			Where("lower_name = ?", name).Get(u)
		if err != nil {
			t.Fatal(err)
		}
		if !found {
			t.Fatalf("admin %s doesn't exist", name)
		}
		return u
	}
	check := func(stage, valid, invalid string) {
		t.Helper()
		u := admin()
		if !u.IsAdmin || !u.IsActive || u.MustChangePassword {
			t.Errorf("%s: admin=%t active=%t mustChangePassword=%t, want an active admin free to sign in",
				stage, u.IsAdmin, u.IsActive, u.MustChangePassword)
		}
		if !strings.HasPrefix(u.PasswdHashAlgo, "argon2") {
			t.Errorf("%s: password hashed with %q, want PASSWORD_HASH_ALGO's argon2", stage, u.PasswdHashAlgo)
		}
		if !u.ValidatePassword(ctx, valid) {
			t.Errorf("%s: the Secret's password doesn't sign the admin in", stage)
		}
		if invalid != "" && u.ValidatePassword(ctx, invalid) {
			t.Errorf("%s: the previous password still signs the admin in", stage)
		}
	}

	if err := b.EnsureAdmin(ctx, anvil.Admin{Username: name, Password: first}); err != nil {
		t.Fatalf("creating the admin on %s: %v", image, err)
	}
	check("create", first, "")

	if err := b.EnsureAdmin(ctx, anvil.Admin{Username: name, Password: second}); err != nil {
		t.Fatalf("resetting the admin's password on %s: %v", image, err)
	}
	check("reset", second, first)
}
