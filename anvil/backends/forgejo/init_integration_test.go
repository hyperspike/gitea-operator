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

	if err := b.EnsureAdmin(ctx, name, first); err != nil {
		t.Fatalf("creating the admin on %s: %v", image, err)
	}
	check("create", first, "")

	if err := b.EnsureAdmin(ctx, name, second); err != nil {
		t.Fatalf("resetting the admin's password on %s: %v", image, err)
	}
	check("reset", second, first)
}

// TestEnsureAdminDrift checks anvil recovers an admin someone changed in
// the UI: demoted, deactivated or barred from signing in (at start and
// while the forge runs), or renamed (at start). Each leaves the operator
// unable to reach the API with the admin Secret.
func TestEnsureAdminDrift(t *testing.T) {
	image := forgetest.Image("FORGEJO_IMAGE", defaultImage)
	t.Setenv("GITEA_APP_INI", forgetest.MigratedDB(t, image, ""))
	ctx := t.Context()
	b := backend{}
	if err := b.InitDB(ctx); err != nil {
		t.Fatal(err)
	}

	const name, password = "operator", "drift-Passw0rd"
	if err := b.EnsureAdmin(ctx, name, password); err != nil {
		t.Fatalf("creating the admin on %s: %v", image, err)
	}
	set := func(where string, cols map[string]any) {
		t.Helper()
		if _, err := db.GetEngine(ctx).Table("user").Where("lower_name = ?", where).Update(cols); err != nil {
			t.Fatal(err)
		}
	}
	check := func(stage string) {
		t.Helper()
		var admins []*user.User
		if err := db.GetEngine(ctx).Table("user").
			Cols("id", "lower_name", "is_admin", "is_active", "prohibit_login", "passwd", "passwd_hash_algo", "salt").
			Where("email = ?", anvil.AdminEmail).Find(&admins); err != nil {
			t.Fatal(err)
		}
		if len(admins) != 1 {
			t.Fatalf("%s: %d users have the admin's email, want 1", stage, len(admins))
		}
		u := admins[0]
		if u.LowerName != name {
			t.Errorf("%s: admin is named %q, want %q", stage, u.LowerName, name)
		}
		if !u.IsAdmin || !u.IsActive || u.ProhibitLogin {
			t.Errorf("%s: admin=%t active=%t prohibitLogin=%t, want an active admin free to sign in",
				stage, u.IsAdmin, u.IsActive, u.ProhibitLogin)
		}
		if !u.ValidatePassword(ctx, password) {
			t.Errorf("%s: the Secret's password doesn't sign the admin in", stage)
		}
	}

	set(name, map[string]any{"is_admin": false, "is_active": false, "prohibit_login": true})
	if err := b.EnsureAdmin(ctx, name, password); err != nil {
		t.Fatalf("restoring a demoted admin on %s: %v", image, err)
	}
	check("demoted")

	// The sidecar's loop does the same while the forge runs.
	set(name, map[string]any{"is_admin": false, "is_active": false, "prohibit_login": true})
	if err := b.ResetAdmin(ctx, name, password); err != nil {
		t.Fatalf("resetting a demoted admin on %s: %v", image, err)
	}
	check("reset")

	// Rename it as the UI does: the new name, and a redirect from the old.
	var id int64
	if _, err := db.GetEngine(ctx).Table("user").Cols("id").Where("lower_name = ?", name).Get(&id); err != nil {
		t.Fatal(err)
	}
	set(name, map[string]any{"name": "Renamed", "lower_name": "renamed"})
	if _, err := db.GetEngine(ctx).Insert(&user.Redirect{LowerName: name, RedirectUserID: id}); err != nil {
		t.Fatal(err)
	}
	if err := b.EnsureAdmin(ctx, name, password); err != nil {
		t.Fatalf("restoring a renamed admin on %s: %v", image, err)
	}
	check("renamed")
	if n, err := db.GetEngine(ctx).Table("user_redirect").Where("lower_name = ?", name).Count(); err != nil {
		t.Fatal(err)
	} else if n != 0 {
		t.Errorf("renamed: a redirect from %q is left", name)
	}
}
