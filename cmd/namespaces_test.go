package main

import (
	"reflect"
	"slices"
	"testing"
)

func TestCacheNamespaces(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want []string // nil means all namespaces
	}{
		{name: "empty watches all", in: "", want: nil},
		{name: "only separators watches all", in: " , ,", want: nil},
		{name: "single namespace adds cert-manager", in: "git", want: []string{"cert-manager", "git"}},
		{name: "trims and dedupes", in: " git, default ,git", want: []string{"cert-manager", "default", "git"}},
		{name: "cert-manager already listed", in: "cert-manager,git", want: []string{"cert-manager", "git"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := cacheNamespaces(tt.in)
			if tt.want == nil {
				if got != nil {
					t.Fatalf("expected nil (all namespaces), got %v", got)
				}
				return
			}
			keys := make([]string, 0, len(got))
			for k := range got {
				keys = append(keys, k)
			}
			slices.Sort(keys)
			if !reflect.DeepEqual(keys, tt.want) {
				t.Fatalf("got %v, want %v", keys, tt.want)
			}
		})
	}
}
