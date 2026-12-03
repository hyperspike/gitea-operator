#!/bin/sh

# $0, not BASH_SOURCE, no &> and no ==: /bin/sh may be dash, where none of
# them works. sed sticks to POSIX (-E, no \+) for macOS's BSD sed.
export SCRIPT_DIR=$( cd -- "$( dirname -- "$0" )" >/dev/null 2>&1 && pwd )

if [ ! -z ${CNPG} ] ; then
	LATEST=$(curl -sL https://api.github.com/repos/cloudnative-pg/cloudnative-pg/releases/latest | jq -cr .tag_name | sed -e 's/^v//')
	kubectl apply --server-side -f \
		https://raw.githubusercontent.com/cloudnative-pg/cloudnative-pg/release-$(echo $LATEST|sed -E 's/\.[0-9]+$//')/releases/cnpg-$LATEST.yaml
else
	kubectl apply -f $SCRIPT_DIR/postgres-operator.yaml
fi
if [ ! -z ${VALKEY} ]; then
	LATEST=$(curl -sL https://api.github.com/repos/hyperspike/valkey-operator/releases/latest | jq -cr .tag_name)
	curl -sL https://github.com/hyperspike/valkey-operator/releases/download/$LATEST/install.yaml | kubectl create --server-side -f -
fi
if [ ! -z ${TLS} ]; then
	LATEST=$(curl -sL https://api.github.com/repos/cert-manager/cert-manager/releases/latest | jq -cr .tag_name)
	kubectl apply --server-side -f https://github.com/cert-manager/cert-manager/releases/download/${LATEST}/cert-manager.yaml
	rc=1
	tries=0
	while [ $rc -ne 0 ] && [ $tries -ne 25 ]; do
		sleep 1
		kubectl apply --server-side -f $SCRIPT_DIR/issuer.yaml
		rc=$?
		tries=$((tries+1))
	done
	if [ $rc -ne 0 ]; then
		echo "Failed to create cert-manager issuer"
		exit 1
	fi
fi
if [ ! -z ${PROMETHEUS} ]; then
	LATEST=$(curl -sL https://api.github.com/repos/prometheus-operator/prometheus-operator/releases/latest | jq -cr .tag_name)
	curl -sL https://github.com/prometheus-operator/prometheus-operator/releases/download/${LATEST}/bundle.yaml | kubectl create --server-side -f -
	kubectl apply --server-side -f $SCRIPT_DIR/prometheus.yaml
fi

if [ "${PROVIDER}" = "aws" ] ; then
	LATEST=$(curl -sL https://api.github.com/repos/kubernetes/ingress-nginx/releases/latest | jq -cr .tag_name)
	kubectl apply --server-side -f https://raw.githubusercontent.com/kubernetes/ingress-nginx/${LATEST}/deploy/static/provider/aws/deploy.yaml
fi

if [ "${PROVIDER}" = "gcp" ] ; then
	LATEST=$(curl -sL https://api.github.com/repos/kubernetes/ingress-nginx/releases/latest | jq -cr .tag_name)
	kubectl apply --server-side -f https://raw.githubusercontent.com/kubernetes/ingress-nginx/${LATEST}/deploy/static/provider/cloud/deploy.yaml
fi

if [ "${PROVIDER}" = "azure" ] ; then
	LATEST=$(curl -sL https://api.github.com/repos/kubernetes/ingress-nginx/releases/latest | jq -cr .tag_name)
	kubectl apply --server-side -f https://raw.githubusercontent.com/kubernetes/ingress-nginx/${LATEST}/deploy/static/provider/cloud/deploy.yaml
fi
