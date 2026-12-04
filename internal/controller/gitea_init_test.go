/*
Copyright 2024.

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

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"

	hyperv1 "hyperspike.io/forge-operator/api/v1"
)

var _ = Describe("init containers", func() {
	gitea := func(image string) *hyperv1.Forge {
		return &hyperv1.Forge{
			ObjectMeta: metav1.ObjectMeta{Name: "forge", Namespace: "default"},
			Spec:       hyperv1.ForgeSpec{Image: image},
		}
	}

	for _, img := range []string{"gitea/gitea:1.27.3", "codeberg.org/forgejo/forgejo:17.0.2"} {
		It("runs everything but the migration in anvil for "+img, func() {
			g := gitea(img)
			cs := initContainers(g)
			names := make([]string, 0, len(cs))
			for _, c := range cs {
				names = append(names, c.Name)
			}
			Expect(names).To(Equal([]string{initDirsContainer, initAppIniContainer, migrateContainer, configureContainer}))

			for _, c := range cs {
				if c.Name == migrateContainer {
					// The forge's own binary, run directly: no shell.
					Expect(c.Image).To(Equal(img))
					Expect(c.Command).To(Equal([]string{"gitea", "migrate"}))
					continue
				}
				Expect(c.Image).To(Equal(anvilImage(g)), c.Name)
				Expect(c.Command[0]).To(Equal("/manager"), c.Name)
			}
			Expect(containerNamed(cs, initDirsContainer).Command).To(Equal([]string{"/manager", "init-dirs"}))
			Expect(containerNamed(cs, initAppIniContainer).Command).To(Equal([]string{"/manager", "env-to-ini"}))
			Expect(containerNamed(cs, configureContainer).Command).To(Equal([]string{"/manager", "configure"}))
		})
	}

	It("runs init-directories as root, to hand the volume to the git user, and the rest as git", func() {
		cs := initContainers(gitea("gitea/gitea:1.27.3"))
		Expect(*containerNamed(cs, initDirsContainer).SecurityContext.RunAsUser).To(BeZero())
		for _, name := range []string{initAppIniContainer, migrateContainer, configureContainer} {
			Expect(containerNamed(cs, name).SecurityContext.RunAsUser).To(Equal(nonRootID()), name)
		}
	})

	It("mounts the inline config only where app.ini is written", func() {
		cs := initContainers(gitea("gitea/gitea:1.27.3"))
		for _, c := range cs {
			mounts := make([]string, 0, len(c.VolumeMounts))
			for _, m := range c.VolumeMounts {
				mounts = append(mounts, m.Name)
			}
			if c.Name == initAppIniContainer {
				Expect(mounts).To(ContainElement("inline-config-sources"))
			} else {
				Expect(mounts).NotTo(ContainElement("inline-config-sources"), c.Name)
			}
		}
	})
})

var _ = Describe("deleteStaleInitSecrets", func() {
	ctx := context.Background()
	const giteaName = "stale-init-test"
	initKey := types.NamespacedName{Name: giteaName + "-init", Namespace: DEFAULT}
	configKey := types.NamespacedName{Name: giteaName + "-config", Namespace: DEFAULT}

	AfterEach(func() {
		cleanup(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: initKey.Name, Namespace: DEFAULT}})
		cleanup(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: configKey.Name, Namespace: DEFAULT}})
		cleanup(ctx, &hyperv1.Forge{ObjectMeta: metav1.ObjectMeta{Name: giteaName, Namespace: DEFAULT}})
	})

	It("deletes the script Secrets the Gitea controls and leaves others alone", func() {
		newGitea(ctx, giteaName)
		gitea := mustGetGitea(ctx, types.NamespacedName{Name: giteaName, Namespace: DEFAULT})
		r := &ForgeReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: events.NewFakeRecorder(10)}
		Expect(r.upsertSecret(ctx, gitea, initKey.Name, map[string]string{"init_directory_structure.sh": "#!/bin/bash"}, false)).To(Succeed())
		Expect(k8sClient.Create(ctx, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: configKey.Name, Namespace: DEFAULT},
			StringData: map[string]string{"mine": "yes"},
		})).To(Succeed())

		Expect(r.deleteStaleInitSecrets(ctx, gitea)).To(Succeed())
		err := k8sClient.Get(ctx, initKey, &corev1.Secret{})
		Expect(apierrors.IsNotFound(err)).To(BeTrue(), "the operator's -init Secret is deleted")
		Expect(k8sClient.Get(ctx, configKey, &corev1.Secret{})).To(Succeed(), "a Secret the Gitea doesn't control is kept")

		Expect(r.upsertSecret(ctx, gitea, initKey.Name, map[string]string{"init_directory_structure.sh": "#!/bin/bash"}, false)).To(Succeed())
		Expect(r.deleteStaleInitSecrets(ctx, gitea)).To(Succeed())
		Expect(k8sClient.Get(ctx, initKey, &corev1.Secret{})).To(Succeed(), "each Gitea is checked once per process")
	})
})
