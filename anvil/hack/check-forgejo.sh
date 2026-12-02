#!/usr/bin/env bash
# Checks that the Forgejo backend matches the Forgejo the operator deploys
# (#682): anvil writes rows straight into the forge's database, so a backend
# built against a different release can write columns the server doesn't have.
#
# usage: check-forgejo.sh <FORGEJO_VERSION> <forgejo source dir> <backend go.mod> <sample Gitea manifest>
set -euo pipefail

version=${1#v}
src=$2
backend_mod=$3
sample=$4
status=0

sample_tag=$(sed -n 's#^[[:space:]]*image:[[:space:]]*codeberg.org/forgejo/forgejo:\([^[:space:]]*\).*#\1#p' "$sample" | head -1)
if [[ -z "$sample_tag" ]]; then
	echo "no codeberg.org/forgejo/forgejo image in $sample" >&2
	status=1
elif [[ "${sample_tag%-rootless}" != "$version" ]]; then
	echo "$sample deploys Forgejo $sample_tag, but the backend builds against v$version (FORGEJO_VERSION)" >&2
	status=1
fi

# Every replace in Forgejo's go.mod must be copied into the backend's.
while IFS= read -r line; do
	if ! grep -qxF "$line" "$backend_mod"; then
		echo "$backend_mod is missing Forgejo's: $line" >&2
		status=1
	fi
done < <(grep '^replace ' "$src/go.mod")

if [[ $status -eq 0 ]]; then
	echo "Forgejo backend matches $sample (v$version) and Forgejo's replace directives"
fi
exit $status
