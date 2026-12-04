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
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/config"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	hyperspikeiov1 "hyperspike.io/forge-operator/api/v1"
)

var _ = Describe("Referenced secrets", func() {
	selector := func(name, key string) *corev1.SecretKeySelector {
		return &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: name}, Key: key}
	}

	It("indexes the secrets spec.smtp references", func() {
		gitea := &hyperspikeiov1.Gitea{}
		Expect(giteaSecretRefs(gitea)).To(BeEmpty())
		gitea.Spec.SMTP = &hyperspikeiov1.SMTPSpec{User: selector("smtp", "user"), Password: selector("smtp", "password")}
		Expect(giteaSecretRefs(gitea)).To(Equal([]string{"smtp"}))
		gitea.Spec.SMTP.Password = selector("smtp-pw", "password")
		Expect(giteaSecretRefs(gitea)).To(Equal([]string{"smtp", "smtp-pw"}))
	})

	It("indexes the secrets spec.configFrom and spec.indexer.url reference", func() {
		gitea := &hyperspikeiov1.Gitea{}
		gitea.Spec.ConfigFrom = []hyperspikeiov1.ConfigFromSource{
			{Section: sectionMailer, Key: "PASSWD", SecretKeyRef: *selector("values", "passwd")},
			{Section: "oauth2_client", Key: "X", SecretKeyRef: *selector("values", "x")},
		}
		gitea.Spec.Indexer = &hyperspikeiov1.IndexerSpec{Issues: "meilisearch", URL: selector("search", "url")}
		Expect(giteaSecretRefs(gitea)).To(Equal([]string{"values", "search"}))
	})

	It("indexes the secret spec.authToken references", func() {
		repo := &hyperspikeiov1.MigrateRepo{}
		Expect(migrateRepoSecretRefs(repo)).To(BeEmpty())
		repo.Spec.AuthToken = selector("token", "token")
		Expect(migrateRepoSecretRefs(repo)).To(Equal([]string{"token"}))
	})

	Describe("watch", func() {
		const (
			repoName   = "secret-refs-test"
			secretName = "secret-refs-test-token"
			otherName  = "secret-refs-test-other"
		)
		var (
			cancel   context.CancelFunc
			requests chan types.NamespacedName
			mgr      ctrl.Manager
		)
		ctx := context.Background()
		repoKey := types.NamespacedName{Name: repoName, Namespace: DEFAULT}

		// received reports whether the watch enqueued the MigrateRepo.
		received := func() bool {
			for {
				select {
				case req := <-requests:
					if req == repoKey {
						return true
					}
				default:
					return false
				}
			}
		}
		// drain lets startup events settle, then empties the queue.
		drain := func() {
			time.Sleep(500 * time.Millisecond)
			for received() {
			}
		}
		updateSecret := func(name string, mutate func(*corev1.Secret)) {
			s := &corev1.Secret{}
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: DEFAULT}, s)).To(Succeed())
			mutate(s)
			Expect(k8sClient.Update(ctx, s)).To(Succeed())
		}

		BeforeEach(func() {
			requests = make(chan types.NamespacedName, 100)
			var err error
			// The manager's own cache settings, which keep Secrets without
			// their data.
			mgr, err = ctrl.NewManager(cfg, ctrl.Options{
				Scheme:     k8sClient.Scheme(),
				Metrics:    metricsserver.Options{BindAddress: "0"},
				Controller: config.Controller{SkipNameValidation: new(true)},
				Cache:      CacheOptions(cache.Options{}),
				Client:     client.Options{Cache: &client.CacheOptions{DisableFor: UncachedObjects()}},
			})
			Expect(err).NotTo(HaveOccurred())
			b, err := watchSecretRefs(mgr, ctrl.NewControllerManagedBy(mgr), &hyperspikeiov1.MigrateRepo{},
				&hyperspikeiov1.MigrateRepoList{}, migrateRepoSecretRefs)
			Expect(err).NotTo(HaveOccurred())
			Expect(b.For(&hyperspikeiov1.MigrateRepo{}).Named("secretrefstest").
				Complete(reconcile.Func(func(_ context.Context, req reconcile.Request) (reconcile.Result, error) {
					requests <- req.NamespacedName
					return reconcile.Result{}, nil
				}))).To(Succeed())

			var mgrCtx context.Context
			mgrCtx, cancel = context.WithCancel(ctx)
			go func() {
				defer GinkgoRecover()
				Expect(mgr.Start(mgrCtx)).To(Succeed())
			}()

			for _, name := range []string{secretName, otherName} {
				Expect(k8sClient.Create(ctx, &corev1.Secret{
					ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: DEFAULT},
					Data:       map[string][]byte{"token": []byte("v1")},
				})).To(Succeed())
			}
			Expect(k8sClient.Create(ctx, &hyperspikeiov1.MigrateRepo{
				ObjectMeta: metav1.ObjectMeta{Name: repoName, Namespace: DEFAULT},
				Spec: hyperspikeiov1.MigrateRepoSpec{
					Org:       &hyperspikeiov1.OrgRef{Name: "secret-refs-test-org"},
					URL:       "https://github.com/example/src.git",
					Service:   "github",
					AuthToken: selector(secretName, "token"),
				},
			})).To(Succeed())
			// The create itself enqueues the MigrateRepo; wait for it, then
			// discard anything else queued during startup.
			Eventually(received, 10*time.Second, 50*time.Millisecond).Should(BeTrue())
			drain()
		})

		AfterEach(func() {
			cancel()
			cleanup(ctx, &hyperspikeiov1.MigrateRepo{ObjectMeta: metav1.ObjectMeta{Name: repoName, Namespace: DEFAULT}})
			for _, name := range []string{secretName, otherName} {
				cleanup(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: DEFAULT}})
			}
		})

		It("reconciles the referencing resource when the secret's data changes", func() {
			updateSecret(secretName, func(s *corev1.Secret) { s.Data["token"] = []byte("v2") })
			Eventually(received, 5*time.Second, 50*time.Millisecond).Should(BeTrue())
		})

		It("reconciles the referencing resource when the secret is deleted", func() {
			Expect(k8sClient.Delete(ctx, &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Name: secretName, Namespace: DEFAULT},
			})).To(Succeed())
			Eventually(received, 5*time.Second, 50*time.Millisecond).Should(BeTrue())
		})

		It("ignores metadata-only changes", func() {
			updateSecret(secretName, func(s *corev1.Secret) { s.Labels = map[string]string{"touched": "true"} })
			Consistently(received, time.Second, 50*time.Millisecond).Should(BeFalse())
		})

		It("caches Secrets without their data, and reads them from the API server", func() {
			key := types.NamespacedName{Name: secretName, Namespace: DEFAULT}
			read := &corev1.Secret{}
			Expect(mgr.GetClient().Get(ctx, key, read)).To(Succeed())
			Expect(read.Data).NotTo(BeEmpty())
			Expect(read.Annotations).NotTo(HaveKey(dataHashAnnotation))

			cached := &corev1.Secret{}
			Expect(mgr.GetCache().Get(ctx, key, cached)).To(Succeed())
			Expect(cached.Data).To(BeEmpty())
			Expect(cached.ManagedFields).To(BeEmpty())
			Expect(cached.Annotations).To(HaveKeyWithValue(dataHashAnnotation, hashSecretData(read.Data)))
		})

		It("ignores secrets nothing references", func() {
			updateSecret(otherName, func(s *corev1.Secret) { s.Data["token"] = []byte("v2") })
			Consistently(received, time.Second, 50*time.Millisecond).Should(BeFalse())
		})
	})
})
