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

package backend

import "testing"

func TestGroupTeamMap(t *testing.T) {
	m := map[string]map[string][]string{"platform-eng": {"hyperspike": {"platform", "ops"}}}

	enc, err := EncodeGroupTeamMap(m)
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"platform-eng":{"hyperspike":["platform","ops"]}}`; enc != want {
		t.Errorf("EncodeGroupTeamMap = %s, want %s", enc, want)
	}
	if enc, _ := EncodeGroupTeamMap(nil); enc != "" {
		t.Errorf("EncodeGroupTeamMap(nil) = %q, want empty", enc)
	}

	for _, tc := range []struct {
		stored string
		m      map[string]map[string][]string
		want   bool
	}{
		{enc, m, true},
		{"{\n  \"platform-eng\": {\"hyperspike\": [\"platform\", \"ops\"]}\n}", m, true}, // formatted in the web UI
		{"", nil, true},
		{"{}", nil, true},
		{"", m, false},
		{`{"platform-eng":{"hyperspike":["platform"]}}`, m, false},
		{"not json", m, false},
	} {
		if got := GroupTeamMapEqual(tc.stored, tc.m); got != tc.want {
			t.Errorf("GroupTeamMapEqual(%q, %v) = %v, want %v", tc.stored, tc.m, got, tc.want)
		}
	}
}
