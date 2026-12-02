//go:build integration

/*
Copyright 2026.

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

package integration

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	. "github.com/onsi/gomega"

	g "code.gitea.io/sdk/gitea"
	"github.com/testcontainers/testcontainers-go"
	tcexec "github.com/testcontainers/testcontainers-go/exec"
	"github.com/testcontainers/testcontainers-go/wait"
)

// The forge images default to the ones the operator deploys: the Gitea CRD's
// default image and the Forgejo image in gitea.yaml. GITEA_IMAGE and
// FORGEJO_IMAGE override them.
// iniTrue is true in the forge's app.ini, set through GITEA__ variables.
const iniTrue = "true"

const (
	defaultGiteaImage   = "gitea/gitea:1.27.3"
	defaultForgejoImage = "codeberg.org/forgejo/forgejo:17.0.2"

	forgeAdmin    = "operator"
	forgeAdminPW  = "integration-Passw0rd"
	forgeHTTPPort = "3000/tcp"
)

type forgeKind struct {
	name     string
	image    string
	binary   string
	imageEnv string
}

var forgeKinds = []forgeKind{
	{name: "gitea", image: defaultGiteaImage, binary: "gitea", imageEnv: "GITEA_IMAGE"},
	{name: "forgejo", image: defaultForgejoImage, binary: "forgejo", imageEnv: "FORGEJO_IMAGE"},
}

// forge is a running Gitea or Forgejo container with an admin account and an
// API token for it.
type forge struct {
	kind      forgeKind
	container testcontainers.Container
	URL       string
	Token     string
}

// startForge runs a forge with a SQLite database and the installer locked,
// then creates the admin account and token the operator would otherwise get
// from anvil and the <gitea>-admin Secret.
func startForge(ctx context.Context, kind forgeKind) (*forge, error) {
	image := envOr(kind.imageEnv, kind.image)
	ctr, err := testcontainers.Run(ctx, image,
		testcontainers.WithExposedPorts(forgeHTTPPort),
		testcontainers.WithEnv(map[string]string{
			// Forgejo reads GITEA__ variables as well as FORGEJO__ ones.
			"GITEA__security__INSTALL_LOCK":        iniTrue,
			"GITEA__database__DB_TYPE":             "sqlite3",
			"GITEA__server__OFFLINE_MODE":          iniTrue,
			"GITEA__service__DISABLE_REGISTRATION": iniTrue,
			"GITEA__log__LEVEL":                    "Warn",
			// MigrateRepo specs migrate from the forge itself, over plain
			// HTTP at localhost. Both forges refuse local network sources by
			// default, as they would an in-cluster one, and Forgejo refuses
			// unencrypted ones.
			"GITEA__migrations__ALLOW_LOCALNETWORKS": iniTrue,
			"GITEA__migrations__ALLOW_UNENCRYPTED":   iniTrue,
		}),
		testcontainers.WithWaitStrategyAndDeadline(3*time.Minute,
			wait.ForHTTP("/api/healthz").WithPort(forgeHTTPPort).WithStatusCodeMatcher(func(s int) bool { return s == 200 }),
		),
	)
	if err != nil {
		if ctr != nil {
			_ = ctr.Terminate(ctx)
		}
		return nil, fmt.Errorf("starting %s: %w", image, err)
	}
	f := &forge{kind: kind, container: ctr}

	endpoint, err := ctr.PortEndpoint(ctx, forgeHTTPPort, "http")
	if err != nil {
		return f, err
	}
	f.URL = endpoint

	if _, err := f.admin(ctx, "user", "create", "--admin",
		"--username", forgeAdmin, "--password", forgeAdminPW,
		"--email", forgeAdmin+"@example.com", "--must-change-password=false"); err != nil {
		return f, err
	}
	token, err := f.admin(ctx, "user", "generate-access-token",
		"--username", forgeAdmin, "--token-name", "integration", "--scopes", "all", "--raw")
	if err != nil {
		return f, err
	}
	f.Token = lastLine(token)
	return f, nil
}

// admin runs the forge's `admin` subcommand as the git user, which owns the
// configuration and database.
func (f *forge) admin(ctx context.Context, args ...string) (string, error) {
	cmd := append([]string{f.kind.binary, "admin"}, args...)
	code, out, err := f.container.Exec(ctx, cmd, tcexec.Multiplexed(), tcexec.WithUser("git"))
	if err != nil {
		return "", fmt.Errorf("%s: %w", strings.Join(cmd[:3], " "), err)
	}
	b, _ := io.ReadAll(out)
	if code != 0 {
		return "", fmt.Errorf("%s exited %d: %s", strings.Join(cmd[:3], " "), code, b)
	}
	return string(b), nil
}

// runScript runs script with bash in the forge container as the git user,
// with env added to the container's environment, and returns its output.
func (f *forge) runScript(ctx context.Context, script string, env ...string) (string, error) {
	const path = "/tmp/run.sh"
	if err := f.container.CopyToContainer(ctx, []byte(script), path, 0o755); err != nil {
		return "", err
	}
	code, out, err := f.container.Exec(ctx, []string{"bash", path},
		tcexec.Multiplexed(), tcexec.WithUser("git"), tcexec.WithEnv(env))
	if err != nil {
		return "", err
	}
	b, _ := io.ReadAll(out)
	if code != 0 {
		return string(b), fmt.Errorf("script exited %d", code)
	}
	return string(b), nil
}

func (f *forge) terminate(ctx context.Context) {
	if f != nil && f.container != nil {
		_ = f.container.Terminate(ctx)
	}
}

// api returns a Gitea SDK client authenticated as the admin, for asserting
// on what the controllers did.
func (f *forge) api() *g.Client {
	c, err := g.NewClient(f.URL, g.SetToken(f.Token))
	Expect(err).NotTo(HaveOccurred())
	return c
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}
