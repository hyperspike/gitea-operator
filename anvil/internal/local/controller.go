/*
Copyright 2024 Dan Molik.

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

package local

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"

	"hyperspike.io/forge-operator/anvil/internal/backend"
)

type Local struct {
	ctx     context.Context
	backend backend.Backend
}

// NewLocal returns a new Local
func New(ctx context.Context, b backend.Backend) *Local {
	if ctx == nil {
		ctx = context.TODO()
	}
	return &Local{ctx: ctx, backend: b}
}

func sanitizeInput(input string) string {
	// Replace newlines and carriage returns to prevent log injection
	sanitized := input
	sanitized = strings.ReplaceAll(sanitized, "\n", "")
	sanitized = strings.ReplaceAll(sanitized, "\r", "")
	return sanitized
}

// Reconcile reads that state of the cluster for a Local object and makes changes based on the state read
// and what is in the Local.Spec
func (l *Local) Start() error {
	for {
		if err := l.reconcileAdminPassword(); err != nil {
			slog.Error("unable to reconcile admin password", slog.String("error", err.Error()))
		}
		time.Sleep(7 * time.Second)
	}
}

// Ensure ADMIN PASSWORD is reconciled
func (l *Local) reconcileAdminPassword() error {
	username := os.Getenv("GITEA_ADMIN_USERNAME")
	if username == "" {
		return fmt.Errorf("GITEA_ADMIN_USERNAME is not set")
	}
	password, err := adminPassword()
	if err != nil {
		return err
	}
	if err := l.backend.InitDB(l.ctx); err != nil {
		return err
	}
	slog.Info("reconciling admin password", slog.String("username", sanitizeInput(username))) // #nosec G706 - sanitizeInput is used to prevent log injection

	if err := l.validateAdminPassword(username, password); err == nil {
		return nil
	}

	id, err := backend.AdminID()
	if err != nil {
		return err
	}
	if err := l.backend.ResetAdmin(l.ctx, backend.Admin{ID: id, Username: username, Password: password}); err != nil {
		return err
	}
	slog.Warn("reset the admin account to its Secret's password, as an active admin; change the Secret, not the forge",
		slog.String("username", sanitizeInput(username))) // #nosec G706 - sanitizeInput is used to prevent log injection
	return nil
}

// adminPassword reads the admin password from GITEA_ADMIN_PASSWORD_FILE, a
// mounted Secret the kubelet updates in place, so a change to the Secret
// applies without restarting the pod. GITEA_ADMIN_PASSWORD, read once when
// the container starts, is the fallback.
func adminPassword() (string, error) {
	if path := os.Getenv("GITEA_ADMIN_PASSWORD_FILE"); path != "" {
		b, err := os.ReadFile(path) // #nosec G304 G703 - the path is the operator's mount
		if err == nil && strings.TrimSpace(string(b)) != "" {
			return strings.TrimSpace(string(b)), nil
		}
		if err != nil && !os.IsNotExist(err) {
			return "", fmt.Errorf("reading %s: %w", path, err)
		}
	}
	if password := os.Getenv("GITEA_ADMIN_PASSWORD"); password != "" {
		return password, nil
	}
	return "", fmt.Errorf("GITEA_ADMIN_PASSWORD is not set")
}

func (l *Local) validateAdminPassword(username, password string) error {
	url := "http://localhost:3000"
	client := http.Client{}
	if os.Getenv("GITEA_TLS") != "" {
		url = "https://localhost:3000"
		client.Transport = &http.Transport{
			TLSClientConfig: &tls.Config{
				InsecureSkipVerify: true, // #nosec G402
				MinVersion:         tls.VersionTLS12,
			},
		}
	}
	req, err := http.NewRequest("GET", url+"/api/v1/user", nil)
	if err != nil {
		return fmt.Errorf("unable to create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	auth := base64.StdEncoding.EncodeToString([]byte(fmt.Sprintf("%s:%s", username, password)))
	req.Header.Set("Authorization", "Basic "+auth)

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("unable to create request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != 200 {
		return fmt.Errorf("unable to authenticate user: %s", resp.Status)
	}
	// Signing in isn't enough: an admin demoted in the web UI still signs
	// in, but the operator then can't manage the forge.
	var u struct {
		IsAdmin bool `json:"is_admin"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&u); err != nil {
		return fmt.Errorf("unable to read user: %w", err)
	}
	if !u.IsAdmin {
		return fmt.Errorf("user %s isn't an admin", username)
	}
	slog.Info("successfully authenticated user", slog.String("username", sanitizeInput(username))) // #nosec G706 - sanitizeInput is used to prevent log injection
	return nil
}
