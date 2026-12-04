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
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	hyperspikeiov1 "hyperspike.io/forge-operator/api/v1"
)

var _ = Describe("Org Controller", func() {
	ctx := context.Background()
	key := types.NamespacedName{Name: "org-test", Namespace: DEFAULT}
	const giteaName = "org-test-gitea"

	reconcileOrg := func() (reconcile.Result, error) {
		r := &OrgReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: events.NewFakeRecorder(10)}
		return r.Reconcile(ctx, reconcile.Request{NamespacedName: key})
	}
	getOrg := func() *hyperspikeiov1.Org {
		org := &hyperspikeiov1.Org{}
		Expect(k8sClient.Get(ctx, key, org)).To(Succeed())
		return org
	}

	AfterEach(func() {
		cleanup(ctx, &hyperspikeiov1.Org{ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: DEFAULT}})
		cleanup(ctx, &hyperspikeiov1.Forge{ObjectMeta: metav1.ObjectMeta{Name: giteaName, Namespace: DEFAULT}})
	})

	It("waits for a Gitea instance that does not exist, and says so in status", func() {
		newOrg(ctx, key.Name, "missing")
		res, err := reconcileOrg()
		expectWaiting(res, err, getOrg().Status.Conditions, reasonGiteaNotFound)
	})

	It("adds its finalizer and waits while the Gitea instance is not ready", func() {
		newGitea(ctx, giteaName)
		newOrg(ctx, key.Name, giteaName)
		res, err := reconcileOrg()

		org := getOrg()
		Expect(controllerutil.ContainsFinalizer(org, orgFinalizer)).To(BeTrue())
		expectWaiting(res, err, org.Status.Conditions, reasonGiteaNotReady)
		Expect(org.Status.Provisioned).To(BeFalse())
	})

	It("releases its finalizer on deletion once the Gitea instance is gone", func() {
		newOrg(ctx, key.Name, "missing")
		org := getOrg()
		controllerutil.AddFinalizer(org, orgFinalizer)
		Expect(k8sClient.Update(ctx, org)).To(Succeed())
		Expect(k8sClient.Delete(ctx, org)).To(Succeed())

		_, err := reconcileOrg()
		Expect(err).NotTo(HaveOccurred())
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, key, org))).To(BeTrue())
	})

	It("keeps its finalizer on deletion while the Gitea instance exists and the org was created in it", func() {
		newGitea(ctx, giteaName)
		newOrg(ctx, key.Name, giteaName)
		_, err := reconcileOrg()
		Expect(err).NotTo(HaveOccurred())
		markProvisioned(ctx, &hyperspikeiov1.Org{ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: DEFAULT}})
		Expect(k8sClient.Delete(ctx, getOrg())).To(Succeed())

		_, err = reconcileOrg()
		Expect(err).NotTo(HaveOccurred())
		Expect(controllerutil.ContainsFinalizer(getOrg(), orgFinalizer)).To(BeTrue())
	})
})
