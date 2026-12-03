//go:build integration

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
	"io"
	"strings"
	"testing"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/container"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/sas"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
)

const (
	azuriteImage = "mcr.microsoft.com/azure-storage/azurite:3.35.0"
	// Azurite's well-known development account.
	azuriteAccount = "devstoreaccount1"
	azuriteKey     = "Eby8vdM02xNOcqFlqUwJPLlmEtlCDXJ1OUzFT50uSRZ6IFsuFq2UVErCz4I6tq/K1SZFPTOtr/KBHBeksoGMGw=="
)

// TestAzureStore writes, lists and reads a backup in Azurite through a
// container token that can't delete, as the operator issues for backups.
func TestAzureStore(t *testing.T) {
	ctx := context.Background()
	azurite, err := testcontainers.Run(ctx, azuriteImage,
		testcontainers.WithCmd("azurite-blob", "--blobHost", "0.0.0.0", "--skipApiVersionCheck"),
		testcontainers.WithExposedPorts("10000/tcp"),
		testcontainers.WithWaitStrategy(wait.ForListeningPort("10000/tcp")),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = testcontainers.TerminateContainer(azurite) })
	endpoint, err := azurite.PortEndpoint(ctx, "10000/tcp", "http")
	if err != nil {
		t.Fatal(err)
	}
	containerURL := endpoint + "/" + azuriteAccount + "/gitea"

	cred, err := container.NewSharedKeyCredential(azuriteAccount, azuriteKey)
	if err != nil {
		t.Fatal(err)
	}
	owner, err := container.NewClientWithSharedKeyCredential(containerURL, cred, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := owner.Create(ctx, nil); err != nil {
		t.Fatal(err)
	}
	q, err := sas.BlobSignatureValues{
		Protocol:      sas.ProtocolHTTPSandHTTP,
		ExpiryTime:    time.Now().UTC().Add(time.Hour),
		Permissions:   (&sas.ContainerPermissions{Read: true, Create: true, Write: true, List: true}).String(),
		ContainerName: "gitea",
	}.SignWithSharedKey(cred)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := OpenAzure(ctx, Source{Type: Azure, Endpoint: containerURL}, nil); err == nil {
		t.Fatal("opened without a token")
	}
	store, err := OpenAzure(ctx, Source{Type: Azure, Endpoint: containerURL + "/", Path: "nightly/", Token: q.Encode()}, nil)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{"manifest.json": `{"format":1}`, "parts/db.sql.zst": strings.Repeat("x", 3<<20)}
	for name, body := range files {
		n, err := store.Save(name, strings.NewReader(body), -1)
		if err != nil {
			t.Fatalf("save %s: %v", name, err)
		}
		if n != int64(len(body)) {
			t.Errorf("save %s wrote %d bytes, want %d", name, n, len(body))
		}
	}

	r, err := store.Open("manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(r)
	_ = r.Close()
	if err != nil || string(got) != files["manifest.json"] {
		t.Fatalf("open manifest.json = %q, %v", got, err)
	}

	seen := map[string]int64{}
	if err := store.Iterate(func(path string, size int64, r io.Reader) error {
		b, err := io.ReadAll(r)
		if err != nil {
			return err
		}
		if int64(len(b)) != size {
			t.Errorf("%s: read %d bytes of %d", path, len(b), size)
		}
		seen[path] = size
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(seen) != len(files) {
		t.Fatalf("iterated %v, want %d files", seen, len(files))
	}
	for name, body := range files {
		if seen[name] != int64(len(body)) {
			t.Errorf("iterated %s with size %d, want %d", name, seen[name], len(body))
		}
	}
	if _, err := store.Open("missing"); err == nil {
		t.Error("opened a file that isn't there")
	}
}
