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
	"strings"

	"gitea.dev/models/db"
	"gitea.dev/models/user"
	"gitea.dev/modules/generate"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/setting"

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
	u.IsAdmin = true
	u.MustChangePassword = false
	cols := []string{"is_admin", "passwd", "passwd_hash_algo", "salt", "must_change_password"}
	if err := user.UpdateUserCols(ctx, u, cols...); err != nil {
		return fmt.Errorf("unable to update user %s: %w", username, err)
	}
	return nil
}
