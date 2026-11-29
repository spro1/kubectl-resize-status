# kubectl resize-status

A read-only kubectl plugin that shows why an in-place pod resize has not been applied.

In-place pod resize is GA since Kubernetes v1.35, but its status is spread over pod conditions
(`PodResizePending`, `PodResizeInProgress`) and three places for the values: the spec (desired),
`allocatedResources` (admitted by the kubelet) and `containerStatuses[].resources` (applied).
`kubectl get pods` shows none of it. This plugin puts it in one view and works out the reason.

- Lists every pod with an unfinished resize, cluster-wide.
- Explains one pod: desired, allocated and applied values side by side, how much the node lacks,
  and which pods hold that capacity.
- Predicts, before you request a resize, whether it would be accepted, deferred or infeasible.
- Never resizes anything and installs nothing in the cluster.

Needs Kubernetes v1.33 or newer.

## Install

The plugin is served from this repository's own [krew index](https://krew.sigs.k8s.io/docs/user-guide/custom-indexes/)
([`plugins/resize-status.yaml`](plugins/resize-status.yaml), updated by every release):

```sh
kubectl krew index add resize-status https://github.com/spro1/kubectl-resize-status.git
kubectl krew install resize-status/resize-status
kubectl resize-status --version
# later: kubectl krew upgrade
```

