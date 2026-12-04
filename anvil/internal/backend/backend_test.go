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

func TestProviderChanged(t *testing.T) {
	base := OAuth2Source{Provider: "openidConnect", ClientID: "id", ClientSecret: "s", AutoDiscoveryURL: "u", Scopes: []string{"openid"}}
	for name, tc := range map[string]struct {
		change func(*OAuth2Source)
		want   bool
	}{
		"nothing":       {func(*OAuth2Source) {}, false},
		"secret":        {func(s *OAuth2Source) { s.ClientSecret = "rotated" }, true},
		"client id":     {func(s *OAuth2Source) { s.ClientID = "other" }, true},
		"discovery URL": {func(s *OAuth2Source) { s.AutoDiscoveryURL = "v" }, true},
		"scopes":        {func(s *OAuth2Source) { s.Scopes = []string{"openid", "email"} }, true},
		"group claim":   {func(s *OAuth2Source) { s.GroupClaimName = "groups" }, false},
		"group map":     {func(s *OAuth2Source) { s.GroupTeamMap = map[string]map[string][]string{"g": {"o": {"t"}}} }, false},
		"custom URL":    {func(s *OAuth2Source) { s.CustomURLs.AuthURL = "https://ghe.example/login/oauth/authorize" }, true},
		"tenant":        {func(s *OAuth2Source) { s.CustomURLs.Tenant = "corp.example" }, true},
		"external ID":   {func(s *OAuth2Source) { s.ExternalIDClaim = "oid" }, true},
		"icon":          {func(s *OAuth2Source) { s.IconURL = "https://idp.example/icon.svg" }, false},
		"required":      {func(s *OAuth2Source) { s.RequiredClaimName = "hd" }, false},
		"admin group":   {func(s *OAuth2Source) { s.AdminGroup = "admins" }, false},
		"restricted":    {func(s *OAuth2Source) { s.RestrictedGroup = "contractors" }, false},
		"skip 2FA":      {func(s *OAuth2Source) { s.SkipLocalTwoFactor = true }, false},
		"ssh keys":      {func(s *OAuth2Source) { s.SSHPublicKeyClaim = "ssh_keys" }, false},
	} {
		want := base
		want.Scopes = append([]string(nil), base.Scopes...)
		tc.change(&want)
		if got := ProviderChanged(base, want); got != tc.want {
			t.Errorf("%s: ProviderChanged = %v, want %v", name, got, tc.want)
		}
	}
}

func TestAdminID(t *testing.T) {
	for _, tc := range []struct {
		env     string
		want    int64
		wantErr bool
	}{
		{env: "", want: 0},
		{env: "42", want: 42},
		{env: " 7\n", want: 7},
		{env: "0", wantErr: true},
		{env: "-3", wantErr: true},
		{env: "gitea", wantErr: true},
	} {
		t.Setenv(AdminIDEnv, tc.env)
		got, err := AdminID()
		if (err != nil) != tc.wantErr || got != tc.want {
			t.Errorf("AdminID with %q = %d, %v; want %d, error %t", tc.env, got, err, tc.want, tc.wantErr)
		}
	}
}
