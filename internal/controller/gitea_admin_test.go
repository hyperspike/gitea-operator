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
	"net/http/httptest"
	"testing"
)

func TestAdminID(t *testing.T) {
	for _, tc := range []struct {
		name    string
		status  int
		body    string
		want    int64
		wantErr bool
	}{
		{name: "the admin's ID", status: http.StatusOK, body: `{"id":3,"login":"gitea","is_admin":true}`, want: 3},
		{name: "wrong password", status: http.StatusUnauthorized, body: `{"message":"user's password is invalid"}`, wantErr: true},
		{name: "no ID", status: http.StatusOK, body: `{"login":"gitea"}`, wantErr: true},
		{name: "not JSON", status: http.StatusOK, body: `<html>`, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/api/v1/user" {
					t.Errorf("request %s %s, want GET /api/v1/user", r.Method, r.URL.Path)
				}
				if u, p, ok := r.BasicAuth(); !ok || u != Gitea || p != "s3cret" {
					t.Errorf("basic auth %q:%q, want the Secret's username and password", u, p)
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			got, err := adminID(t.Context(), srv.Client(), srv.URL, Gitea, "s3cret")
			if (err != nil) != tc.wantErr || got != tc.want {
				t.Errorf("adminID = %d, %v; want %d, error %t", got, err, tc.want, tc.wantErr)
			}
		})
	}
}
