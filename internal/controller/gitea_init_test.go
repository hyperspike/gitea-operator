/*
Copyright 2024.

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
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// fakeGiteaCLI is a gitea CLI stand-in: it lists ADMINS as admin users and
// appends each other invocation's arguments, one per line, to CALLS.
const fakeGiteaCLI = `#!/usr/bin/env bash
if [ "$1 $2 $3" = "admin user list" ]; then
	echo "ID   Username     Email                IsActive IsAdmin"
	for u in $ADMINS; do echo "1    $u   gitea@local.domain   true     true"; done
	exit 0
fi
printf '%s\n' "$@" >> "$CALLS"
echo "--" >> "$CALLS"
`

var _ = Describe("configure-gitea script", func() {
	// run executes the script with admins already in Gitea and returns the
	// gitea invocations it made, each as its argument list.
	run := func(admins string) [][]string {
		if _, err := exec.LookPath("bash"); err != nil {
			Skip("bash is not available")
		}
		dir := GinkgoT().TempDir()
		Expect(os.WriteFile(filepath.Join(dir, "gitea"), []byte(fakeGiteaCLI), 0o700)).To(Succeed())
		script := filepath.Join(dir, "configure_gitea.sh")
		Expect(os.WriteFile(script, []byte(configureGiteaScript), 0o600)).To(Succeed())
		calls := filepath.Join(dir, "calls")

		cmd := exec.Command("bash", script)
		cmd.Env = append(os.Environ(),
			"PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"),
			"CALLS="+calls,
			"ADMINS="+admins,
			"GITEA_ADMIN_USERNAME=gitea",
			"GITEA_ADMIN_PASSWORD=p@ss word",
		)
		out, err := cmd.CombinedOutput()
		Expect(err).NotTo(HaveOccurred(), string(out))

		b, err := os.ReadFile(calls)
		Expect(err).NotTo(HaveOccurred())
		blocks := strings.Split(strings.TrimSuffix(string(b), "--\n"), "--\n")
		invocations := make([][]string, 0, len(blocks))
		for _, block := range blocks {
			invocations = append(invocations, strings.Split(strings.TrimSuffix(block, "\n"), "\n"))
		}
		return invocations
	}

	It("creates a missing admin with the Secret's password", func() {
		want := append(strings.Fields("admin user create --admin --username gitea --password"),
			"p@ss word", "--email", "gitea@local.domain", "--must-change-password=false")
		Expect(run("")).To(ContainElement(want))
	})

	It("resets an existing admin's password to exactly the Secret's", func() {
		want := append(strings.Fields("admin user change-password --username gitea --password"),
			"p@ss word", "--must-change-password=false")
		Expect(run("gitea")).To(ContainElement(want))
	})
})
