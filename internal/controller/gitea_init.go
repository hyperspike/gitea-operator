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

// ConfigureGiteaScript returns the configure-gitea init container's script,
// for tests that run it against a real forge.
func ConfigureGiteaScript() string { return configureGiteaScript }

// configureGiteaScript runs in the configure-gitea init container. It
// migrates the database and creates the admin account from the <name>-admin
// Secret, or resets its password to the Secret's on every start.
const configureGiteaScript = `#!/usr/bin/env bash

set -euo pipefail

echo '==== BEGIN GITEA CONFIGURATION ===='

{ # try
	gitea migrate
} || { # catch
	echo "Gitea migrate might fail due to database connection...This init-container will try again in a few seconds"
	exit 1
}

function test_redis_connection() {
	local RETRY=0
	local MAX=30

	echo 'Wait for redis to become available...'
	until [ "${RETRY}" -ge "${MAX}" ]; do
		nc -vz -w2 gitea-redis-cluster-headless.default.svc.cluster.local 6379 && break
		RETRY=$[${RETRY}+1]
		echo "...not ready yet (${RETRY}/${MAX})"
	done

	if [ "${RETRY}" -ge "${MAX}" ]; then
		echo "Redis not reachable after '${MAX}' attempts!"
		exit 1
	fi
}

# test_redis_connection

function configure_admin_user() {
	local full_admin_list=$(gitea admin user list --admin)
	local actual_user_table=''

	# We might have distorted output due to warning logs, so we have to detect the actual user table by its headline and trim output above that line
	local regex="(.*)(ID[[:space:]]+Username[[:space:]]+Email[[:space:]]+IsActive.*)"
	if [[ "${full_admin_list}" =~ $regex ]]; then
		actual_user_table=$(echo "${BASH_REMATCH[2]}" | tail -n+2) # tail'ing to drop the table headline
	else
		# This code block should never be reached, as long as the output table header remains the same.
		# If this code block is reached, the regex doesn't match anymore and we probably have to adjust this script.

		echo "ERROR: 'configure_admin_user' was not able to determine the current list of admin users."
		echo "       Please review the output of 'gitea admin user list --admin' shown below."
		echo "       If you think it is an issue with the Helm Chart provisioning, file an issue at https://gitea.com/gitea/helm-chart/issues."
		echo "DEBUG: Output of 'gitea admin user list --admin'"
		echo "--"
		echo "${full_admin_list}"
		echo "--"
		exit 1
	fi

	local ACCOUNT_ID=$(echo "${actual_user_table}" | grep -E "[[:space:]]+${GITEA_ADMIN_USERNAME}[[:space:]]+" | awk -F " " "{printf \$1}")
	if [[ -z "${ACCOUNT_ID}" ]]; then
		echo "No admin user '${GITEA_ADMIN_USERNAME}' found. Creating now..."
		gitea admin user create --admin --username "${GITEA_ADMIN_USERNAME}" --password "${GITEA_ADMIN_PASSWORD}" --email "gitea@local.domain" --must-change-password=false
		echo '...created.'
	else
		echo "Admin account '${GITEA_ADMIN_USERNAME}' already exist. Running update to sync password..."
		gitea admin user change-password --username "${GITEA_ADMIN_USERNAME}" --password "${GITEA_ADMIN_PASSWORD}" --must-change-password=false
		echo '...password sync done.'
	fi
}

configure_admin_user

function configure_ldap() {
        echo 'no ldap configuration... skipping.'
}

configure_ldap

function configure_oauth() {
        echo 'no oauth configuration... skipping.'
}

configure_oauth

echo '==== END GITEA CONFIGURATION ===='`
