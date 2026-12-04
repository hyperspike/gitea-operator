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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	hyperspikeiov1 "hyperspike.io/forge-operator/api/v1"
)

const (
	DEFAULT = "default"

	authProvider   = "github"
	authSecretName = "oidc"
)

var _ = Describe("Auth Controller", func() {
	ctx := context.Background()
	key := types.NamespacedName{Name: "auth-test", Namespace: DEFAULT}
	gitInstance := hyperspikeiov1.InstanceType{Name: "git"}

	secretRef := func(key string) corev1.SecretKeySelector {
		return corev1.SecretKeySelector{
			LocalObjectReference: corev1.LocalObjectReference{Name: authSecretName},
			Key:                  key,
		}
	}

	AfterEach(func() {
		cleanup(ctx, &hyperspikeiov1.Auth{ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace}})
	})

	It("rejects an OpenID Connect Auth without a discovery URL", func() {
		auth := &hyperspikeiov1.Auth{
			ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace},
			Spec: hyperspikeiov1.AuthSpec{
				Provider:     "openidConnect",
				ClientID:     secretRef("id"),
				ClientSecret: secretRef("secret"),
				Instance:     gitInstance,
			},
		}
		err := k8sClient.Create(ctx, auth)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("needs autoDiscoveryURL"))
	})

	It("rejects a required claim value without its name", func() {
		auth := &hyperspikeiov1.Auth{
			ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace},
			Spec: hyperspikeiov1.AuthSpec{
				Provider:           authProvider,
				ClientID:           secretRef("id"),
				ClientSecret:       secretRef("secret"),
				RequiredClaimValue: "example.com",
				Instance:           gitInstance,
			},
		}
		err := k8sClient.Create(ctx, auth)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("requiredClaimValue needs requiredClaimName"))
	})

	It("rejects a required claim value with an empty name", func() {
		// The typed client drops empty strings, so send the field as given.
		auth := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "hyperspike.io/v1",
			"kind":       "Auth",
			"metadata":   map[string]any{"name": key.Name, "namespace": key.Namespace},
			"spec": map[string]any{
				"provider":           authProvider,
				"clientID":           map[string]any{"name": authSecretName, "key": "id"},
				"clientSecret":       map[string]any{"name": authSecretName, "key": "secret"},
				"requiredClaimName":  "",
				"requiredClaimValue": "example.com",
				"instance":           map[string]any{"name": "git"},
			},
		}}
		err := k8sClient.Create(ctx, auth)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("requiredClaimValue needs requiredClaimName"))
	})

	DescribeTable("rejects group settings without groupClaimName",
		func(set func(*hyperspikeiov1.AuthSpec)) {
			auth := &hyperspikeiov1.Auth{
				ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace},
				Spec: hyperspikeiov1.AuthSpec{
					Provider:     authProvider,
					ClientID:     secretRef("id"),
					ClientSecret: secretRef("secret"),
					Instance:     gitInstance,
				},
			}
			set(&auth.Spec)
			err := k8sClient.Create(ctx, auth)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("need groupClaimName"))
		},
		Entry("adminGroup", func(s *hyperspikeiov1.AuthSpec) { s.AdminGroup = "admins" }),
		Entry("restrictedGroup", func(s *hyperspikeiov1.AuthSpec) { s.RestrictedGroup = "contractors" }),
		Entry("groupTeamMap", func(s *hyperspikeiov1.AuthSpec) {
			s.GroupTeamMap = map[string]map[string][]string{"platform-eng": {"hyperspike": {"platform"}}}
		}),
	)

	It("accepts group settings with groupClaimName", func() {
		auth := &hyperspikeiov1.Auth{
			ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace},
			Spec: hyperspikeiov1.AuthSpec{
				Provider:       authProvider,
				ClientID:       secretRef("id"),
				ClientSecret:   secretRef("secret"),
				GroupClaimName: "groups",
				AdminGroup:     "admins",
				Instance:       gitInstance,
			},
		}
		Expect(k8sClient.Create(ctx, auth)).To(Succeed())
	})

	It("accepts an OAuth2 provider with only credentials and custom URLs", func() {
		auth := &hyperspikeiov1.Auth{
			ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace},
			Spec: hyperspikeiov1.AuthSpec{
				Provider:     authProvider,
				ClientID:     secretRef("id"),
				ClientSecret: secretRef("secret"),
				CustomURLs: &hyperspikeiov1.AuthCustomURLs{
					AuthURL:    "https://ghe.example/login/oauth/authorize",
					TokenURL:   "https://ghe.example/login/oauth/access_token",
					ProfileURL: "https://ghe.example/api/v3/user",
					EmailURL:   "https://ghe.example/api/v3/user/emails",
				},
				Instance: gitInstance,
			},
		}
		Expect(k8sClient.Create(ctx, auth)).To(Succeed())
	})

	It("reconciles a valid Auth", func() {
		auth := &hyperspikeiov1.Auth{
			ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace},
			Spec: hyperspikeiov1.AuthSpec{
				Provider:         "openidConnect",
				ClientID:         secretRef("id"),
				ClientSecret:     secretRef("secret"),
				AutoDiscoveryURL: "https://oidc.example.com/.well-known/openid-configuration",
				Scopes:           []string{"openid", "email"},
				GroupClaimName:   "groups",
				Instance:         gitInstance,
			},
		}
		Expect(k8sClient.Create(ctx, auth)).To(Succeed())

		r := &AuthReconciler{Client: k8sClient, Scheme: k8sClient.Scheme()}
		_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: key})
		Expect(err).NotTo(HaveOccurred())
	})
})
