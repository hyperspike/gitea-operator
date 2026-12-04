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
	"k8s.io/client-go/tools/events"
	"sigs.k8s.io/controller-runtime/pkg/event"

	hyperspikeiov1 "hyperspike.io/forge-operator/api/v1"
)

var _ = Describe("upsertSecret", func() {
	ctx := context.Background()
	const giteaName = "upsert-secret-test"
	key := types.NamespacedName{Name: giteaName + "-config", Namespace: DEFAULT}

	AfterEach(func() {
		cleanup(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: DEFAULT}})
		cleanup(ctx, &hyperspikeiov1.Gitea{ObjectMeta: metav1.ObjectMeta{Name: giteaName, Namespace: DEFAULT}})
	})

	It("keeps other tools' labels and annotations, and makes the data exact", func() {
		newGitea(ctx, giteaName)
		gitea := mustGetGitea(ctx, types.NamespacedName{Name: giteaName, Namespace: DEFAULT})
		r := &GiteaReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: events.NewFakeRecorder(10)}

		Expect(r.upsertSecret(ctx, gitea, key.Name, map[string]string{"a": "1", "b": "2"}, false)).To(Succeed())
		s := &corev1.Secret{}
		Expect(k8sClient.Get(ctx, key, s)).To(Succeed())
		s.Labels["backup.example.com/include"] = "yes"
		s.Annotations = map[string]string{"reflector.example.com/allowed": "yes"}
		Expect(k8sClient.Update(ctx, s)).To(Succeed())

		Expect(r.upsertSecret(ctx, gitea, key.Name, map[string]string{"a": "changed"}, false)).To(Succeed())
		Expect(k8sClient.Get(ctx, key, s)).To(Succeed())
		Expect(s.Data).To(Equal(map[string][]byte{"a": []byte("changed")}), "a key no longer rendered is removed")
		Expect(s.Labels).To(HaveKeyWithValue("backup.example.com/include", "yes"))
		Expect(s.Labels).To(HaveKeyWithValue("app.kubernetes.io/instance", giteaName))
		Expect(s.Annotations).To(HaveKeyWithValue("reflector.example.com/allowed", "yes"))
		Expect(metav1.IsControlledBy(s, gitea)).To(BeTrue())
	})

	It("leaves a once Secret's data alone", func() {
		newGitea(ctx, giteaName)
		gitea := mustGetGitea(ctx, types.NamespacedName{Name: giteaName, Namespace: DEFAULT})
		r := &GiteaReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: events.NewFakeRecorder(10)}

		Expect(r.upsertSecret(ctx, gitea, key.Name, map[string]string{PASSWORD: "first"}, true)).To(Succeed())
		Expect(r.upsertSecret(ctx, gitea, key.Name, map[string]string{PASSWORD: "second"}, true)).To(Succeed())
		s := &corev1.Secret{}
		Expect(k8sClient.Get(ctx, key, s)).To(Succeed())
		Expect(s.Data).To(HaveKeyWithValue(PASSWORD, []byte("first")))
	})
})

var _ = Describe("readinessChanged", func() {
	update := func(old, new *hyperspikeiov1.Gitea) bool {
		return readinessPredicate.Update(event.UpdateEvent{ObjectOld: old, ObjectNew: new})
	}

	It("passes a Gitea becoming ready and a spec change, and drops other status updates", func() {
		notReady := &hyperspikeiov1.Gitea{ObjectMeta: metav1.ObjectMeta{Generation: 1}}
		ready := notReady.DeepCopy()
		ready.Status.Ready = true
		Expect(update(notReady, ready)).To(BeTrue())

		respec := ready.DeepCopy()
		respec.Generation = 2
		Expect(update(ready, respec)).To(BeTrue())

		backedUp := ready.DeepCopy()
		backedUp.Status.Backup = &hyperspikeiov1.GiteaBackupStatus{LastSuccessfulBackup: "b"}
		Expect(update(ready, backedUp)).To(BeFalse())
	})
})
