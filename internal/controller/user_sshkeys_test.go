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
	"net/http"

	g "code.gitea.io/sdk/gitea"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	hyperspikeiov1 "hyperspike.io/gitea-operator/api/v1"
	hclient "hyperspike.io/gitea-operator/internal/client"
)

var _ = Describe("User SSH keys", func() {
	const (
		name     = "keys-test"
		listKeys = "GET /api/v1/users/" + name + "/keys"
		addKey   = "POST /api/v1/admin/users/" + name + "/keys"
		ours     = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOurs"
		theirs   = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAITheirs"
		dropped  = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIDropped"
	)
	user := func(keys ...string) *hyperspikeiov1.User {
		return &hyperspikeiov1.User{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: DEFAULT},
			Spec:       hyperspikeiov1.UserSpec{SSHkeys: keys},
		}
	}
	syncWith := func(f *fakeGitea) *userSync {
		return &userSync{UserReconciler: &UserReconciler{Client: k8sClient}, h: &hclient.Client{Client: f.client()}}
	}

	It("keeps keys the user added, even with no keys in the spec", func() {
		f := newFakeGitea(map[string]fakeResponse{
			listKeys: {http.StatusOK, []*g.PublicKey{{ID: 1, Key: theirs, Title: "laptop"}}},
		})
		defer f.Close()

		Expect(syncWith(f).reconcileSSHKeys(user())).To(Succeed())
		Expect(f.writes()).To(BeEmpty())
	})

	It("removes only the operator's keys the spec drops", func() {
		f := newFakeGitea(map[string]fakeResponse{
			listKeys: {http.StatusOK, []*g.PublicKey{
				{ID: 1, Key: theirs, Title: "laptop"},
				{ID: 2, Key: ours, Title: name + "-key"},
				{ID: 3, Key: dropped, Title: name + "-key"},
			}},
			"DELETE /api/v1/admin/users/" + name + "/keys/3": {http.StatusNoContent, nil},
		})
		defer f.Close()

		Expect(syncWith(f).reconcileSSHKeys(user(ours))).To(Succeed())
		w := f.writes()
		Expect(w).To(HaveLen(1))
		Expect(w[0].route).To(Equal("DELETE /api/v1/admin/users/" + name + "/keys/3"))
	})

	It("adds missing keys, matching existing ones without their comment", func() {
		f := newFakeGitea(map[string]fakeResponse{
			listKeys: {http.StatusOK, []*g.PublicKey{{ID: 2, Key: ours, Title: name + "-key"}}},
			addKey:   {http.StatusCreated, g.PublicKey{ID: 4, Key: dropped}},
		})
		defer f.Close()

		Expect(syncWith(f).reconcileSSHKeys(user(ours+" alice@laptop", dropped))).To(Succeed())
		w := f.writes()
		Expect(w).To(HaveLen(1))
		Expect(w[0].route).To(Equal(addKey))
		Expect(w[0].body).To(HaveKeyWithValue("key", dropped))
		Expect(w[0].body).To(HaveKeyWithValue("title", name+"-key"))
	})

	It("reports a key the forge refuses", func() {
		f := newFakeGitea(map[string]fakeResponse{
			listKeys: {http.StatusOK, []*g.PublicKey{}},
			addKey:   {http.StatusUnprocessableEntity, map[string]string{"message": "invalid key"}},
		})
		defer f.Close()

		Expect(syncWith(f).reconcileSSHKeys(user(ours))).To(MatchError(ContainSubstring("adding ssh key")))
	})
})
