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

package app

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"hyperspike.io/gitea-operator/anvil/internal/backend"
	"hyperspike.io/gitea-operator/anvil/internal/forgeinit"
)

// The init containers the operator runs before the forge starts, in order.
// Between env-to-ini and configure the forge image runs its own
// "gitea migrate", so the schema always matches the forge's version.
const (
	// initDirsCommand creates the data volume's directories.
	initDirsCommand = "init-dirs"
	// envToIniCommand writes app.ini.
	envToIniCommand = "env-to-ini"
	// configureCommand creates the admin account, or resets its password.
	configureCommand = "configure"
)

const (
	dataDir = "/data"
	// gitUID is the git user the forge images run as.
	gitUID = 1000
	// inlineConfigDir holds the operator's <gitea>-inline-config Secret;
	// additionalConfigDir is for config sources mounted by hand.
	inlineConfigDir     = "/env-to-ini-mounts/inlines/"
	additionalConfigDir = "/env-to-ini-mounts/additionals/"
)

// initCommands maps each init subcommand to what it runs.
var initCommands = map[string]func(backend.Backend) error{
	initDirsCommand:  runInitDirs,
	envToIniCommand:  runEnvToIni,
	configureCommand: runConfigure,
}

// runInit runs an init subcommand and returns the exit code.
func runInit(name string, b backend.Backend) int {
	if err := initCommands[name](b); err != nil {
		slog.Error(name+" failed", slog.String("backend", b.Name()), slog.String("error", err.Error()))
		return 1
	}
	return 0
}

func runInitDirs(backend.Backend) error {
	temp := os.Getenv("GITEA_TEMP")
	if temp == "" {
		return errors.New("GITEA_TEMP must be set")
	}
	return forgeinit.InitDirs(forgeinit.Dirs{Data: dataDir, Temp: temp, UID: gitUID})
}

func runEnvToIni(b backend.Backend) error {
	path := configPath()
	_, err := os.Stat(path)
	exists := err == nil
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	var secrets []string
	if exists {
		slog.Info("app.ini exists; keeping its internal token, secret key and JWT secrets")
	} else if secrets, err = b.NewSecrets(); err != nil {
		return err
	}
	settings, err := forgeinit.Settings(exists, secrets, os.Environ(), inlineConfigDir, additionalConfigDir)
	if err != nil {
		return err
	}
	if err := b.ApplyConfig(path, settings); err != nil {
		return err
	}
	slog.Info("wrote app.ini", slog.String("path", path), slog.Int("settings", len(settings)))
	return nil
}

func runConfigure(b backend.Backend) error {
	username := os.Getenv("GITEA_ADMIN_USERNAME")
	password := os.Getenv("GITEA_ADMIN_PASSWORD")
	if username == "" || password == "" {
		return errors.New("GITEA_ADMIN_USERNAME and GITEA_ADMIN_PASSWORD must be set")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := b.InitDB(ctx); err != nil {
		return err
	}
	if err := b.EnsureAdmin(ctx, username, password); err != nil {
		return err
	}
	slog.Info("admin account ready")
	return nil
}

// configPath is the app.ini to write: GITEA_APP_INI, as the forge reads it,
// or the images' default.
func configPath() string {
	if p := os.Getenv("GITEA_APP_INI"); p != "" {
		return p
	}
	return backend.ConfigPath
}
