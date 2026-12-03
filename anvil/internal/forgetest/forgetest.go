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

// Package forgetest gives the backends' integration tests a forge database
// to run against: Postgres, migrated by a real forge image as the forge
// pod's migrate init container migrates it.
package forgetest

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/network"
	"github.com/testcontainers/testcontainers-go/wait"
)

const (
	postgresImage = "postgres:17-alpine"
	postgresPort  = "5432/tcp"
	// dbName is the database, user and password.
	dbName = "forge"
)

// Image returns the forge image to test against: the image named by the
// environment variable env, or def. Setting it to another release checks
// anvil against a forge schema other than the one it was built with.
func Image(env, def string) string {
	if img := os.Getenv(env); img != "" {
		return img
	}
	return def
}

// MigratedDB starts Postgres, runs image's "gitea migrate" against it and
// returns the path of an app.ini that reaches the database from the host.
// extra, an ini fragment, is appended after the [security] section's
// settings, so it continues that section. image must be a rootless forge
// image, whose entrypoint writes app.ini from the GITEA__ variables before
// it runs the command.
func MigratedDB(t *testing.T, image, extra string) string {
	t.Helper()
	ctx := t.Context()

	nw, err := network.New(ctx)
	testcontainers.CleanupNetwork(t, nw)
	if err != nil {
		t.Fatal(err)
	}
	pg, err := testcontainers.Run(ctx, postgresImage,
		network.WithNetwork([]string{"db"}, nw),
		testcontainers.WithExposedPorts(postgresPort),
		testcontainers.WithEnv(map[string]string{
			"POSTGRES_DB":       dbName,
			"POSTGRES_USER":     dbName,
			"POSTGRES_PASSWORD": dbName,
		}),
		// The image's entrypoint starts Postgres once to initialise the
		// database, then again to serve it.
		testcontainers.WithWaitStrategy(
			wait.ForLog("database system is ready to accept connections").WithOccurrence(2),
			wait.ForListeningPort(postgresPort),
		),
	)
	testcontainers.CleanupContainer(t, pg)
	if err != nil {
		t.Fatal(err)
	}

	migrate, err := testcontainers.Run(ctx, image,
		network.WithNetwork(nil, nw),
		testcontainers.WithEnv(map[string]string{
			"GITEA__database__DB_TYPE":      "postgres",
			"GITEA__database__HOST":         "db:5432",
			"GITEA__database__NAME":         dbName,
			"GITEA__database__USER":         dbName,
			"GITEA__database__PASSWD":       dbName,
			"GITEA__security__INSTALL_LOCK": "true",
		}),
		testcontainers.WithCmd("gitea", "migrate"),
		testcontainers.WithWaitStrategy(wait.ForExit().WithExitTimeout(3*time.Minute)),
	)
	testcontainers.CleanupContainer(t, migrate)
	if err != nil {
		t.Fatal(err)
	}
	state, err := migrate.State(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if state.ExitCode != 0 {
		logs, _ := migrate.Logs(ctx)
		var out []byte
		if logs != nil {
			out, _ = io.ReadAll(logs)
		}
		t.Fatalf("%s: gitea migrate exited %d:\n%s", image, state.ExitCode, out)
	}

	host, err := pg.PortEndpoint(ctx, postgresPort, "")
	if err != nil {
		t.Fatal(err)
	}
	ini := fmt.Sprintf(`[database]
DB_TYPE = postgres
HOST = %s
NAME = %s
USER = %s
PASSWD = %s

[security]
INSTALL_LOCK = true
%s`, host, dbName, dbName, dbName, extra)
	path := filepath.Join(t.TempDir(), "app.ini")
	if err := os.WriteFile(path, []byte(ini), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}
