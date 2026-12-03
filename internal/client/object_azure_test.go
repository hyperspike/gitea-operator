package client

import (
	"regexp"
	"testing"
)

func TestAzureAccountName(t *testing.T) {
	// Storage account names: 3 to 24 lowercase letters and digits.
	valid := regexp.MustCompile(`^[a-z0-9]{3,24}$`)
	a := AzureAccountName("gitea-operator-git-default-git.example.com")
	b := AzureAccountName("gitea-operator-git-other-git.example.com")
	if !valid.MatchString(a) || !valid.MatchString(b) {
		t.Fatalf("invalid account names %q, %q", a, b)
	}
	if a == b {
		t.Fatalf("different buckets share account %q", a)
	}
	if a != AzureAccountName("gitea-operator-git-default-git.example.com") {
		t.Fatal("account name isn't stable")
	}
}

func TestParseKeyID(t *testing.T) {
	for _, tc := range []struct {
		id   string
		want azureKey
		bad  bool
	}{
		{id: "https://v.vault.azure.net/keys/k", want: azureKey{vault: "https://v.vault.azure.net/", name: "k"}},
		{id: "https://v.vault.azure.net/keys/k/", want: azureKey{vault: "https://v.vault.azure.net/", name: "k"}},
		{
			id:   "https://v.vault.usgovcloudapi.net/keys/k/0123abcd",
			want: azureKey{vault: "https://v.vault.usgovcloudapi.net/", name: "k", version: "0123abcd"},
		},
		{id: "http://v.vault.azure.net/keys/k", bad: true},
		{id: "https://v.vault.azure.net/secrets/k", bad: true},
		{id: "https://v.vault.azure.net/keys/", bad: true},
		{id: "https://v.vault.azure.net/keys/k/v/x", bad: true},
		{id: "projects/p/locations/l/keyRings/r/cryptoKeys/k", bad: true},
	} {
		got, err := parseKeyID(tc.id)
		if tc.bad {
			if err == nil {
				t.Errorf("parseKeyID(%q) = %+v, want an error", tc.id, got)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("parseKeyID(%q) = %+v, %v; want %+v", tc.id, got, err, tc.want)
		}
	}
}
