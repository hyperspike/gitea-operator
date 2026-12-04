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

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	hyperspikeiov1 "hyperspike.io/forge-operator/api/v1"
)

var _ = Describe("Gitea names", func() {
	ctx := context.Background()

	It("resolves a repo owner to its Org's Gitea name", func() {
		o := &hyperspikeiov1.Org{
			ObjectMeta: metav1.ObjectMeta{Name: "names-itz", Namespace: DEFAULT},
			Spec:       hyperspikeiov1.OrgSpec{Name: "ITZ", Instance: hyperspikeiov1.InstanceType{Name: "names-gitea"}},
		}
		Expect(k8sClient.Create(ctx, o)).To(Succeed())
		DeferCleanup(func() { cleanup(ctx, o) })

		owner, h, err := resolveRepoOwner(ctx, k8sClient, nil, &hyperspikeiov1.OrgRef{Name: o.Name}, DEFAULT)
		Expect(err).NotTo(HaveOccurred())
		Expect(h).To(BeNil()) // not provisioned yet
		Expect(owner.name).To(Equal("ITZ"))
	})

	DescribeTable("the Gitea name can't change",
		func(obj client.Object, set func(client.Object, string), from, to string, allowed bool) {
			set(obj, from)
			Expect(k8sClient.Create(ctx, obj)).To(Succeed())
			DeferCleanup(func() { cleanup(ctx, obj) })

			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(obj), obj)).To(Succeed())
			set(obj, to)
			err := k8sClient.Update(ctx, obj)
			if allowed {
				Expect(err).NotTo(HaveOccurred())
			} else {
				Expect(apierrors.IsInvalid(err)).To(BeTrue(), "%v", err)
				Expect(err.Error()).To(ContainSubstring("is immutable"))
			}
		},
		Entry("Repo spec.name changes", repoNamed("names-repo-a"), setRepoName, "docs", "wiki", false),
		Entry("Repo spec.name is set to something else", repoNamed("names-repo-b"), setRepoName, "", "docs", false),
		Entry("Repo spec.name is set to metadata.name", repoNamed("names-repo-c"), setRepoName, "", "names-repo-c", true),
		Entry("Repo spec.name is cleared back to metadata.name", repoNamed("names-repo-d"), setRepoName, "names-repo-d", "", true),
		Entry("Org spec.name changes", orgNamed("names-org-a"), setOrgName, "ITZ", "ACME", false),
		Entry("Org spec.name is set to metadata.name", orgNamed("names-org-b"), setOrgName, "", "names-org-b", true),
	)
})

func repoNamed(name string) *hyperspikeiov1.Repo {
	return &hyperspikeiov1.Repo{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: DEFAULT},
		Spec:       hyperspikeiov1.RepoSpec{User: &hyperspikeiov1.UserRef{Name: "nobody"}},
	}
}

func orgNamed(name string) *hyperspikeiov1.Org {
	return &hyperspikeiov1.Org{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: DEFAULT},
		Spec:       hyperspikeiov1.OrgSpec{Instance: hyperspikeiov1.InstanceType{Name: "nowhere"}},
	}
}

func setRepoName(o client.Object, name string) { o.(*hyperspikeiov1.Repo).Spec.Name = name }
func setOrgName(o client.Object, name string)  { o.(*hyperspikeiov1.Org).Spec.Name = name }
