#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "$0")/.."

CLUSTER=namespaceclass
CONTEXT=kind-$CLUSTER
SYSTEM_NAMESPACE=akuity-system
DEPLOYMENT=akuity-controller-manager
SERVICE_ACCOUNT=system:serviceaccount:$SYSTEM_NAMESPACE:akuity-controller-manager
CLASS_LABEL=namespaceclass.akuity.io/name
WEB=web-portal
API=api-service
BATCH=batch-jobs
FAILING_CLASS=demo-app-config
GRANT=demo-configmaps
TIMEOUT=${TIMEOUT:-90}
PAUSE=${PAUSE:-1}

k() {
	kubectl --context "$CONTEXT" "$@"
}

show() {
	printf '\n$ kubectl %s\n' "$*"
	k "$@"
}

step() {
	printf '\n==> %s\n' "$*"
	if [ "$PAUSE" != 0 ]; then
		read -r -p "    press Enter to run this step "
	fi
}

eventually() {
	local deadline=$((SECONDS + TIMEOUT))
	until "$@"; do
		if [ "$SECONDS" -ge "$deadline" ]; then
			echo "timed out after ${TIMEOUT}s: $*" >&2
			return 1
		fi
		sleep 1
	done
}

present() {
	local namespace=$1 resource=$2 found
	found=$(k -n "$namespace" get "$resource" --ignore-not-found -o name) || return 1
	[ -n "$found" ]
}

absent() {
	local namespace=$1 resource=$2 found
	found=$(k -n "$namespace" get "$resource" --ignore-not-found -o name) || return 1
	[ -z "$found" ]
}

ready_is() {
	local class=$1 want=$2 got
	got=$(k get namespaceclass "$class" -o 'jsonpath={.status.conditions[?(@.type=="Ready")].status}') || return 1
	[ "$got" = "$want" ]
}

warned() {
	local uid=$1 found
	found=$(k -n default get events --field-selector "reason=ClassNotFound,involvedObject.uid=$uid" -o name) || return 1
	[ -n "$found" ]
}

controller_may_create_configmaps() {
	k auth can-i create configmaps -n "$BATCH" --as="$SERVICE_ACCOUNT" >/dev/null
}

current=$(kubectl config current-context)
if [ "$current" != "$CONTEXT" ]; then
	echo "current context is '$current', expected '$CONTEXT'" >&2
	exit 1
fi

existing=$(k get namespace "$WEB" "$API" "$BATCH" --ignore-not-found -o name)
existing+=$(k get namespace -l "$CLASS_LABEL" -o name)
if [ -n "$existing" ]; then
	echo "the demo needs a cluster with no classed namespaces and none of its own; found:" >&2
	echo "$existing" >&2
	exit 1
fi

workdir=$(mktemp -d)

cleanup() {
	status=$?
	if [ "$status" -ne 0 ]; then
		printf '\n==> failed, last controller logs\n'
		k -n "$SYSTEM_NAMESPACE" logs "deployment/$DEPLOYMENT" --tail=40 || true
	fi
	printf '\n==> cleaning up\n'
	k delete namespace "$WEB" "$API" "$BATCH" --ignore-not-found || true
	k delete namespaceclass "$FAILING_CLASS" --ignore-not-found || true
	k delete clusterrole "$GRANT" --ignore-not-found || true
	k apply -k config/samples || true
	rm -rf "$workdir"
	exit "$status"
}
trap cleanup EXIT

image=controller:demo-$(date +%s)

printf '==> setup: build, deploy and add the sample classes\n'
make kustomize >/dev/null
docker build -q -t "$image" .
kind load docker-image "$image" --name "$CLUSTER"
cp -R config "$workdir/config"
(cd "$workdir/config/manager" && "$OLDPWD/bin/kustomize" edit set image "controller=$image")
bin/kustomize build "$workdir/config/default" | k apply -f -
k wait --for=condition=Established crd/namespaceclasses.namespaceclass.akuity.io --timeout="${TIMEOUT}s"
k -n "$SYSTEM_NAMESPACE" rollout status "deployment/$DEPLOYMENT" --timeout="${TIMEOUT}s"
k apply -k config/samples

