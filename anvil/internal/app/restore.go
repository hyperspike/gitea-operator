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
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"hyperspike.io/gitea-operator/anvil/internal/backend"
	"hyperspike.io/gitea-operator/anvil/internal/backup"
)

// The restore init container is configured through these, set by the
// operator from the Backup being restored.
const (
	restoreBucketEnv   = "ANVIL_RESTORE_BUCKET"
	restorePathEnv     = "ANVIL_RESTORE_PATH"
	restoreEndpointEnv = "ANVIL_RESTORE_ENDPOINT"
	restoreRegionEnv   = "ANVIL_RESTORE_REGION"
	restoreTypeEnv     = "ANVIL_RESTORE_TYPE"
	// restoreTokenEnv is the operator's token for an Azure backup.
	restoreTokenEnv = "ANVIL_RESTORE_TOKEN"
)

// restoreCommand is the argument that runs a restore instead of the sidecar.
const restoreCommand = "restore"

// runRestore restores a backup into the forge, as the init container that
// runs before the forge's first start, and returns the exit code.
func runRestore(b backend.Backend) int {
	r, ok := b.(backup.Restorer)
	if !ok {
		slog.Error("this backend can't restore backups", slog.String("backend", b.Name()))
		return 1
	}
	src := backup.Source{
		Type:     os.Getenv(restoreTypeEnv),
		Bucket:   os.Getenv(restoreBucketEnv),
		Path:     os.Getenv(restorePathEnv),
		Endpoint: os.Getenv(restoreEndpointEnv),
		Region:   os.Getenv(restoreRegionEnv),
		Token:    os.Getenv(restoreTokenEnv),
	}
	if src.Bucket == "" || src.Path == "" {
		slog.Error(fmt.Sprintf("%s and %s must be set", restoreBucketEnv, restorePathEnv))
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	slog.Info("restoring backup", slog.String("backend", b.Name()),
		slog.String("bucket", src.Bucket), slog.String("path", src.Path))
	var store backup.Store
	var err error
	if src.Type == backup.Azure {
		// The forge's account key only opens its own storage account.
		store, err = backup.OpenAzure(ctx, src, nil)
	} else {
		store, err = r.BackupSource(ctx, src)
	}
	if err != nil {
		slog.Error("open the backup", slog.String("error", err.Error()))
		return 1
	}
	if err := backup.Restore(ctx, r, store); err != nil {
		slog.Error("restore failed", slog.String("error", err.Error()))
		return 1
	}
	slog.Info("restore completed")
	return 0
}
