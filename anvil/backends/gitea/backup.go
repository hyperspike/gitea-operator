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
	"io"
	"path/filepath"
	"sync"

	"gitea.dev/models/db"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/storage"
	"xorm.io/xorm"
	"xorm.io/xorm/schemas"

	// The dump covers the tables of the model packages linked in, which
	// register them in their init. These are all of them as of Gitea 1.27;
	// backup.CheckTables catches any a later version adds.
	_ "gitea.dev/models/actions"
	_ "gitea.dev/models/activities"
	_ "gitea.dev/models/admin"
	_ "gitea.dev/models/asymkey"
	_ "gitea.dev/models/auth"
	_ "gitea.dev/models/avatars"
	_ "gitea.dev/models/dbfs"
	_ "gitea.dev/models/git"
	_ "gitea.dev/models/issues"
	_ "gitea.dev/models/organization"
	_ "gitea.dev/models/packages"
	_ "gitea.dev/models/perm/access"
	_ "gitea.dev/models/project"
	_ "gitea.dev/models/pull"
	_ "gitea.dev/models/repo"
	_ "gitea.dev/models/secret"
	_ "gitea.dev/models/system"
	_ "gitea.dev/models/user"
	_ "gitea.dev/models/webhook"

	"hyperspike.io/gitea-operator/anvil/internal/backup"
)

var _ backup.Forge = backend{}

// loadSettings loads the settings the dump command loads, and opens the
// object stores, once: the pod restarts when app.ini changes.
var loadSettings = sync.OnceValue(func() error {
	setting.LoadCommonSettings()
	return storage.Init()
})

func (b backend) BackupLayout(ctx context.Context) (*backup.Layout, error) {
	if err := b.InitDB(ctx); err != nil {
		return nil, err
	}
	if err := loadSettings(); err != nil {
		return nil, err
	}
	layout := &backup.Layout{
		Database: string(setting.Database.Type),
		DataPath: setting.AppDataPath,
		RepoPath: setting.RepoRootPath,
		Exclude: []string{
			setting.Log.RootPath,
			setting.Indexer.IssuePath,
			setting.Indexer.RepoPath,
			setting.RepoArchive.Storage.Path,
			filepath.Join(setting.AppDataPath, "tmp"),
			backup.SessionPath(setting.SessionConfig.OriginalProvider, setting.SessionConfig.ProviderConfig),
		},
		Stores: map[string]backup.Store{},
	}
	add := func(name string, s storage.ObjectStorage, cfg *setting.Storage) {
		layout.Stores[name] = store{s}
		if cfg != nil && cfg.Type == setting.LocalStorageType {
			layout.Exclude = append(layout.Exclude, cfg.Path)
		}
	}
	add("attachments", storage.Attachments, setting.Attachment.Storage)
	add("avatars", storage.Avatars, setting.Avatar.Storage)
	add("repo-avatars", storage.RepoAvatars, setting.RepoAvatar.Storage)
	if setting.LFS.StartServer {
		add("lfs", storage.LFS, setting.LFS.Storage)
	}
	if setting.Packages.Enabled {
		add("packages", storage.Packages, setting.Packages.Storage)
	}
	if setting.Actions.Enabled {
		add("actions-log", storage.Actions, setting.Actions.LogStorage)
		add("actions-artifacts", storage.ActionsArtifacts, setting.Actions.ArtifactStorage)
	}
	return layout, nil
}

// Version is the forge's schema version table, which no package registers;
// the dump command adds it the same way. It must be named Version, which the
// name mapper turns into the table name "version".
type Version struct {
	ID      int64 `xorm:"pk autoincr"`
	Version int64
}

// DumpDatabase streams what the dump command's db.DumpDatabase writes to a
// file: every registered table and the version table. Streaming keeps a large
// database off the pod's ephemeral storage. It first fails if the database has
// tables the dump would leave out.
func (backend) DumpDatabase(ctx context.Context, w io.Writer) error {
	sess, ok := db.GetEngine(ctx).(interface{ Engine() *xorm.Engine })
	if !ok {
		return fmt.Errorf("no database engine")
	}
	e := sess.Engine()
	beans, err := db.NamesToBean()
	if err != nil {
		return err
	}
	tables := make([]*schemas.Table, 0, len(beans)+1)
	for _, bean := range append(beans, &Version{}) {
		t, err := e.TableInfo(bean)
		if err != nil {
			return err
		}
		tables = append(tables, t)
	}
	dumped := make([]string, 0, len(tables))
	for _, t := range tables {
		dumped = append(dumped, t.Name)
	}
	present, err := e.DBMetas()
	if err != nil {
		return err
	}
	names := make([]string, 0, len(present))
	for _, t := range present {
		names = append(names, t.Name)
	}
	if err := backup.CheckTables(dumped, names); err != nil {
		return err
	}
	return e.DumpTables(tables, w)
}

func (backend) BackupDestination(ctx context.Context, bucket, prefix string) (backup.Store, error) {
	if err := loadSettings(); err != nil {
		return nil, err
	}
	src := setting.Attachment.Storage
	if src == nil || src.Type != setting.MinioStorageType {
		return nil, fmt.Errorf("backups need object storage")
	}
	cfg := src.MinioConfig
	cfg.Bucket = bucket
	cfg.BasePath = prefix
	cfg.ServeDirect = false
	s, err := storage.NewMinioStorage(ctx, &setting.Storage{Type: setting.MinioStorageType, MinioConfig: cfg})
	if err != nil {
		return nil, err
	}
	return store{s}, nil
}

// store adapts a Gitea object store.
type store struct{ s storage.ObjectStorage }

func (s store) Iterate(fn func(path string, size int64, r io.Reader) error) error {
	return s.s.IterateObjects("", func(path string, obj storage.Object) error {
		defer func() { _ = obj.Close() }()
		info, err := obj.Stat()
		if err != nil {
			return err
		}
		return fn(path, info.Size(), obj)
	})
}

func (s store) Save(path string, r io.Reader) (int64, error) {
	return s.s.Save(path, r, -1)
}