step "create: a labeled namespace gets the resources of its class"
show get namespaceclass
for namespace in "$WEB" "$API"; do
	show create namespace "$namespace"
	show label namespace "$namespace" "$CLASS_LABEL=public-network"
done
eventually present "$WEB" networkpolicy/allow-public-ingress
eventually present "$API" networkpolicy/allow-public-ingress
show -n "$WEB" get networkpolicy --show-labels
show get namespace "$WEB" -o 'jsonpath={.metadata.annotations}{"\n"}'

step "switch: the old class's resources go, a hand-made one stays"
show -n "$WEB" create -f - <<EOF
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata:
  name: hand-made
spec:
  podSelector: {}
EOF
show label namespace "$WEB" "$CLASS_LABEL=internal-network" --overwrite
eventually present "$WEB" networkpolicy/allow-vpn-only
eventually present "$WEB" networkpolicy/allow-dns-egress
eventually absent "$WEB" networkpolicy/allow-public-ingress
show -n "$WEB" get networkpolicy

step "update: editing a class adds, changes and removes resources in its namespaces"
show apply -f - <<EOF
apiVersion: namespaceclass.akuity.io/v1alpha1
kind: NamespaceClass
metadata:
  name: public-network
spec:
  resources:
    - apiVersion: networking.k8s.io/v1
      kind: NetworkPolicy
      metadata:
        name: allow-public-ingress
      spec:
        podSelector: {}
        policyTypes: [Ingress]
        ingress:
          - ports:
              - port: 443
    - apiVersion: v1
      kind: ServiceAccount
      metadata:
        name: web
EOF
eventually present "$API" serviceaccount/web
show -n "$API" get serviceaccount,networkpolicy
show -n "$API" get networkpolicy allow-public-ingress -o 'jsonpath={.spec.ingress}{"\n"}'
step "update: put the sample class back"
show apply -f config/samples/public-network.yaml
eventually absent "$API" serviceaccount/web
show -n "$API" get serviceaccount,networkpolicy

step "planned failure: one entry is a kind the controller was never granted"
show apply -f - <<EOF
apiVersion: namespaceclass.akuity.io/v1alpha1
kind: NamespaceClass
metadata:
  name: $FAILING_CLASS
spec:
  resources:
    - apiVersion: v1
      kind: ServiceAccount
      metadata:
        name: batch
    - apiVersion: v1
      kind: ConfigMap
      metadata:
        name: batch-settings
      data:
        workers: "4"
EOF
show create namespace "$BATCH"
show label namespace "$BATCH" "$CLASS_LABEL=$FAILING_CLASS"
eventually present "$BATCH" serviceaccount/batch
eventually ready_is "$FAILING_CLASS" False
show -n "$BATCH" get serviceaccount,configmap
show get namespaceclass "$FAILING_CLASS" -o 'jsonpath={.status.conditions[?(@.type=="Ready")].message}{"\n"}'

step "recover: an admin grants ConfigMaps to the controller"
show apply -f - <<EOF
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  name: $GRANT
  labels:
    namespaceclass.akuity.io/aggregate-to-controller: "true"
rules:
  - apiGroups: [""]
    resources: ["configmaps"]
    verbs: ["get", "list", "create", "update", "patch", "delete"]
EOF
eventually controller_may_create_configmaps
echo "A new grant triggers nothing, so touch the namespace instead of waiting for the retry backoff."
show annotate namespace "$BATCH" "demo/retry=$(date +%s)"
eventually present "$BATCH" configmap/batch-settings
eventually ready_is "$FAILING_CLASS" True
show -n "$BATCH" get serviceaccount,configmap

step "delete: removing the label removes what the class created"
show label namespace "$WEB" "$CLASS_LABEL-"
eventually absent "$WEB" networkpolicy/allow-vpn-only
eventually absent "$WEB" networkpolicy/allow-dns-egress
show -n "$WEB" get networkpolicy

step "delete: deleting a class leaves its resources and warns on the namespace"
uid=$(k get namespace "$API" -o 'jsonpath={.metadata.uid}')
show delete namespaceclass public-network
eventually warned "$uid"
show -n default get events --field-selector "reason=ClassNotFound,involvedObject.uid=$uid"
show -n "$API" get networkpolicy

step "delete: deleting a namespace needs nothing from the controller"
show delete namespace "$API"

printf '\n==> demo passed\n'
