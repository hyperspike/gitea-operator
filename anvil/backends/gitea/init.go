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
	"gitea.dev/modules/generate"
	"gitea.dev/modules/setting"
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
