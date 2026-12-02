/*
Copyright 2024 Dan Molik.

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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"hyperspike.io/gitea-operator/anvil/internal/backend"
	hyperv1 "hyperspike.io/gitea-operator/api/v1"
)

const (
	testNamespace  = "default"
	testAuthName   = "keycloak"
	testSecretName = "oidc"
)

// fakeBackend records the calls the reconciler makes.
type fakeBackend struct {
	created []backend.OAuth2Source
	deleted []int64
}

func (*fakeBackend) Name() string                                          { return "fake" }
func (*fakeBackend) InitDB(context.Context) error                          { return nil }
func (*fakeBackend) SetUserPassword(context.Context, string, string) error { return nil }
func (f *fakeBackend) CreateOAuth2Source(_ context.Context, src backend.OAuth2Source) error {
	f.created = append(f.created, src)
	return nil
}
func (f *fakeBackend) DeleteOAuth2Source(_ context.Context, id int64) error {
	f.deleted = append(f.deleted, id)
	return nil
}

var _ = Describe("Auth Controller", func() {
	Context("When reconciling a resource", func() {
		It("creates the OAuth2 source through the backend, then deletes it on removal", func() {
			ctx := context.Background()
			s := runtime.NewScheme()
			Expect(clientgoscheme.AddToScheme(s)).To(Succeed())
			Expect(hyperv1.AddToScheme(s)).To(Succeed())

			secret := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Name: testSecretName, Namespace: testNamespace},
				Data:       map[string][]byte{"id": []byte("client-id"), "secret": []byte("client-secret")},
			}
			auth := &hyperv1.Auth{
				ObjectMeta: metav1.ObjectMeta{Name: testAuthName, Namespace: testNamespace},
				Spec: hyperv1.AuthSpec{
					Provider: "openidConnect",
					ClientID: corev1.SecretKeySelector{
						LocalObjectReference: corev1.LocalObjectReference{Name: testSecretName}, Key: "id",
					},
					ClientSecret: corev1.SecretKeySelector{
						LocalObjectReference: corev1.LocalObjectReference{Name: testSecretName}, Key: "secret",
					},
					AutoDiscoveryURL: "https://idp.example/.well-known/openid-configuration",
					Scopes:           []string{"openid", "email"},
					GroupClaimName:   "groups",
				},
			}
			c := fake.NewClientBuilder().WithScheme(s).WithObjects(secret, auth).Build()
			fb := &fakeBackend{}
			r := &AuthReconciler{Client: c, Scheme: s, Backend: fb}
			req := ctrl.Request{NamespacedName: types.NamespacedName{Name: testAuthName, Namespace: testNamespace}}

			_, err := r.Reconcile(ctx, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(fb.created).To(Equal([]backend.OAuth2Source{{
				Name:             testAuthName,
				Provider:         "openidConnect",
				ClientID:         "client-id",
				ClientSecret:     "client-secret",
				Scopes:           []string{"openid", "email"},
				AutoDiscoveryURL: "https://idp.example/.well-known/openid-configuration",
				GroupClaimName:   "groups",
			}}))

			var got hyperv1.Auth
			Expect(c.Get(ctx, req.NamespacedName, &got)).To(Succeed())
			Expect(got.Finalizers).To(ContainElement(authFinalizer))

			// A second reconcile must not create the source again.
			_, err = r.Reconcile(ctx, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(fb.created).To(HaveLen(1))

			Expect(c.Delete(ctx, &got)).To(Succeed())
			_, err = r.Reconcile(ctx, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(fb.deleted).To(Equal([]int64{1}))
		})
	})
})
