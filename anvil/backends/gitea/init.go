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
	"gitea.dev/modules/generate"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/util"

	anvil "hyperspike.io/gitea-operator/anvil/internal/backend"
)

func (backend) NewSecrets() ([]string, error) {
	token, err := generate.NewInternalToken()
	if err != nil {
		return nil, err
	}
	key, err := generate.NewSecretKey()
	if err != nil {
		return nil, err
	}
	_, jwt := generate.NewJwtSecretWithBase64()
	_, lfsJWT := generate.NewJwtSecretWithBase64()
	return []string{
		"GITEA__SECURITY__INTERNAL_TOKEN=" + token,
		"GITEA__SECURITY__SECRET_KEY=" + key,
		"GITEA__OAUTH2__JWT_SECRET=" + jwt,
		"GITEA__SERVER__LFS_JWT_SECRET=" + lfsJWT,
	}, nil
}

func (backend) ApplyConfig(path string, settings []string) error {
	cfg, err := setting.NewConfigProviderFromFile(path)
	if err != nil {
		return err
	}
	setting.EnvironmentToConfig(cfg, settings)
	return cfg.SaveTo(path)
}

func (backend) EnsureAdmin(ctx context.Context, username, password string) error {
	// SetPassword hashes with [security] PASSWORD_HASH_ALGO, which only
	// LoadCommonSettings reads, and CreateUser reads the [service] settings
	// (default visibility, allowed email domains) LoadSettings reads. Load
	// both, as "gitea admin user create" and "change-password" do.
	setting.LoadCommonSettings()
	setting.LoadSettings()
	u := &user.User{}
	// Only the columns the password reset needs, rather than the whole
	// User model: this runs on every start, and the forge's schema may be
	// a release older or newer than the one anvil was built against.
	found, err := db.GetEngine(ctx).Cols("id", "lower_name").
		Where("lower_name = ?", strings.ToLower(username)).Get(u)
	if err != nil {
		return fmt.Errorf("unable to get user %s: %w", username, err)
	}
	if !found {
		if found, err = renameAdminBack(ctx, u, username); err != nil {
			return err
		}
	}
	if !found {
		u = &user.User{
			Name:               username,
			Email:              anvil.AdminEmail,
			IsAdmin:            true,
			Type:               user.UserTypeIndividual,
			Passwd:             password,
			MustChangePassword: false,
			Visibility:         setting.Service.DefaultUserVisibilityMode,
		}
		opts := &user.CreateUserOverwriteOptions{IsActive: optional.Some(true)}
		if err := user.CreateUser(ctx, u, &user.Meta{}, opts); err != nil {
			return fmt.Errorf("unable to create admin %s: %w", username, err)
		}
		return nil
	}
	if err := u.SetPassword(password); err != nil {
		return fmt.Errorf("unable to set password for user %s: %w", username, err)
	}
	// Undo what the UI can do to the account that would lock the operator
	// out of the API: demoting, deactivating or barring it from signing in.
	u.IsAdmin = true
	u.IsActive = true
	u.ProhibitLogin = false
	u.MustChangePassword = false
	cols := []string{
		"is_admin", "is_active", "prohibit_login", "passwd", "passwd_hash_algo", "salt", "must_change_password",
	}
	if err := user.UpdateUserCols(ctx, u, cols...); err != nil {
		return fmt.Errorf("unable to update user %s: %w", username, err)
	}
	return nil
}

// renameAdminBack finds an admin account renamed in the UI by the email
// EnsureAdmin created it with, and renames it back to username. Creating a
// second account instead fails, since the email is taken, and the init
// container would crash-loop. It loads the account's id into u and reports
// whether it found one.
//
// It doesn't use the forge's rename service: that also updates tables a
// release older or newer than anvil's may not have (Forgejo 11 has no
// abuse_report), and pulls in the search indexers and mailer. The admin is
// the operator's account and rarely owns anything, so the rename covers
// what it can own here, repositories, and stops on packages, whose
// container image names hold the owner's name.
func renameAdminBack(ctx context.Context, u *user.User, username string) (bool, error) {
	found, err := db.GetEngine(ctx).Cols("id", "name").Where("email = ?", anvil.AdminEmail).Get(u)
	if err != nil {
		return false, fmt.Errorf("unable to get user with email %s: %w", anvil.AdminEmail, err)
	}
	if !found {
		return false, nil
	}
	packages, err := db.GetEngine(ctx).Table("package").Where("owner_id = ?", u.ID).Count()
	if err != nil {
		return false, fmt.Errorf("unable to count packages of %s: %w", u.Name, err)
	}
	if packages > 0 {
		return false, fmt.Errorf("the admin account was renamed to %s and owns packages: rename it back to %s in the UI",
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
		// The UI's rename left a redirect from the admin's name, which
		// would now shadow nothing but stays in the way of a later rename.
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
		return false, fmt.Errorf("unable to rename admin %s back to %s: %w", from, username, err)
	}
	return true, nil
}
