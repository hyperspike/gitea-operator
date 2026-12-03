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

package backup

import (
	"context"
	"errors"
	"io"
	"strings"

	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/blob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/container"
)

// Azure is the Source type of Azure Blob Storage.
const Azure = "azure"

// OpenAzure opens a backup in Azure Blob Storage: src.Endpoint is the URL of
// the bucket's container, and src.Token a SAS for it. The forge's own
// account key only opens its own storage account, so backups on Azure go
// through a token the operator issues instead of the forge's storage.
func OpenAzure(ctx context.Context, src Source, opts *container.ClientOptions) (Store, error) {
	if src.Endpoint == "" || src.Token == "" {
		return nil, errors.New("an azure backup needs its container URL and a token")
	}
	c, err := container.NewClientWithNoCredential(strings.TrimSuffix(src.Endpoint, "/")+"?"+src.Token, opts)
	if err != nil {
		return nil, err
	}
	return &azureStore{ctx: ctx, c: c, prefix: src.Path}, nil
}

// azureStore is a Store in a blob container, under prefix.
type azureStore struct {
	ctx    context.Context
	c      *container.Client
	prefix string
}

func (s *azureStore) Iterate(fn func(path string, size int64, r io.Reader) error) error {
	pager := s.c.NewListBlobsFlatPager(&container.ListBlobsFlatOptions{Prefix: &s.prefix})
	for pager.More() {
		page, err := pager.NextPage(s.ctx)
		if err != nil {
			return err
		}
		for _, item := range page.Segment.BlobItems {
			if item.Name == nil {
				continue
			}
			var size int64
			if item.Properties != nil && item.Properties.ContentLength != nil {
				size = *item.Properties.ContentLength
			}
			if err := s.read(*item.Name, func(r io.Reader) error {
				return fn(strings.TrimPrefix(*item.Name, s.prefix), size, r)
			}); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *azureStore) read(name string, fn func(io.Reader) error) error {
	resp, err := s.c.NewBlobClient(name).DownloadStream(s.ctx, nil)
	if err != nil {
		return err
	}
	body := resp.NewRetryReader(s.ctx, nil)
	defer func() { _ = body.Close() }()
	return fn(body)
}

func (s *azureStore) Save(path string, r io.Reader, _ int64) (int64, error) {
	counted := &countingReader{r: r}
	_, err := s.c.NewBlockBlobClient(s.prefix+path).UploadStream(s.ctx, counted, nil)
	return counted.n, err
}

func (s *azureStore) Open(path string) (io.ReadCloser, error) {
	resp, err := s.c.NewBlobClient(s.prefix+path).DownloadStream(s.ctx, &blob.DownloadStreamOptions{})
	if err != nil {
		return nil, err
	}
	return resp.NewRetryReader(s.ctx, nil), nil
}

type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}
