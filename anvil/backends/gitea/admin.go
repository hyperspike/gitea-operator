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
	"fmt"
	"log/slog"
	"os"
	"strings"

	"gitea.dev/models/db"
	"gitea.dev/models/user"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/util"

	anvil "hyperspike.io/gitea-operator/anvil/internal/backend"
)

// The admin account is read and written a few columns at a time, rather
// than through the whole User model: this runs on every start, and the
// forge's schema may be a release older or newer than the one anvil was
// built against.

func (backend) EnsureAdmin(ctx context.Context, a anvil.Admin) error {
	// SetPassword hashes with [security] PASSWORD_HASH_ALGO, which only
	// LoadCommonSettings reads, CreateUser reads the [service] settings
	// (default visibility, allowed email domains) LoadSettings reads, and
	// renaming moves a directory under [repository] ROOT. Load both, as
	// "gitea admin user create" and "change-password" do.
	setting.LoadCommonSettings()
	setting.LoadSettings()
	u, err := findAdmin(ctx, a)
	if err != nil {
		return err
	}
	if u == nil {
		u = &user.User{
			Name:               a.Username,
			Email:              anvil.AdminEmail,
			IsAdmin:            true,
			Type:               user.UserTypeIndividual,
			Passwd:             a.Password,
			MustChangePassword: false,
			Visibility:         setting.Service.DefaultUserVisibilityMode,
		}
		opts := &user.CreateUserOverwriteOptions{IsActive: optional.Some(true)}
		if err := user.CreateUser(ctx, u, &user.Meta{}, opts); err != nil {
			return fmt.Errorf("unable to create admin %s: %w", a.Username, err)
		}
		return nil
	}
	if u.LowerName != strings.ToLower(a.Username) {
		if err := renameAdmin(ctx, u, a.Username); err != nil {
			return err
		}
	}
	return restoreAdmin(ctx, u, a.Password)
}

// ResetAdmin runs in the sidecar, which loads only the database settings,
// so it neither creates nor renames the account: the next start does.
func (backend) ResetAdmin(ctx context.Context, a anvil.Admin) error {
	u, err := findAdmin(ctx, a)
	if err != nil {
		return err
	}
	if u == nil {
		return fmt.Errorf("the admin account %s doesn't exist; the next pod start creates it", a.Username)
	}
	if u.LowerName != strings.ToLower(a.Username) {
		return fmt.Errorf("the admin account was renamed to %s; the next pod start renames it back to %s", u.Name, a.Username)
	}
	return restoreAdmin(ctx, u, a.Password)
}

// findAdmin returns the operator's admin account, or nil when there's none
// to take back. It looks the account up by the ID the operator records in
// the admin Secret, then by name, and, before the Secret has an ID, by the
// email EnsureAdmin creates it with, which finds it after a rename.
//
// An account found by name must already be a site admin, or, before the
// Secret has an ID, have the email EnsureAdmin creates the admin with: it
// might be someone else's, registered after the admin was renamed, and
// making it the admin would hand its owner the forge. Found by ID or email,
// the account is the operator's, so it is restored even when someone
// demoted it.
func findAdmin(ctx context.Context, a anvil.Admin) (*user.User, error) {
	get := func(where string, arg any) (*user.User, error) {
		u := &user.User{}
		found, err := db.GetEngine(ctx).Cols("id", "name", "lower_name", "email", "is_admin").Where(where, arg).Get(u)
		if err != nil || !found {
			return nil, err
		}
		return u, nil
	}
	if a.ID > 0 {
		if u, err := get("id = ?", a.ID); u != nil || err != nil {
			return u, err
		}
	}
	u, err := get("lower_name = ?", strings.ToLower(a.Username))
	if err != nil {
		return nil, err
	}
	if u != nil {
		if !u.IsAdmin && (a.ID > 0 || !strings.EqualFold(u.Email, anvil.AdminEmail)) {
			return nil, fmt.Errorf("user %s has the admin account's name but isn't the admin account: rename or delete it",
				u.Name)
		}
		return u, nil
	}
	// With an ID, an account with the admin's email that the ID doesn't
	// find took the address after the admin was deleted: create a new one.
	if a.ID > 0 {
		return nil, nil
	}
	return get("email = ?", anvil.AdminEmail)
}

// restoreAdmin sets u's password and undoes what the web UI can do to the
// account that would lock the operator out of the API: demoting,
// deactivating or barring it from signing in.
func restoreAdmin(ctx context.Context, u *user.User, password string) error {
	if err := u.SetPassword(password); err != nil {
		return fmt.Errorf("unable to set password for user %s: %w", u.Name, err)
	}
	u.IsAdmin = true
	u.IsActive = true
	u.ProhibitLogin = false
	u.MustChangePassword = false
	cols := []string{
		"is_admin", "is_active", "prohibit_login", "passwd", "passwd_hash_algo", "salt", "must_change_password",
	}
	if err := user.UpdateUserCols(ctx, u, cols...); err != nil {
		return fmt.Errorf("unable to update user %s: %w", u.Name, err)
	}
	return nil
}

// renameAdmin renames the admin account, renamed in the web UI, back to
// username. Creating a second account instead fails, since the email is
// taken, and the init container would crash-loop.
//
// It doesn't use the forge's rename service: that also updates tables a
// release older or newer than anvil's may not have (Forgejo 11 has no
// abuse_report), and pulls in the search indexers and mailer. The admin is
// the operator's account and rarely owns anything, so the rename covers
// what it can own here, repositories, and stops on packages, whose
// container image names hold the owner's name.
func renameAdmin(ctx context.Context, u *user.User, username string) error {
	e := db.GetEngine(ctx)
	taken, err := e.Table("user").Where("lower_name = ? AND id <> ?", strings.ToLower(username), u.ID).Count()
	if err != nil {
		return fmt.Errorf("unable to look up user %s: %w", username, err)
	}
	if taken > 0 {
		return fmt.Errorf("the admin account was renamed to %s and another user has taken %s: rename or delete that user",
			u.Name, username)
	}
	packages, err := e.Table("package").Where("owner_id = ?", u.ID).Count()
	if err != nil {
		return fmt.Errorf("unable to count packages of %s: %w", u.Name, err)
	}
	if packages > 0 {
		return fmt.Errorf("the admin account was renamed to %s and owns packages: rename it back to %s in the UI",
			u.Name, username)
	}
	slog.Info("renaming the admin account back", slog.String("from", u.Name), slog.String("to", username))
	from := u.Name
	err = db.WithTx(ctx, func(ctx context.Context) error {
		e := db.GetEngine(ctx)
		if _, err := e.Table("user").Where("id = ?", u.ID).
			Update(map[string]any{"name": username, "lower_name": strings.ToLower(username)}); err != nil {
			return err
		}
		if _, err := e.Table("repository").Where("owner_id = ?", u.ID).
			Update(map[string]any{"owner_name": username}); err != nil {
			return err
		}
		// The web UI's rename left a redirect from the admin's name.
		if _, err := e.Table("user_redirect").Where("lower_name = ?", strings.ToLower(username)).
			Delete(&user.Redirect{}); err != nil {
			return err
		}
		// Last, so a failure rolls the database back with it.
		if err := util.Rename(user.UserPath(from), user.UserPath(username)); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("unable to move %s's repositories: %w", from, err)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("unable to rename admin %s back to %s: %w", from, username, err)
	}
	u.Name, u.LowerName = username, strings.ToLower(username)
	return nil
}
