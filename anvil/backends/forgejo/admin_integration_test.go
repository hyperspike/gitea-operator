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
	"context"
	"testing"

	"forgejo.org/models/db"
	"forgejo.org/models/user"
	"forgejo.org/modules/optional"

	anvil "hyperspike.io/gitea-operator/anvil/internal/backend"
	"hyperspike.io/gitea-operator/anvil/internal/forgetest"
)

const adminName, adminPassword = "operator", "drift-Passw0rd"

// adminDB returns a backend connected to a database the forge image
// migrated, with no admin account yet.
func adminDB(t *testing.T) (context.Context, backend) {
	t.Helper()
	t.Setenv("GITEA_APP_INI", forgetest.MigratedDB(t, forgetest.Image("FORGEJO_IMAGE", defaultImage), ""))
	ctx := t.Context()
	b := backend{}
	if err := b.InitDB(ctx); err != nil {
		t.Fatal(err)
	}
	return ctx, b
}

// account is the columns of a user the admin tests check.
func account(ctx context.Context, t *testing.T, where string, arg any) *user.User {
	t.Helper()
	u := &user.User{}
	found, err := db.GetEngine(ctx).Table("user").
		Cols("id", "name", "lower_name", "is_admin", "is_active", "prohibit_login", "passwd", "passwd_hash_algo", "salt").
		Where(where, arg).Get(u)
	if err != nil {
		t.Fatal(err)
	}
	if !found {
		return nil
	}
	return u
}

func update(ctx context.Context, t *testing.T, id int64, cols map[string]any) {
	t.Helper()
	if _, err := db.GetEngine(ctx).Table("user").Where("id = ?", id).Update(cols); err != nil {
		t.Fatal(err)
	}
}

// renameInUI renames the account as the web UI does: the new name, and a
// redirect from the old.
func renameInUI(ctx context.Context, t *testing.T, id int64, from, to string) {
	t.Helper()
	update(ctx, t, id, map[string]any{"name": to, "lower_name": to})
	if _, err := db.GetEngine(ctx).Insert(&user.Redirect{LowerName: from, RedirectUserID: id}); err != nil {
		t.Fatal(err)
	}
}

// checkAdmin fails unless the account with id is the admin: named
// adminName, an active admin free to sign in with adminPassword.
func checkAdmin(ctx context.Context, t *testing.T, stage string, id int64) {
	t.Helper()
	u := account(ctx, t, "id = ?", id)
	if u == nil {
		t.Fatalf("%s: the admin account %d is gone", stage, id)
	}
	if u.LowerName != adminName {
		t.Errorf("%s: admin is named %q, want %q", stage, u.LowerName, adminName)
	}
	if !u.IsAdmin || !u.IsActive || u.ProhibitLogin {
		t.Errorf("%s: admin=%t active=%t prohibitLogin=%t, want an active admin free to sign in",
			stage, u.IsAdmin, u.IsActive, u.ProhibitLogin)
	}
	if !u.ValidatePassword(ctx, adminPassword) {
		t.Errorf("%s: the Secret's password doesn't sign the admin in", stage)
	}
	if n, err := db.GetEngine(ctx).Table("user_redirect").Where("lower_name = ?", adminName).Count(); err != nil {
		t.Fatal(err)
	} else if n != 0 {
		t.Errorf("%s: a redirect from %q is left", stage, adminName)
	}
}

// createAdmin creates the admin account and returns its ID.
func createAdmin(ctx context.Context, t *testing.T, b backend) int64 {
	t.Helper()
	if err := b.EnsureAdmin(ctx, anvil.Admin{Username: adminName, Password: adminPassword}); err != nil {
		t.Fatalf("creating the admin: %v", err)
	}
	u := account(ctx, t, "lower_name = ?", adminName)
	if u == nil {
		t.Fatal("EnsureAdmin didn't create the admin")
	}
	return u.ID
}

