#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "$0")/.."

CLUSTER=namespaceclass
CONTEXT=kind-$CLUSTER
SYSTEM_NAMESPACE=akuity-system
DEPLOYMENT=akuity-controller-manager
CLASS_LABEL=namespaceclass.akuity.io/name
TIMEOUT=${TIMEOUT:-90}

current=$(kubectl config current-context)
if [ "$current" != "$CONTEXT" ]; then
	echo "current context is '$current', expected '$CONTEXT'" >&2
	exit 1
fi

run=$(date +%s)
image=controller:e2e-$run
public=e2e-public-$run
internal=e2e-internal-$run
web=e2e-web-$run
api=e2e-api-$run
workdir=$(mktemp -d)

k() {
	kubectl --context "$CONTEXT" "$@"
}

step() {
	printf '\n==> %s\n' "$*"
}

cleanup() {
	status=$?
	if [ "$status" -ne 0 ]; then
		step "failed, last controller logs"
		k -n "$SYSTEM_NAMESPACE" logs "deployment/$DEPLOYMENT" --tail=40 || true
	fi
	step "cleaning up"
	k delete namespace "$web" "$api" --ignore-not-found --wait=false || true
	k delete namespaceclass "$public" "$internal" --ignore-not-found || true
	rm -rf "$workdir"
	exit "$status"
}
trap cleanup EXIT

eventually() {
	local deadline=$((SECONDS + TIMEOUT))
	until "$@"; do
		if [ "$SECONDS" -ge "$deadline" ]; then
			echo "timed out after ${TIMEOUT}s: $*" >&2
			return 1
		fi
		sleep 1
	done
	echo "ok: $*"
}

present() {
	local namespace=$1 name=$2 found
	found=$(k -n "$namespace" get networkpolicy "$name" --ignore-not-found -o name) || return 1
	[ -n "$found" ]
}

absent() {
	local namespace=$1 name=$2 found
	found=$(k -n "$namespace" get networkpolicy "$name" --ignore-not-found -o name) || return 1
	[ -z "$found" ]
}

port_is() {
	local namespace=$1 name=$2 want=$3 got
	got=$(k -n "$namespace" get networkpolicy "$name" -o 'jsonpath={.spec.ingress[0].ports[0].port}') || return 1
	[ "$got" = "$want" ]
}

policy() {
	local name=$1 port=$2
	cat <<EOF
    - apiVersion: networking.k8s.io/v1
      kind: NetworkPolicy
      metadata:
        name: $name
      spec:
        podSelector: {}
        policyTypes: [Ingress]
        ingress:
          - ports:
              - port: $port
EOF
}

class() {
	local name=$1
	shift
	{
		cat <<EOF
apiVersion: namespaceclass.akuity.io/v1alpha1
kind: NamespaceClass
metadata:
  name: $name
spec:
  resources:
EOF
		while [ "$#" -gt 0 ]; do
			policy "$1" "$2"
			shift 2
		done
	} | k apply -f -
}

step "building and deploying $image"
make kustomize >/dev/null
docker build -q -t "$image" .
kind load docker-image "$image" --name "$CLUSTER"
cp -R config "$workdir/config"
(cd "$workdir/config/manager" && "$OLDPWD/bin/kustomize" edit set image "controller=$image")
bin/kustomize build "$workdir/config/default" | k apply -f -
k wait --for=condition=Established crd/namespaceclasses.namespaceclass.akuity.io --timeout="${TIMEOUT}s"
k -n "$SYSTEM_NAMESPACE" rollout status "deployment/$DEPLOYMENT" --timeout="${TIMEOUT}s"

step "create: labeled namespaces get the resources of their class"
class "$public" allow-http 80 allow-metrics 9090
class "$internal" allow-internal 8443
for namespace in "$web" "$api"; do
	k create namespace "$namespace"
	k label namespace "$namespace" "$CLASS_LABEL=$public"
done
for namespace in "$web" "$api"; do
	eventually present "$namespace" allow-http
	eventually present "$namespace" allow-metrics
done

step "switch: the old resources are removed, hand-made ones stay"
{
	cat <<EOF
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata:
  name: hand-made
spec:
  podSelector: {}
EOF
} | k -n "$web" apply -f -
k label namespace "$web" "$CLASS_LABEL=$internal" --overwrite
eventually present "$web" allow-internal
eventually absent "$web" allow-http
eventually absent "$web" allow-metrics
eventually present "$web" hand-made
eventually present "$api" allow-http

step "update: a class edit reaches every namespace of the class"
k label namespace "$web" "$CLASS_LABEL=$public" --overwrite
eventually present "$web" allow-http
class "$public" allow-http 8080 allow-https 443
for namespace in "$web" "$api"; do
	eventually port_is "$namespace" allow-http 8080
	eventually present "$namespace" allow-https
	eventually absent "$namespace" allow-metrics
done
eventually present "$web" hand-made

step "passed"
