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
	"iter"

	"gitea.dev/models/db"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/storage"
	"xorm.io/xorm"

	anvil "hyperspike.io/gitea-operator/anvil/internal/backend"
	"hyperspike.io/gitea-operator/anvil/internal/backup"
)

var _ backup.Restorer = backend{}

// engine is the forge's database engine.
func engine(ctx context.Context) (*xorm.Engine, error) {
	sess, ok := db.GetEngine(ctx).(interface{ Engine() *xorm.Engine })
	if !ok {
		return nil, fmt.Errorf("no database engine")
	}
	return sess.Engine(), nil
}

func (backend) ConfigPath() string { return anvil.ConfigPath }

func (b backend) DatabaseTables(ctx context.Context) ([]string, error) {
	if err := b.InitDB(ctx); err != nil {
		return nil, err
	}
	e, err := engine(ctx)
	if err != nil {
		return nil, err
	}
	tables, err := e.DBMetas()
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(tables))
	for _, t := range tables {
		names = append(names, t.Name)
	}
	return names, nil
}

func (backend) RestoreDatabase(ctx context.Context, statements iter.Seq2[string, error]) error {
	e, err := engine(ctx)
	if err != nil {
		return err
	}
	return backup.ExecSQL(ctx, e.DB().DB, string(setting.Database.Type) == "postgres", statements)
}

func (backend) BackupDestination(ctx context.Context, bucket, prefix string) (backup.Store, error) {
	return openBucket(ctx, backup.Source{Bucket: bucket, Path: prefix})
}

func (backend) BackupSource(ctx context.Context, src backup.Source) (backup.Store, error) {
	return openBucket(ctx, src)
}

// openBucket opens a bucket with the forge's own object storage settings and
// credentials, those of its [storage] section, at src's endpoint and region
// when they're set.
func openBucket(ctx context.Context, src backup.Source) (backup.Store, error) {
	if err := loadSettings(); err != nil {
		return nil, err
	}
	forge := setting.Attachment.Storage
	if forge == nil || forge.Type != setting.MinioStorageType {
		return nil, fmt.Errorf("backups need object storage")
	}
	cfg := forge.MinioConfig
	cfg.Bucket = src.Bucket
	cfg.BasePath = src.Path
	cfg.ServeDirect = false
	if src.Endpoint != "" {
		cfg.Endpoint = src.Endpoint
	}
	if src.Region != "" {
		cfg.Location = src.Region
	}
	s, err := storage.NewMinioStorage(ctx, &setting.Storage{Type: setting.MinioStorageType, MinioConfig: cfg})
	if err != nil {
		return nil, err
	}
	return store{s}, nil
}
