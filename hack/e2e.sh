#!/usr/bin/env bash
# Integration scenarios on kind: Infeasible, Deferred, memory limit shrink.
# Usage: hack/e2e.sh          (KEEP=1 keeps the cluster; IMAGE=kindest/node:v1.36.4 picks another version)
set -euo pipefail
cd "$(dirname "$0")/.."

CLUSTER=resize-e2e
NS=resize-e2e
CTX=kind-$CLUSTER
BIN=bin/kubectl-resize_status

go build -o "$BIN" ./cmd/kubectl-resize_status
kind get clusters | grep -qx "$CLUSTER" || kind create cluster --name "$CLUSTER" --image "${IMAGE:-kindest/node:v1.35.0}"
[ "${KEEP:-}" ] || trap 'kind delete cluster --name "$CLUSTER"' EXIT

k() { kubectl --context "$CTX" "$@"; }
# The host kubectl may predate --subresource resize (v1.32), so patch with the node's own kubectl.
resize() { docker exec "$CLUSTER-control-plane" kubectl --kubeconfig /etc/kubernetes/admin.conf -n "$NS" patch pod "$1" --subresource resize -p "$2" >/dev/null; }
plugin() { "$BIN" --context "$CTX" "$@"; }

pod() { # name cpu-request command
  k -n "$NS" apply -f - <<EOF >/dev/null
apiVersion: v1
kind: Pod
metadata: {name: $1}
spec:
  terminationGracePeriodSeconds: 0
  containers:
  - name: app
    image: busybox:1.36
    command: ["sh", "-c", "$3"]
    resources:
      requests: {cpu: $2, memory: 20Mi}
      limits: {memory: 200Mi}
EOF
}

web() { # cpu-request: a Deployment manifest, for preflight -f
  cat <<EOF
apiVersion: apps/v1
kind: Deployment
metadata: {name: web}
spec:
  selector: {matchLabels: {app: web}}
  template:
    metadata: {labels: {app: web}}
    spec:
      terminationGracePeriodSeconds: 0
      containers:
      - name: app
        image: busybox:1.36
        command: ["sleep", "1d"]
        resources:
          requests: {cpu: $1}
EOF
}

expect() { # description, grep pattern, plugin args...
  local desc=$1 pattern=$2; shift 2
  for _ in $(seq 30); do
    if grep -Eq "$pattern" <<<"$(plugin "$@" 2>&1 || true)"; then echo "ok   $desc"; return; fi
    sleep 2
  done
  echo "FAIL $desc: no match for /$pattern/ in:"; plugin "$@" || true; exit 1
}

k delete ns "$NS" --ignore-not-found >/dev/null
k create ns "$NS" >/dev/null
# on a cluster created seconds ago the default service account may not exist yet, and pods are refused without it
until k -n "$NS" get serviceaccount default >/dev/null 2>&1; do sleep 1; done
# shortcut: assumes whole-core allocatable, which is what kind nodes report
ALLOC=$(( $(k get node "$CLUSTER-control-plane" -o jsonpath='{.status.allocatable.cpu}') * 1000 ))

pod filler     "$((ALLOC * 6 / 10))m" "sleep 1d"
pod deferred   100m "sleep 1d"
pod infeasible 100m "sleep 1d"
pod shrink     100m "x=\$(head -c 80000000 /dev/zero | tr '\\\\0' a); sleep 1d" # holds ~80MB
pod quiet      100m "sleep 1d"
web 100m | k -n "$NS" apply -f - >/dev/null
k -n "$NS" rollout status deploy/web --timeout=120s >/dev/null
k -n "$NS" wait pod --all --for=condition=Ready --timeout=120s >/dev/null

