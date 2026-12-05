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
	"testing"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/events"

	hyperv1 "hyperspike.io/forge-operator/api/v1"
)

func TestImageVersion(t *testing.T) {
	for img, want := range map[string]*forgeVersion{
		"gitea/gitea:1.27.3":                           {1, 27, 3},
		"gitea/gitea:1.27":                             {1, 27, 0},
		"gitea/gitea:1.24.0-rootless":                  {1, 24, 0},
		"localhost:5000/gitea:v1.22.1@sha256:abc":      {1, 22, 1},
		"codeberg.org/forgejo/forgejo:17":              {17, 0, 0},
		"codeberg.org/forgejo/forgejo:10.0.3-rootless": {10, 0, 3},
		"gitea/gitea:1.28.0-rc1":                       {1, 28, 0},
		"gitea/gitea:latest":                           nil,
		"gitea/gitea:nightly":                          nil,
		"gitea/gitea":                                  nil,
		"localhost:5000/gitea":                         nil,
		"gitea/gitea@sha256:abc":                       nil,
	} {
		got, ok := imageVersion(img)
		switch {
		case want == nil && ok:
			t.Errorf("imageVersion(%q) = %s, want no version", img, got)
		case want != nil && (!ok || got != *want):
			t.Errorf("imageVersion(%q) = %s, %t, want %s", img, got, ok, want)
		}
	}
}

func TestMarkForgeVersion(t *testing.T) {
	rec := events.NewFakeRecorder(10)
	r := &ForgeReconciler{Recorder: rec}
	// Each case starts from the condition the one before left, as on
	// successive reconciles of one Gitea whose image changes.
	var prev []metav1.Condition
	for _, tc := range []struct {
		image  string
		status metav1.ConditionStatus
		events int
	}{
		{"gitea/gitea:1.27.3", metav1.ConditionTrue, 0},
		{"gitea/gitea:1.20.0", metav1.ConditionTrue, 0},
		{"gitea/gitea:1.19.4", metav1.ConditionFalse, 1},
		// Still unsupported: no second warning.
		{"gitea/gitea:1.18.0", metav1.ConditionFalse, 0},
		{"codeberg.org/forgejo/forgejo:10.0.0", metav1.ConditionFalse, 0},
		{"codeberg.org/forgejo/forgejo:11.0.0", metav1.ConditionTrue, 0},
		{"gitea/gitea:latest", metav1.ConditionUnknown, 0},
		{"codeberg.org/forgejo/forgejo:9.0.0", metav1.ConditionFalse, 1},
	} {
		gitea := &hyperv1.Forge{Spec: hyperv1.ForgeSpec{Image: tc.image}}
		if c := meta.FindStatusCondition(prev, conditionForgeVersionSupported); c != nil {
			gitea.Status.Conditions = []metav1.Condition{*c}
		}
		r.markForgeVersion(gitea)
		c := meta.FindStatusCondition(gitea.Status.Conditions, conditionForgeVersionSupported)
		if c == nil || c.Status != tc.status {
			t.Errorf("%s: condition %v, want %s", tc.image, c, tc.status)
		}
		if got := len(rec.Events); got != tc.events {
			t.Errorf("%s: %d warnings, want %d", tc.image, got, tc.events)
		}
		for len(rec.Events) > 0 {
			<-rec.Events
		}
		prev = gitea.Status.Conditions
	}
}
