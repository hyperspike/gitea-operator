//go:build integration

/*
Copyright 2026.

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

package integration

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/arm"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/cloud"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/container"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/sas"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	hclient "hyperspike.io/forge-operator/internal/client"
)

const azuriteImage = "mcr.microsoft.com/azure-storage/azurite:3.35.0"

type staticToken struct{}

func (staticToken) GetToken(context.Context, policy.TokenRequestOptions) (azcore.AccessToken, error) {
	return azcore.AccessToken{Token: "integration", ExpiresOn: time.Now().Add(time.Hour)}, nil
}

// The azure client's backup access runs against Azurite, which checks the
// tokens it issues the way Blob Storage does. Resource Manager has no
// emulator; a stub answers the one call backup access makes there, listing
// the storage account's keys.
var _ = Describe("Object storage clients", func() {
	Context("azure backup access", Ordered, func() {
		const bucket = "forge-operator-backup-it"
		var (
			ctx     = context.Background()
			account = hclient.AzureSettings{
				SubscriptionID: "00000000-0000-0000-0000-000000000000", ResourceGroup: "it",
			}.AccountName(bucket)
			key     string
			blobURL string
			obj     hclient.ObjectClient
			owner   *container.Client
			who     = hclient.Principal{User: "forge-operator-it-default"}
		)

		BeforeAll(func() {
			raw := make([]byte, 64)
			_, err := rand.Read(raw)
			Expect(err).NotTo(HaveOccurred())
			key = base64.StdEncoding.EncodeToString(raw)

			azurite, err := testcontainers.Run(ctx, azuriteImage,
				testcontainers.WithEnv(map[string]string{"AZURITE_ACCOUNTS": account + ":" + key}),
				testcontainers.WithCmd("azurite-blob", "--blobHost", "0.0.0.0", "--skipApiVersionCheck"),
				testcontainers.WithExposedPorts("10000/tcp"),
				testcontainers.WithWaitStrategy(wait.ForListeningPort("10000/tcp")),
			)
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(func() { _ = testcontainers.TerminateContainer(azurite) })
			endpoint, err := azurite.PortEndpoint(ctx, "10000/tcp", "http")
			Expect(err).NotTo(HaveOccurred())
			blobURL = endpoint + "/" + account + "/"

			armStub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.Method != http.MethodPost || !strings.HasSuffix(req.URL.Path, "/storageAccounts/"+account+"/listKeys") {
					http.Error(w, "unexpected "+req.Method+" "+req.URL.Path, http.StatusBadRequest)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{"keys": []any{
					map[string]any{"keyName": "key1", "value": key, "permissions": "FULL"},
				}})
			}))
			DeferCleanup(armStub.Close)

			armOpts := &arm.ClientOptions{DisableRPRegistration: true}
			armOpts.InsecureAllowCredentialWithHTTP = true
			armOpts.Retry.MaxRetries = -1
			armOpts.Cloud = cloud.Configuration{Services: map[cloud.ServiceName]cloud.ServiceConfiguration{
				cloud.ResourceManager: {Endpoint: armStub.URL, Audience: "https://management.azure.com"},
			}}
			obj, err = hclient.NewAzureObjectClient(ctx, hclient.AzureSettings{
				SubscriptionID: "00000000-0000-0000-0000-000000000000",
				ResourceGroup:  "it",
				KeyVault:       "/subscriptions/x/resourceGroups/it/providers/Microsoft.KeyVault/vaults/it",
				EncryptionIdentity: "/subscriptions/x/resourceGroups/it/providers/" +
					"Microsoft.ManagedIdentity/userAssignedIdentities/it",
				IPRanges:      []string{"203.0.113.0/24"},
				Credential:    staticToken{},
				ARM:           armOpts,
				BlobURL:       func(string) string { return blobURL },
				TokenProtocol: sas.ProtocolHTTPSandHTTP,
			}, &hclient.ObjectOpts{CloudProvider: "azure", Region: "westeurope", Bucket: "forge-operator-it"})
			Expect(err).NotTo(HaveOccurred())

			// Resource Manager would create the container with the account.
			cred, err := container.NewSharedKeyCredential(account, key)
			Expect(err).NotTo(HaveOccurred())
			owner, err = container.NewClientWithSharedKeyCredential(blobURL+hclient.AzureContainer, cred, nil)
			Expect(err).NotTo(HaveOccurred())
			_, err = owner.Create(ctx, nil)
			Expect(err).NotTo(HaveOccurred())
		})

		withToken := func(token string) *container.Client {
			GinkgoHelper()
			c, err := container.NewClientWithNoCredential(blobURL+hclient.AzureContainer+"?"+token, nil)
			Expect(err).NotTo(HaveOccurred())
			return c
		}
		upload := func(c *container.Client, name string) error {
			_, err := c.NewBlockBlobClient(name).UploadBuffer(ctx, []byte("backup of "+name), nil)
			return err
		}
		download := func(c *container.Client, name string) (string, error) {
			resp, err := c.NewBlobClient(name).DownloadStream(ctx, nil)
			if err != nil {
				return "", err
			}
			defer func() { _ = resp.Body.Close() }()
			b, err := io.ReadAll(resp.Body)
			return string(b), err
		}
		list := func(c *container.Client, prefix string) ([]string, error) {
			var names []string
			pager := c.NewListBlobsFlatPager(&container.ListBlobsFlatOptions{Prefix: &prefix})
			for pager.More() {
				page, err := pager.NextPage(ctx)
				if err != nil {
					return nil, err
				}
				for _, b := range page.Segment.BlobItems {
					names = append(names, *b.Name)
				}
			}
			return names, nil
		}
		tokens := func() (hclient.BackupAccess, hclient.BackupTokens) {
			ba, ok := obj.(hclient.BackupAccess)
			Expect(ok).To(BeTrue())
			bt, ok := obj.(hclient.BackupTokens)
			Expect(ok).To(BeTrue())
			return ba, bt
		}

		var backupToken, restoreToken string

		It("issues a backup token that writes, reads and lists, but can't delete", func() {
			ba, bt := tokens()
			Expect(bt.BackupEndpoint(bucket)).To(Equal(blobURL + hclient.AzureContainer))
			Expect(ba.GrantBackup(who, bucket)).To(Succeed())
			var err error
			backupToken, err = bt.BackupToken(who, bucket, false)
			Expect(err).NotTo(HaveOccurred())
			Expect(backupToken).To(ContainSubstring("si=backup"))

			c := withToken(backupToken)
			Expect(upload(c, "nightly/manifest.json")).To(Succeed())
			Expect(upload(c, "nightly/data.tar.zst")).To(Succeed())
			Expect(download(c, "nightly/manifest.json")).To(Equal("backup of nightly/manifest.json"))
			Expect(list(c, "nightly/")).To(ConsistOf("nightly/manifest.json", "nightly/data.tar.zst"))
			_, err = c.NewBlobClient("nightly/manifest.json").Delete(ctx, nil)
			Expect(err).To(HaveOccurred(), "a backup token must not delete")
		})

		It("issues a restore token that reads and lists, but can't write", func() {
			ba, bt := tokens()
			Expect(ba.GrantRestore(who, bucket)).To(Succeed())
			var err error
			restoreToken, err = bt.BackupToken(who, bucket, true)
			Expect(err).NotTo(HaveOccurred())

			c := withToken(restoreToken)
			Expect(download(c, "nightly/data.tar.zst")).To(Equal("backup of nightly/data.tar.zst"))
			Expect(list(c, "nightly/")).To(HaveLen(2))
			Expect(upload(c, "nightly/evil")).NotTo(Succeed(), "a restore token must not write")
		})

		It("keeps the other policies when it grants again", func() {
			ba, _ := tokens()
			Expect(ba.GrantBackup(who, bucket)).To(Succeed())
			resp, err := owner.GetAccessPolicy(ctx, nil)
			Expect(err).NotTo(HaveOccurred())
			ids := make([]string, 0, len(resp.SignedIdentifiers))
			for _, s := range resp.SignedIdentifiers {
				ids = append(ids, *s.ID)
			}
			Expect(ids).To(ConsistOf("backup", HavePrefix("restore-")))
		})

		It("revokes each token with its policy", func() {
			ba, _ := tokens()
			Expect(ba.RevokeBackup(who, bucket)).To(Succeed())
			Eventually(func() error {
				return upload(withToken(backupToken), fmt.Sprintf("late/%d", time.Now().UnixNano()))
			}).WithTimeout(time.Minute).ShouldNot(Succeed())
			_, err := download(withToken(restoreToken), "nightly/manifest.json")
			Expect(err).NotTo(HaveOccurred(), "revoking backup access leaves the restore")

			Expect(ba.RevokeRestore(who, bucket)).To(Succeed())
			Eventually(func() error {
				_, err := download(withToken(restoreToken), "nightly/manifest.json")
				return err
			}).WithTimeout(time.Minute).ShouldNot(Succeed())
			Expect(ba.RevokeRestore(who, bucket)).To(Succeed(), "revoking twice finds nothing to do")
		})

		It("deletes a backup's files by prefix", func() {
			ba, _ := tokens()
			_, err := owner.NewBlockBlobClient("other/keep").UploadBuffer(ctx, []byte("x"), nil)
			Expect(err).NotTo(HaveOccurred())
			Expect(ba.DeletePrefix(bucket, "nightly/")).To(Succeed())
			Expect(list(owner, "")).To(ConsistOf("other/keep"))
		})
	})
})
