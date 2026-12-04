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
	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"

	hyperspikeiov1 "hyperspike.io/forge-operator/api/v1"
)

var _ = Describe("config hash", func() {
	It("is stable and changes with any Secret's data", func() {
		base := configHash(map[string]string{"a": "1", "b": "2"}, map[string]string{"mailer": "PASSWD=old"})
		Expect(base).To(HaveLen(16))
		Expect(configHash(map[string]string{"b": "2", "a": "1"}, map[string]string{"mailer": "PASSWD=old"})).To(Equal(base))
		Expect(configHash(map[string]string{"a": "1", "b": "2"}, map[string]string{"mailer": "PASSWD=new"})).NotTo(Equal(base))
		// Moving a key between Secrets is a change.
		Expect(configHash(map[string]string{"a": "1"}, map[string]string{"b": "2", "mailer": "PASSWD=old"})).NotTo(Equal(base))
	})

	Describe("Gitea StatefulSet", func() {
		ctx := context.Background()
		const name = "config-hash-test"
		key := types.NamespacedName{Name: name, Namespace: DEFAULT}
		var (
			r     *GiteaReconciler
			gitea *hyperspikeiov1.Gitea
		)
		live := func() *appsv1.StatefulSet {
			sts := &appsv1.StatefulSet{}
			Expect(k8sClient.Get(ctx, key, sts)).To(Succeed())
			return sts
		}

		BeforeEach(func() {
			r = &GiteaReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: events.NewFakeRecorder(20)}
			newGitea(ctx, name)
			gitea = &hyperspikeiov1.Gitea{}
			Expect(k8sClient.Get(ctx, key, gitea)).To(Succeed())
		})
		AfterEach(func() {
			cleanup(ctx, &appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: DEFAULT}})
			cleanup(ctx, &hyperspikeiov1.Gitea{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: DEFAULT}})
		})

		It("rolls the pod template when the config changes, and only then", func() {
			Expect(r.upsertGiteaSts(ctx, gitea, "aaaa")).To(Succeed())
			sts := live()
			Expect(sts.Spec.Template.Annotations).To(HaveKeyWithValue(configHashKey, "aaaa"))

			Expect(r.upsertGiteaSts(ctx, gitea, "aaaa")).To(Succeed())
			Expect(live().ResourceVersion).To(Equal(sts.ResourceVersion))

			Expect(r.upsertGiteaSts(ctx, gitea, "bbbb")).To(Succeed())
			updated := live()
			Expect(updated.Spec.Template.Annotations).To(HaveKeyWithValue(configHashKey, "bbbb"))
			Expect(updated.Spec.Template.Annotations[templateHashKey]).NotTo(Equal(sts.Spec.Template.Annotations[templateHashKey]))
		})
	})
})
