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
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	hyperspikeiov1 "hyperspike.io/forge-operator/api/v1"
)

const (
	DEFAULT = "default"
)

var _ = Describe("Auth Controller", func() {
	ctx := context.Background()
	key := types.NamespacedName{Name: "auth-test", Namespace: DEFAULT}

	secretRef := func(key string) corev1.SecretKeySelector {
		return corev1.SecretKeySelector{
			LocalObjectReference: corev1.LocalObjectReference{Name: "oidc"},
			Key:                  key,
		}
	}

	AfterEach(func() {
		cleanup(ctx, &hyperspikeiov1.Auth{ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace}})
	})

	It("rejects an Auth without scopes", func() {
		auth := &hyperspikeiov1.Auth{
			ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace},
			Spec: hyperspikeiov1.AuthSpec{
				Provider:     "openidConnect",
				ClientID:     secretRef("id"),
				ClientSecret: secretRef("secret"),
				Instance:     hyperspikeiov1.InstanceType{Name: "git"},
			},
		}
		Expect(k8sClient.Create(ctx, auth)).NotTo(Succeed())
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
				Instance:         hyperspikeiov1.InstanceType{Name: "git"},
			},
		}
		Expect(k8sClient.Create(ctx, auth)).To(Succeed())

		r := &AuthReconciler{Client: k8sClient, Scheme: k8sClient.Scheme()}
		_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: key})
		Expect(err).NotTo(HaveOccurred())
	})
})
