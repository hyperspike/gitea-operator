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

package controller

import (
	"context"
	"net/http"

	g "code.gitea.io/sdk/gitea"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	hyperspikeiov1 "hyperspike.io/gitea-operator/api/v1"
	hclient "hyperspike.io/gitea-operator/internal/client"
)

var _ = Describe("User activation", func() {
	ctx := context.Background()
	const (
		name      = "activate-test"
		getUser   = "GET /api/v1/users/" + name
		listKeys  = "GET /api/v1/users/" + name + "/keys"
		editUser  = "PATCH /api/v1/admin/users/" + name
		createUsr = "POST /api/v1/admin/users"
	)
	email := name + "@example.com"

	userSpec := func() *hyperspikeiov1.User {
		return &hyperspikeiov1.User{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: DEFAULT},
			Spec: hyperspikeiov1.UserSpec{
				Email:    email,
				Password: corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: name}, Key: PASSWORD},
				Instance: hyperspikeiov1.InstanceType{Name: "activation-forge"},
			},
		}
	}
	reconcilerFor := func(f *fakeGitea) *userSync {
		return &userSync{UserReconciler: &UserReconciler{Client: k8sClient, Scheme: k8sClient.Scheme()}, h: &hclient.Client{Client: f.client()}}
	}

	It("activates an existing inactive user", func() {
		f := newFakeGitea(map[string]fakeResponse{
			getUser:  {http.StatusOK, g.User{UserName: name, Email: email, IsActive: false}},
			listKeys: {http.StatusOK, []*g.PublicKey{}},
			editUser: {http.StatusOK, g.User{UserName: name, Email: email, IsActive: true}},
		})
		defer f.Close()

		Expect(reconcilerFor(f).upsertUser(ctx, userSpec())).To(Succeed())
		w := f.writes()
		Expect(w).To(HaveLen(1))
		Expect(w[0].route).To(Equal(editUser))
		Expect(w[0].body).To(HaveKeyWithValue("active", true))
	})

	It("leaves an active user alone", func() {
		f := newFakeGitea(map[string]fakeResponse{
			getUser:  {http.StatusOK, g.User{UserName: name, Email: email, IsActive: true}},
			listKeys: {http.StatusOK, []*g.PublicKey{}},
		})
		defer f.Close()

		Expect(reconcilerFor(f).upsertUser(ctx, userSpec())).To(Succeed())
		Expect(f.writes()).To(BeEmpty())
	})

	It("activates a user the forge created inactive", func() {
		secret := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: DEFAULT},
			Data:       map[string][]byte{PASSWORD: []byte("s3cret-passw0rd")},
		}
		Expect(k8sClient.Create(ctx, secret)).To(Succeed())
		u := userSpec()
		Expect(k8sClient.Create(ctx, u)).To(Succeed())
		DeferCleanup(func() {
			cleanup(ctx, u)
			cleanup(ctx, secret)
		})

		f := newFakeGitea(map[string]fakeResponse{
			getUser:   {http.StatusNotFound, nil},
			createUsr: {http.StatusCreated, g.User{UserName: name, Email: email, IsActive: false}},
			editUser:  {http.StatusOK, g.User{UserName: name, Email: email, IsActive: true}},
			listKeys:  {http.StatusOK, []*g.PublicKey{}},
		})
		defer f.Close()

		Expect(reconcilerFor(f).upsertUser(ctx, u)).To(Succeed())
		writes := f.writes()
		routes := make([]string, 0, len(writes))
		for _, w := range writes {
			routes = append(routes, w.route)
		}
		Expect(routes).To(Equal([]string{createUsr, editUser}))
		Expect(writes[1].body).To(HaveKeyWithValue("active", true))
	})
})