Or download an archive for your OS and architecture from the
[latest release](https://github.com/spro1/kubectl-resize-status/releases/latest) and put
`kubectl-resize_status` on your `PATH`.

Or build it: `go build -o kubectl-resize_status ./cmd/kubectl-resize_status` and put it on your `PATH`.

## Usage

### List unfinished resizes

```console
$ kubectl resize-status -A
NAMESPACE  POD         CONTAINER  RESOURCE      DESIRED  APPLIED  STATE       REASON      AGE
shop       api-7d9f    app        cpu request   4        100m     Pending     Deferred    14m
batch      etl-0       worker     cpu request   16       100m     Pending     Infeasible  2h
ml         infer-5c    server     memory limit  40Mi     200Mi    InProgress  -           3m

3 pod(s) with unfinished resizes (2 Pending, 1 InProgress)
```

| Flag | Meaning |
|---|---|
| `-n`, `-A` | Namespace scope |
| `--node NAME` | Only pods on this node |
| `--reason deferred\|infeasible\|error` | Filter by reason |
| `--older-than 10m` | Only resizes unfinished for at least this long |
| `--all` | Include pods with no unfinished resize |
| `-o json\|yaml\|wide` | Output format; `wide` adds the allocated value, node and kubelet message |
| `--exit-code` | Exit with 1 if any pod in scope has an unfinished resize |

### Explain one pod

```console
$ kubectl resize-status explain api-7d9f -n shop
Pod:      shop/api-7d9f   Node: worker-3   QoS: Burstable
State:    Pending (Deferred) for 14m
Message:  Node didn't have enough resource: cpu, requested: 4000, used: 6050, capacity: 8000

CONTAINER  RESOURCE        DESIRED  ALLOCATED  APPLIED  POLICY
app        cpu request     4        100m       100m     NotRequired
app        memory request  20Mi     20Mi       20Mi     NotRequired

Why (estimated by this plugin, not reported by the kubelet)
  ✗ worker-3 lacks 2050m cpu for this resize
      allocatable 8, requested by other pods 6050m, this pod wants 4
  ✓ memory fits (pod wants 20Mi, 7650744Ki available to it)

Largest cpu requests on worker-3 (priority not higher than this pod)
  batch/report-gen  cpu 4800m  priority 0

Next steps
  • Free 2050m cpu on worker-3, or lower the pod's total cpu request to 1950m or less
```

`Message` is the kubelet's own text, passed through untouched. Everything under `Why` is the
plugin's estimate; when the two disagree, the output says so and the kubelet wins.

### Preflight: check before you resize

```console
$ kubectl resize-status preflight api-7d9f -n shop -c app --cpu-request 4 --memory-limit 40Mi
Pod: shop/api-7d9f   Node: worker-3
  ✓ only cpu and memory change
  ✓ QoS class stays Burstable
  ! app: memory limit shrinks 200Mi -> 40Mi: the kubelet refuses this while usage is above the new limit (usage not checked)
  ✗ cpu: worker-3 lacks 2050m (would be Deferred); largest requests: batch/report-gen 4800m
Verdict: would be DEFERRED
```

- `--cpu-request`, `--cpu-limit`, `--memory-request`, `--memory-limit` set the proposed values.
- `--pod-level` targets pod-level resources (`spec.resources`) instead of a container.
- `-f MANIFEST` compares a Pod, Deployment, StatefulSet, DaemonSet or ReplicaSet manifest with
  the pods it selects that are running now.
- `--check-kubelet` also reads the node's kubelet configuration, which is where the CPU manager,
  Memory manager and swap settings live. Without it those checks are reported as "not checked".
- When a memory limit shrinks and the Metrics API is available, current usage is compared with
  the new limit: below usage means the kubelet would refuse it.
- Exits with 1 when a resize would be rejected, refused, infeasible or deferred, so it can gate a pull request.

| Verdict | Meaning |
|---|---|
| ACCEPTED | Nothing found that stops the resize |
| DEFERRED | The node is full now; the kubelet retries when capacity frees up |
| REFUSED | The API server accepts it, the kubelet does not apply it (memory limit below current usage) |
| INFEASIBLE | Can never work on this node (beyond allocatable, or a static CPU/Memory manager with a Guaranteed pod) |
| REJECTED | The API server refuses the request (QoS class change, removed limit, request above limit, ...) |

### Offline snapshots

Every command accepts `--from FILE` and then reads a snapshot instead of the cluster:

```sh
kubectl get pods,nodes -A -o yaml > snapshot.yaml
kubectl resize-status --from snapshot.yaml
kubectl resize-status explain api-7d9f --from snapshot.yaml
```

## How it compares

| Tool | What it does | Difference |
|---|---|---|
| [`attune`](https://github.com/kubernetes-sigs/krew-index/blob/master/plugins/attune.yaml) | Policies, savings and resize history of the Attune operator | Needs that operator installed. `resize-status` reads only the core Pod and Node API |
| [`kubectl-resize`](https://github.com/maxcao13/kubectl-resize) | Shorter syntax to **perform** a resize | Performs resizes; `resize-status` never changes anything and diagnoses the result |
| `kubectl-usage`, `vpa-recommendation` | Recommend sizes from usage or VPA | Say what size to ask for, not why a resize is stuck |
| `why-pending`, `can-schedule` | Diagnose scheduling of new pods | Stop at scheduling; resizing a running pod is out of their scope |

Not goals: performing resizes, recommending sizes, integrating with a specific operator.

## Permissions

| Resource | Verbs | Needed for |
|---|---|---|
| pods | get, list | Everything |
| nodes | get | Capacity estimate (also needs cluster-wide `list pods`). Skipped with a note if denied |
| pods.metrics.k8s.io | get | Optional: usage comparison when a memory limit shrinks. A warning is shown instead if denied |
| nodes/proxy | get | Only with `--check-kubelet` |

No write access is used.

## Limits

- The kubelet's CPU manager, Memory manager and swap settings are not in the Pod API. Without
  `--check-kubelet` the plugin tells you what it could not check instead of guessing.
- Tested on Kubernetes v1.35 and v1.36. From v1.36 the API server rejects a request above node
  allocatable outright, where v1.35 leaves it Pending as Infeasible.
- The capacity estimate counts other pods by what the kubelet allocated to them. If the kubelet
  disagrees with the estimate, its message is shown and takes precedence.

## Development

```sh
go test ./...          # unit tests
go test ./pkg/render -update   # rewrite the output golden files after an intended change
hack/e2e.sh            # Infeasible, Deferred and memory-shrink scenarios on kind v1.35 (needs Docker)
IMAGE=kindest/node:v1.36.4 hack/e2e.sh   # the same on another Kubernetes version
hack/release.sh v0.3.0 # archives for 6 platforms and the krew manifest in dist/
```

Pushing a `vX.Y.Z` tag runs the release workflow, which attaches the archives to the GitHub release
and points `plugins/resize-status.yaml` on `main` at them.

## License

Apache-2.0
