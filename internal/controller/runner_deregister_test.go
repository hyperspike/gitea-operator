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
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	hyperspikeiov1 "hyperspike.io/forge-operator/api/v1"
	hclient "hyperspike.io/forge-operator/internal/client"
)

// testTarget is a runner target with the operator's own token Secret and
// no extra CA.
func testTarget(url string) runnerTarget {
	return runnerTarget{url: url, token: corev1.SecretKeySelector{
		LocalObjectReference: corev1.LocalObjectReference{Name: "runner"}, Key: runnerTokenKey}}
}

var _ = Describe("Runner registrations", func() {
	const list = "GET /api/v1/orgs/acme/actions/runners"
	runner := &hyperspikeiov1.Runner{ObjectMeta: metav1.ObjectMeta{Name: "ci", Namespace: "build"}}
	org := runnerScope{org: "acme"}
	instance := runnerScope{}
	registered := func(runners ...*g.ActionRunner) fakeResponse {
		return fakeResponse{http.StatusOK, g.ActionRunnersResponse{Runners: runners, TotalCount: int64(len(runners))}}
	}

	It("matches only this Runner's pods", func() {
		for _, name := range []string{"ci-2", "ci-2.build"} {
			n, ok := runnerOrdinal(runner, org, name)
			Expect(ok).To(BeTrue(), name)
			Expect(n).To(Equal(2))
		}
		for _, other := range []string{"ci", "ci-x", "ci-1-0", "cicd-0", "laptop", "ci-0.other", "ci-0.build.x"} {
			_, ok := runnerOrdinal(runner, org, other)
			Expect(ok).To(BeFalse(), other)
		}
	})

	It("only claims namespaced names instance-wide", func() {
		n, ok := runnerOrdinal(runner, instance, "ci-3.build")
		Expect(ok).To(BeTrue())
		Expect(n).To(Equal(3))
		_, ok = runnerOrdinal(runner, instance, "ci-3")
		Expect(ok).To(BeFalse())
	})

	It("removes every registration of a deleted Runner", func() {
		f := newFakeGitea(map[string]fakeResponse{
			list: registered(
				&g.ActionRunner{ID: 1, Name: "ci-0", Status: "idle"},
				&g.ActionRunner{ID: 2, Name: "ci-1.build", Status: offlineStatus},
				&g.ActionRunner{ID: 3, Name: "laptop", Status: offlineStatus},
			),
			"DELETE /api/v1/orgs/acme/actions/runners/1": {http.StatusNoContent, nil},
			"DELETE /api/v1/orgs/acme/actions/runners/2": {http.StatusNoContent, nil},
		})
		defer f.Close()

		n, err := pruneRunners(&hclient.Client{Client: f.client()}, org, runner, 0, false)
		Expect(err).NotTo(HaveOccurred())
		Expect(n).To(Equal(2))
		Expect(f.writes()).To(HaveLen(2))
	})

	It("removes an instance-wide Runner's registrations through the admin API", func() {
		f := newFakeGitea(map[string]fakeResponse{
			"GET /api/v1/admin/actions/runners": registered(
				&g.ActionRunner{ID: 4, Name: "ci-0.build", Status: offlineStatus},
				&g.ActionRunner{ID: 5, Name: "ci-0", Status: offlineStatus},
				&g.ActionRunner{ID: 6, Name: "ci-0.other", Status: offlineStatus},
			),
			"DELETE /api/v1/admin/actions/runners/4": {http.StatusNoContent, nil},
		})
		defer f.Close()

		n, err := pruneRunners(&hclient.Client{Client: f.client()}, instance, runner, 0, false)
		Expect(err).NotTo(HaveOccurred())
		Expect(n).To(Equal(1))
		w := f.writes()
		Expect(w).To(HaveLen(1))
		Expect(w[0].route).To(Equal("DELETE /api/v1/admin/actions/runners/4"))
	})

	It("removes offline replicas scaled away, and leaves the rest", func() {
		f := newFakeGitea(map[string]fakeResponse{
			list: registered(
				&g.ActionRunner{ID: 1, Name: "ci-0", Status: offlineStatus},
				&g.ActionRunner{ID: 2, Name: "ci-1", Status: offlineStatus},
				&g.ActionRunner{ID: 3, Name: "ci-2", Status: "active"},
			),
			"DELETE /api/v1/orgs/acme/actions/runners/2": {http.StatusNoContent, nil},
		})
		defer f.Close()

		n, err := pruneRunners(&hclient.Client{Client: f.client()}, org, runner, 1, true)
		Expect(err).NotTo(HaveOccurred())
		Expect(n).To(Equal(1))
		w := f.writes()
		Expect(w).To(HaveLen(1))
		Expect(w[0].route).To(Equal("DELETE /api/v1/orgs/acme/actions/runners/2"))
	})

	It("reports a forge without the API", func() {
		f := newFakeGitea(map[string]fakeResponse{list: {http.StatusNotFound, nil}})
		defer f.Close()

		_, err := pruneRunners(&hclient.Client{Client: f.client()}, org, runner, 0, false)
		Expect(err).To(MatchError(errRunnerAPIUnsupported))
	})

	It("names registrations after the pod and its namespace", func() {
		env := runnerStatefulSet(runner, testTarget("http://git")).Spec.Template.Spec.Containers[0].Env
		Expect(env).To(ContainElement(corev1.EnvVar{Name: "GITEA_RUNNER_NAME", Value: "$(POD_NAME).build"}))
	})
})