# preflight predicts each scenario before it is requested; the list checks below confirm the kubelet agrees
TMP=$(mktemp -d)
expect "preflight: accepted"       'Verdict: would be ACCEPTED'   preflight quiet -n "$NS" --cpu-request 200m
expect "preflight: deferred"       'Verdict: would be DEFERRED'   preflight deferred -n "$NS" --cpu-request "$((ALLOC / 2))m"
expect "preflight: infeasible"     'Verdict: would be INFEASIBLE' preflight infeasible -n "$NS" --cpu-request "$((ALLOC * 2))m"
expect "preflight: shrink warning" 'memory limit shrinks 200Mi -> 40Mi' preflight shrink -n "$NS" --memory-limit 40Mi
expect "preflight: QoS change"     'QoS class would change from Burstable to Guaranteed' preflight quiet -n "$NS" --cpu-limit 100m --memory-request 200Mi
web "$((ALLOC * 2))m" > "$TMP/web.yaml"
expect "preflight: -f manifest"    "Pod: $NS/web-" preflight -n "$NS" -f "$TMP/web.yaml"
expect "preflight: -f verdict"     'Verdict: would be INFEASIBLE' preflight -n "$NS" -f "$TMP/web.yaml"
plugin preflight quiet -n "$NS" --cpu-request 200m >/dev/null || { echo "FAIL preflight exit code for accepted"; exit 1; }
if plugin preflight quiet -n "$NS" --cpu-request "$((ALLOC * 2))m" >/dev/null; then echo "FAIL preflight exit code for infeasible"; exit 1; fi
echo "ok   preflight exit codes"

resize deferred   "{\"spec\":{\"containers\":[{\"name\":\"app\",\"resources\":{\"requests\":{\"cpu\":\"$((ALLOC / 2))m\"}}}]}}"
# Up to v1.35 the kubelet marks a request above node allocatable Infeasible; from v1.36 the API server rejects it.
INFEASIBLE=1
if ! resize infeasible "{\"spec\":{\"containers\":[{\"name\":\"app\",\"resources\":{\"requests\":{\"cpu\":\"$((ALLOC * 2))m\"}}}]}}" 2>"$TMP/err"; then
  grep -q "enough allocatable resources" "$TMP/err" || { cat "$TMP/err"; exit 1; }
  INFEASIBLE=
  echo "ok   oversized resize rejected by the API server (v1.36+), as preflight predicted"
fi
resize shrink     '{"spec":{"containers":[{"name":"app","resources":{"limits":{"memory":"40Mi"}}}]}}'

expect "list: Deferred"            'deferred +app +cpu request .* Pending +Deferred'     -n "$NS"
[ "$INFEASIBLE" ] && expect "list: Infeasible"          'infeasible +app +cpu request .* Pending +Infeasible' -n "$NS"
expect "list: memory shrink"       'shrink +app +memory limit +40Mi +200Mi +(InProgress|Error)' -n "$NS"
expect "list: --reason filter"     '^1 pod\(s\)' -n "$NS" --reason deferred
expect "list: -o json"             '"state": "Pending"' -n "$NS" -o json
expect "explain: shortage"         "lacks [0-9]+m cpu" explain deferred -n "$NS"
expect "explain: holder"           "$NS/filler +cpu" explain deferred -n "$NS"
[ "$INFEASIBLE" ] && expect "explain: exceeds node"     'can never fit on this node' explain infeasible -n "$NS"
expect "explain: shrink note"      'not applied while usage is above the new limit' explain shrink -n "$NS"
k get pods,nodes -A -o yaml > "$TMP/snap.yaml"
expect "--from: list"              'deferred +app +cpu request .* Pending +Deferred' --from "$TMP/snap.yaml" -n "$NS"
expect "--from: explain"           "lacks [0-9]+m cpu" explain deferred --from "$TMP/snap.yaml"
if plugin -n "$NS" | grep -q quiet; then echo "FAIL healthy pod listed"; exit 1; fi; echo "ok   healthy pod not listed"
if plugin -n "$NS" --exit-code >/dev/null; then echo "FAIL --exit-code returned 0"; exit 1; fi; echo "ok   --exit-code"

echo; plugin -n "$NS" -o wide; echo; plugin explain deferred -n "$NS"; echo; plugin explain infeasible -n "$NS"; echo; plugin explain shrink -n "$NS"; echo; plugin preflight quiet -n "$NS" --cpu-request "$((ALLOC / 2))m" || true
echo; echo "all scenarios passed"
