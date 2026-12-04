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
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	hyperspikeiov1 "hyperspike.io/forge-operator/api/v1"
)

var _ = Describe("User Controller", func() {
	ctx := context.Background()
	key := types.NamespacedName{Name: "user-test", Namespace: DEFAULT}
	const giteaName = "user-test-gitea"

	AfterEach(func() {
		cleanup(ctx, &hyperspikeiov1.User{ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: DEFAULT}})
		cleanup(ctx, &hyperspikeiov1.Gitea{ObjectMeta: metav1.ObjectMeta{Name: giteaName, Namespace: DEFAULT}})
	})

	It("waits for a Gitea instance that does not exist, and says so in status", func() {
		newUser(ctx, key.Name, "missing")
		r := &UserReconciler{Client: k8sClient, Scheme: k8sClient.Scheme()}
		res, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: key})
		u := &hyperspikeiov1.User{}
		Expect(k8sClient.Get(ctx, key, u)).To(Succeed())
		expectWaiting(res, err, u.Status.Conditions, reasonGiteaNotFound)
		Expect(controllerutil.ContainsFinalizer(u, userFinalizer)).To(BeTrue(), "the finalizer goes on before the account is created")
	})

	It("releases its finalizer on deletion once the Gitea instance is gone", func() {
		newUser(ctx, key.Name, "missing")
		r := &UserReconciler{Client: k8sClient, Scheme: k8sClient.Scheme()}
		_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: key})
		Expect(err).NotTo(HaveOccurred())
		u := &hyperspikeiov1.User{}
		Expect(k8sClient.Get(ctx, key, u)).To(Succeed())
		Expect(k8sClient.Delete(ctx, u)).To(Succeed())

		_, err = r.Reconcile(ctx, reconcile.Request{NamespacedName: key})
		Expect(err).NotTo(HaveOccurred())
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, key, u))).To(BeTrue())
	})

	It("waits while the Gitea instance is not ready", func() {
		newGitea(ctx, giteaName)
		newUser(ctx, key.Name, giteaName)
		r := &UserReconciler{Client: k8sClient, Scheme: k8sClient.Scheme()}
		res, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: key})
		u := &hyperspikeiov1.User{}
		Expect(k8sClient.Get(ctx, key, u)).To(Succeed())
		expectWaiting(res, err, u.Status.Conditions, reasonGiteaNotReady)
	})

	It("generates a password Secret with the default name and key when spec.password is unset", func() {
		u := &hyperspikeiov1.User{ObjectMeta: metav1.ObjectMeta{Name: "user-nopw", Namespace: DEFAULT}}
		secretKey := types.NamespacedName{Name: "user-nopw-password", Namespace: DEFAULT}
		DeferCleanup(func() {
			cleanup(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: secretKey.Name, Namespace: DEFAULT}})
		})
		r := &UserReconciler{Client: k8sClient, Scheme: k8sClient.Scheme()}

		pw, err := r.password(ctx, u)
		Expect(err).NotTo(HaveOccurred())
		Expect(pw).NotTo(BeEmpty())
		secret := &corev1.Secret{}
		Expect(k8sClient.Get(ctx, secretKey, secret)).To(Succeed())
		Expect(string(secret.Data["password"])).To(Equal(pw))

		again, err := r.password(ctx, u)
		Expect(err).NotTo(HaveOccurred())
		Expect(again).To(Equal(pw), "the generated password is reused")
	})
})
