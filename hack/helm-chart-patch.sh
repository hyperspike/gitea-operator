#!/usr/bin/env bash
# Applies the chart's changes to the templates that Kubebuilder's helm/v2-alpha
# plugin regenerates from config/helm (make helm-chart runs it afterwards).
# Each edit checks whether it is already there, so running it twice is safe.
#
#  - Leader election is rendered from manager.leaderElection rather than
#    living in manager.args: Helm replaces lists, so overriding the args
#    would otherwise drop --leader-elect while two replicas run.
#  - Selectors carry the chart name and release, so two releases in one
#    namespace don't select each other's pods.
#  - The metrics certificate's Secret is named per release.
#
# The $1 and $2 in the substitutions are Perl's capture groups.
# shellcheck disable=SC2016
set -euo pipefail

chart=${1:-dist/chart}
manager=$chart/templates/manager/manager.yaml
service=$chart/templates/metrics/controller-manager-metrics-service.yaml
netpol=$chart/templates/network-policy/allow-metrics-traffic.yaml
cert=$chart/templates/cert-manager/metrics-certs.yaml

selector='{{- include "gitea-operator.selectorLabels" . | nindent INDENT }}'
secret='{{ include "gitea-operator.metricsCertSecretName" . }}'

# patch FILE PERL-SUBSTITUTION: applies the substitution and fails if the
# file still lacks MARKER afterwards, so a plugin change that moves the text
# being replaced stops the build instead of silently dropping the edit.
patch() {
	local file=$1 marker=$2 expr=$3
	grep -qF -- "$marker" "$file" && return 0
	perl -0pi -e "$expr" "$file"
	grep -qF -- "$marker" "$file" || { echo "helm-chart-patch: could not patch $file ($marker)" >&2; exit 1; }
}

# Leader election, before the user's args.
patch "$manager" 'gitea-operator.leaderElect' \
	's/(\n(\s*)\{\{- range \.Values\.manager\.args \}\})/\n$2\{\{- if include "gitea-operator.leaderElect" . \}\}\n$2- --leader-elect\n$2\{\{- end \}\}$1/'

# Deployment selector and pod labels.
patch "$manager" 'gitea-operator.selectorLabels' \
	's/(  selector:\n    matchLabels:\n)      control-plane: controller-manager\n/$1      '"${selector//INDENT/6}"'\n/;
	 s/(      labels:\n)        control-plane: controller-manager\n/$1        '"${selector//INDENT/8}"'\n/;
	 s/\{\{- with omit \. "control-plane" \}\}/\{\{- with omit . "control-plane" "app.kubernetes.io\/name" "app.kubernetes.io\/instance" \}\}/'

for f in "$manager" "$cert"; do
	patch "$f" 'gitea-operator.metricsCertSecretName' \
		's/secretName: metrics-server-cert\b/secretName: '"$secret"'/g'
done

patch "$service" 'gitea-operator.selectorLabels' \
	's/(  selector:\n)    control-plane: controller-manager\n/$1    '"${selector//INDENT/4}"'\n/'

patch "$netpol" 'gitea-operator.selectorLabels' \
	's/(  podSelector:\n    matchLabels:\n)      control-plane: controller-manager\n/$1      '"${selector//INDENT/6}"'\n/'
