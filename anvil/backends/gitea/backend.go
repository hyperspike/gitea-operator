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

	model "code.gitea.io/gitea/models/auth"
	"code.gitea.io/gitea/models/db"
	"code.gitea.io/gitea/models/user"
	"code.gitea.io/gitea/modules/setting"
	service "code.gitea.io/gitea/services/auth"
	"code.gitea.io/gitea/services/auth/source/oauth2"

	spoon "hyperspike.io/gitea-operator/anvil/internal/backend"
)

// backend implements spoon.Backend against the Gitea database.
type backend struct{}

var _ spoon.Backend = backend{}

func (backend) Name() string { return "gitea" }

func (backend) InitDB(ctx context.Context) error {
	setting.InitCfgProvider(spoon.ConfigPath)
	setting.LoadDBSetting()

	if setting.Database.Type == "" {
		return fmt.Errorf(`database settings are missing from the configuration file: %q
Ensure you are running in the correct environment or set the correct configuration file with -c.
If this is the intended configuration file complete the [database] section`, setting.CustomConf)
	}
	if err := db.InitEngine(ctx); err != nil {
		return fmt.Errorf("unable to initialize the database using the configuration in %q: %w", setting.CustomConf, err)
	}
	return nil
}

func (backend) SetUserPassword(ctx context.Context, username, password string) error {
	u, err := user.GetUserByName(ctx, username)
	if err != nil {
		return fmt.Errorf("unable to get user %s: %w", username, err)
	}
	if err := u.SetPassword(password); err != nil {
		return fmt.Errorf("unable to set password for user %s: %w", username, err)
	}
	u.MustChangePassword = false
	if err := user.UpdateUserCols(ctx, u, "passwd", "passwd_hash_algo", "salt", "must_change_password"); err != nil {
		return fmt.Errorf("unable to update user %s: %w", username, err)
	}
	return nil
}

func (backend) CreateOAuth2Source(ctx context.Context, src spoon.OAuth2Source) error {
	return model.CreateSource(ctx, &model.Source{
		Type:     model.OAuth2,
		Name:     src.Name,
		IsActive: true,
		Cfg: &oauth2.Source{
			Provider:                      src.Provider,
			ClientID:                      src.ClientID,
			ClientSecret:                  src.ClientSecret,
			Scopes:                        src.Scopes,
			OpenIDConnectAutoDiscoveryURL: src.AutoDiscoveryURL,
			GroupClaimName:                src.GroupClaimName,
		},
	})
}

func (backend) DeleteOAuth2Source(ctx context.Context, id int64) error {
	source, err := model.GetSourceByID(ctx, id)
	if err != nil {
		return err
	}
	return service.DeleteSource(ctx, source)
}
