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

package controller

import (
	"context"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/events"
	"sigs.k8s.io/controller-runtime/pkg/client"

	hyperspikeiov1 "hyperspike.io/forge-operator/api/v1"
	hclient "hyperspike.io/forge-operator/internal/client"
)

const azureTestHost = "azure.example.com"

var _ = Describe("Gitea object storage on Azure", func() {
	ctx := context.Background()

	azureGitea := func(name string) *hyperspikeiov1.Forge {
		return &hyperspikeiov1.Forge{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: DEFAULT},
			Spec: hyperspikeiov1.ForgeSpec{
				Ingress:       hyperspikeiov1.IngressSpec{Host: azureTestHost},
				ObjectStorage: &hyperspikeiov1.ObjectSpec{Type: Azure, Region: "westeurope"},
			},
		}
	}

	It("configures Gitea's azureblob storage with the account key", func() {
		g := azureGitea("az-config")
		account := hclient.AzureAccountName(objectBucketName(g))
		Expect(strings.Split(storageSvc(g, "key2", "s3cret"), "\n")).To(ConsistOf(
			"STORAGE_TYPE=azureblob",
			"AZURE_BLOB_ENDPOINT=https://"+account+".blob.core.windows.net/",
			"AZURE_BLOB_ACCOUNT_NAME="+account,
			"AZURE_BLOB_ACCOUNT_KEY=s3cret",
			"AZURE_BLOB_CONTAINER="+hclient.AzureContainer,
		))

		g.Spec.ObjectStorage.Endpoint = "https://" + account + ".blob.core.usgovcloudapi.net/"
		Expect(storageSvc(g, "key1", "s3cret")).To(ContainSubstring(
			"AZURE_BLOB_ENDPOINT=" + g.Spec.ObjectStorage.Endpoint + "\n"))
	})

	It("passes the Gitea's bucket to the client, whose keys belong to it", func() {
		g := azureGitea("az-opts")
		Expect(objectStorageOpts(g).Bucket).To(Equal(objectBucketName(g)))
	})

	It("writes backups to the backup bucket's container", func() {
		g := azureGitea("az-endpoint")
		backupAccount := hclient.AzureAccountName("forge-operator-backup-x")
		Expect(backupEndpoint(g, "forge-operator-backup-x")).To(Equal(
			"https://" + backupAccount + ".blob.core.windows.net/" + hclient.AzureContainer))

		By("reaching the backup account on the domain of the Gitea's own endpoint")
		account := hclient.AzureAccountName(objectBucketName(g))
		g.Spec.ObjectStorage.Endpoint = "https://" + account + ".blob.core.usgovcloudapi.net/"
		Expect(backupEndpoint(g, "forge-operator-backup-x")).To(Equal(
			"https://" + backupAccount + ".blob.core.usgovcloudapi.net/" + hclient.AzureContainer))

		g.Spec.ObjectStorage = &hyperspikeiov1.ObjectSpec{Type: S3, Endpoint: "s3.example.com"}
		Expect(backupEndpoint(g, "b")).To(Equal("s3.example.com"))
	})

	It("restores with the backup's container and the restore token", func() {
		g := azureGitea("az-restore")
		spec := &corev1.PodSpec{}
		addRestoreContainer(g, spec, &hyperspikeiov1.BackupDestination{Type: Azure, Bucket: "forge-operator-backup-x", Path: "nightly/"})
		Expect(spec.InitContainers).To(HaveLen(1))
		vars := map[string]corev1.EnvVar{}
		for _, e := range spec.InitContainers[0].Env {
			vars[e.Name] = e
		}
		Expect(vars["ANVIL_RESTORE_TYPE"].Value).To(Equal(Azure))
		Expect(vars["ANVIL_RESTORE_ENDPOINT"].Value).To(Equal(hclient.Azure.ContainerURL("forge-operator-backup-x", "")))
		token := vars["ANVIL_RESTORE_TOKEN"].ValueFrom
		Expect(token).NotTo(BeNil())
		Expect(token.SecretKeyRef.Name).To(Equal(backupTokenSecret(g)))
		Expect(token.SecretKeyRef.Key).To(Equal(restoreTokenKey))
		// The token goes once the restore is done, perhaps before the
		// StatefulSet drops this container.
		Expect(token.SecretKeyRef.Optional).To(HaveValue(BeTrue()))

		By("leaving other providers' restores on the forge's own credentials")
		spec = &corev1.PodSpec{}
		addRestoreContainer(g, spec, &hyperspikeiov1.BackupDestination{Type: S3, Bucket: "b", Path: "nightly/"})
		for _, e := range spec.InitContainers[0].Env {
			Expect(e.Name).NotTo(Equal("ANVIL_RESTORE_TOKEN"))
		}
	})

	It("refuses Forgejo before calling Azure", func() {
		g := azureGitea("az-forgejo")
		g.Spec.Image = "codeberg.org/forgejo/forgejo:17.0.2"
		r := &ForgeReconciler{
			Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: events.NewFakeRecorder(5),
			NewObjectClient: func(context.Context, *hclient.ObjectOpts) (hclient.ObjectClient, error) {
				Fail("called Azure for a Forgejo")
				return nil, nil
			},
		}
		_, err := r.upsertObject(ctx, g)
		Expect(err).To(MatchError(ContainSubstring("forgejo")))
	})

	Describe("validation", func() {
		It("needs a region", func() {
			g := azureGitea("az-no-region")
			g.Spec.ObjectStorage.Region = ""
			err := k8sClient.Create(ctx, g)
			Expect(apierrors.IsInvalid(err)).To(BeTrue(), "%v", err)
			Expect(err.Error()).To(ContainSubstring("azure needs a region"))
		})

		// The rule matches the image's repository, as isForgejo does, so a
		// tag or digest naming Forgejo doesn't make a Gitea one.
		DescribeTable("rejects Forgejo",
			func(image string) {
				g := azureGitea("az-forgejo-cel")
				g.Spec.Image = image
				err := k8sClient.Create(ctx, g, client.DryRunAll)
				if !isForgejo(image) {
					Expect(err).NotTo(HaveOccurred())
					return
				}
				Expect(apierrors.IsInvalid(err)).To(BeTrue(), "%v", err)
				Expect(err.Error()).To(ContainSubstring("Forgejo can't use objectStorage of type azure"))
			},
			Entry("Forgejo", "codeberg.org/Forgejo/forgejo:17.0.2"),
			Entry("Forgejo without a tag", "forgejo"),
			Entry("Forgejo by digest", "codeberg.org/forgejo/forgejo@sha256:0123"),
			Entry("a registry named for Forgejo", "forgejo.example.com:5000/gitea/gitea:1.24"),
			Entry("a Gitea tag naming Forgejo", "gitea/gitea:1.24-forgejo-compat"),
			Entry("a Gitea digest", "gitea/gitea@sha256:forgejo"),
			Entry("a Gitea on a registry port", "registry:5000/gitea/gitea:1.24"),
		)

		It("rejects workload identity", func() {
			g := azureGitea("az-irsa")
			g.Spec.ObjectStorage.Credentials = credentialsIRSA
			err := k8sClient.Create(ctx, g)
			Expect(apierrors.IsInvalid(err)).To(BeTrue(), "%v", err)
			Expect(err.Error()).To(ContainSubstring("irsa and podIdentity need type s3"))
		})

		It("accepts a Gitea with backups", func() {
			g := azureGitea("az-valid")
			g.Spec.Backup = &hyperspikeiov1.GiteaBackupSpec{}
			Expect(k8sClient.Create(ctx, g)).To(Succeed())
			DeferCleanup(func() { _ = k8sClient.Delete(ctx, g) })
		})
	})
})