// TestEnsureAdminDrift checks anvil recovers the admin account from what
// the web UI can do to it: demoting, deactivating or barring it from
// signing in (at start, and while the forge runs) and renaming it (at
// start), whether or not the operator has recorded its ID yet.
func TestEnsureAdminDrift(t *testing.T) {
	ctx, b := adminDB(t)
	id := createAdmin(ctx, t, b)

	for _, withID := range []bool{false, true} {
		a := anvil.Admin{Username: adminName, Password: adminPassword}
		stage := "without an ID"
		if withID {
			a.ID, stage = id, "with the ID"
		}

		update(ctx, t, id, map[string]any{"is_admin": false, "is_active": false, "prohibit_login": true})
		if err := b.EnsureAdmin(ctx, a); err != nil {
			t.Fatalf("%s: restoring a demoted admin: %v", stage, err)
		}
		checkAdmin(ctx, t, stage+", demoted", id)

		update(ctx, t, id, map[string]any{"is_admin": false, "is_active": false, "prohibit_login": true})
		if err := b.ResetAdmin(ctx, a); err != nil {
			t.Fatalf("%s: resetting a demoted admin: %v", stage, err)
		}
		checkAdmin(ctx, t, stage+", reset", id)

		renameInUI(ctx, t, id, adminName, "renamed")
		if err := b.ResetAdmin(ctx, a); err == nil {
			t.Errorf("%s: ResetAdmin on a renamed admin: want an error saying the next start renames it", stage)
		}
		if err := b.EnsureAdmin(ctx, a); err != nil {
			t.Fatalf("%s: restoring a renamed admin: %v", stage, err)
		}
		checkAdmin(ctx, t, stage+", renamed", id)
	}
}

// TestEnsureAdminTakeover checks anvil never makes another account the
// admin: one registered with the admin's name after the admin was renamed
// stays a plain user with its own password, at start and while the forge
// runs.
func TestEnsureAdminTakeover(t *testing.T) {
	ctx, b := adminDB(t)
	id := createAdmin(ctx, t, b)
	renameInUI(ctx, t, id, adminName, "renamed")
	squatter := &user.User{
		Name:   adminName,
		Email:  "squatter@example.com",
		Type:   user.UserTypeIndividual,
		Passwd: "squatter-Passw0rd",
	}
	if err := user.CreateUser(ctx, squatter, &user.CreateUserOverwriteOptions{IsActive: optional.Some(true)}); err != nil {
		t.Fatal(err)
	}

	for _, a := range []anvil.Admin{
		{Username: adminName, Password: adminPassword},
		{ID: id, Username: adminName, Password: adminPassword},
	} {
		if err := b.EnsureAdmin(ctx, a); err == nil {
			t.Errorf("EnsureAdmin with ID %d: want an error, another user has the admin's name", a.ID)
		}
		if err := b.ResetAdmin(ctx, a); err == nil {
			t.Errorf("ResetAdmin with ID %d: want an error, another user has the admin's name", a.ID)
		}
		u := account(ctx, t, "id = ?", squatter.ID)
		if u.IsAdmin {
			t.Fatalf("ID %d: the user who took the admin's name was made an admin", a.ID)
		}
		if u.ValidatePassword(ctx, adminPassword) {
			t.Fatalf("ID %d: the user who took the admin's name was given the admin's password", a.ID)
		}
		if r := account(ctx, t, "id = ?", id); r.LowerName != "renamed" {
			t.Errorf("ID %d: the admin was renamed to %q, want it left as renamed", a.ID, r.LowerName)
		}
	}
}

// TestEnsureAdminStaleID checks a recorded ID that no longer finds an
// account, after someone deleted the admin, creates a new admin.
func TestEnsureAdminStaleID(t *testing.T) {
	ctx, b := adminDB(t)
	a := anvil.Admin{ID: 9999, Username: adminName, Password: adminPassword}
	if err := b.EnsureAdmin(ctx, a); err != nil {
		t.Fatalf("creating the admin with a stale ID: %v", err)
	}
	u := account(ctx, t, "lower_name = ?", adminName)
	if u == nil {
		t.Fatal("EnsureAdmin didn't create the admin")
	}
	checkAdmin(ctx, t, "stale ID", u.ID)
	// The next start, with the ID still stale, finds the new admin by name.
	if err := b.EnsureAdmin(ctx, a); err != nil {
		t.Fatalf("restarting with a stale ID: %v", err)
	}
	checkAdmin(ctx, t, "stale ID, restarted", u.ID)
}
