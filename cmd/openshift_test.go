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

package main

import (
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

type fakeGroups []string

func (f fakeGroups) ServerGroups() (*metav1.APIGroupList, error) {
	list := &metav1.APIGroupList{}
	for _, g := range f {
		list.Groups = append(list.Groups, metav1.APIGroup{Name: g})
	}
	return list, nil
}

func TestServesGroup(t *testing.T) {
	for _, tc := range []struct {
		groups []string
		want   bool
	}{
		{[]string{"apps", "security.openshift.io"}, true},
		{[]string{"apps", "networking.k8s.io"}, false},
	} {
		got, err := servesGroup(fakeGroups(tc.groups), openShiftSecurityGroup)
		if err != nil || got != tc.want {
			t.Errorf("servesGroup(%v) = %v, %v; want %v", tc.groups, got, err, tc.want)
		}
	}
}
