<div align="center">

# kubectl resize-status

**See why an in-place pod resize has not been applied, and check a resize before you request it.**

[![CI](https://github.com/spro1/kubectl-resize-status/actions/workflows/ci.yaml/badge.svg)](.github/workflows/ci.yaml)
[![Release](https://img.shields.io/github/v/release/spro1/kubectl-resize-status)](https://github.com/spro1/kubectl-resize-status/releases/latest)
[![Kubernetes](https://img.shields.io/badge/Kubernetes-tested%201.35%20%7C%201.36-326CE5?logo=kubernetes&logoColor=white)](docs/architecture.md#kubernetes-versions)
[![Read-only](https://img.shields.io/badge/cluster%20access-read--only-2ea44f)](#permissions)
[![License](https://img.shields.io/badge/license-Apache--2.0-blue)](LICENSE)
[![i18n](https://img.shields.io/badge/lang-English%20%7C%20%ED%95%9C%EA%B5%AD%EC%96%B4-8A2BE2)](README.ko.md)

[Why](#why) ·
[Install](#install) ·
[Usage](#usage) ·
[Verdicts](#verdicts) ·
[How it works](#how-it-works) ·
[Docs](#documentation) ·
[한국어](README.ko.md)

<img src="docs/images/list.svg" alt="kubectl resize-status -A lists three pods: one Infeasible, one with an Error, one Deferred" width="100%">

</div>

---

## Why

In-place pod resize is GA since Kubernetes v1.35. VPA (`InPlaceOrRecreate`) and resize operators
use it, and "I changed the size but nothing happened" has become a routine question. Answering it
by hand is tedious:

- `kubectl get pods` has no column for resize state.
- The state is spread over two pod conditions, `PodResizePending` and `PodResizeInProgress`.
- The values live in three places: the spec (desired), `allocatedResources` (admitted by the
  kubelet) and `containerStatuses[].resources` (applied to the running container).
- "Deferred" means "the node is full right now", but how much is missing and who holds it is
  left for you to add up.
- Nothing tells you beforehand whether a resize will go through.

`resize-status` puts this in one view, works out the reason, and predicts the outcome of a resize
you have not requested yet. It never resizes anything and installs nothing in the cluster.

## Install

Needs Kubernetes v1.33 or newer (tested on v1.35 and v1.36).

With [krew](https://krew.sigs.k8s.io/), from this repository's own
[index](https://krew.sigs.k8s.io/docs/user-guide/custom-indexes/)
([`plugins/resize-status.yaml`](plugins/resize-status.yaml), updated by every release):

```sh
kubectl krew index add resize-status https://github.com/spro1/kubectl-resize-status.git
kubectl krew install resize-status/resize-status
kubectl resize-status --version
# later: kubectl krew upgrade
```

<details>
<summary>Without krew</summary>

Download the archive for your OS and architecture from the
[latest release](https://github.com/spro1/kubectl-resize-status/releases/latest), unpack it and put
`kubectl-resize_status` on your `PATH`. Or build it:

```sh
go build -o kubectl-resize_status ./cmd/kubectl-resize_status
```
</details>

## Usage

All images below are real output from a kind v1.35 cluster.

### List unfinished resizes

```sh
kubectl resize-status -A
```

Only pods with an unfinished resize are listed, one row per value that differs. A cluster with
nothing pending answers `No unfinished resizes found.`

| Flag | Meaning |
|---|---|
| `-n`, `-A` | Namespace scope |
| `--node NAME` | Only pods on this node |
| `--reason deferred\|infeasible\|error` | Filter by reason |
| `--older-than 10m` | Only resizes unfinished for at least this long |
| `--all` | Include pods with no unfinished resize |
| `-o json\|yaml\|wide` | Output format; `wide` adds the allocated value, node and kubelet message |
| `--exit-code` | Exit with 1 if any pod in scope has an unfinished resize (for scripts and CI) |

| State | Meaning |
|---|---|
| `Pending` / `Deferred` | The kubelet accepted the request but the node has no room now. It retries by itself |
| `Pending` / `Infeasible` | The kubelet will never apply it on this node |
| `InProgress` | The kubelet is applying it |
| `Error` | The kubelet tried and failed, for example a memory limit below current usage |
| `NotObserved` | The kubelet has not seen the latest spec yet |

### Explain one pod

```sh
kubectl resize-status explain api-7d9f-x2k -n shop
```

<img src="docs/images/explain.svg" alt="explain shows desired, allocated and applied values, that the node lacks 3 cpu, and which pods hold the capacity" width="100%">

`Message` is the kubelet's own text, passed through untouched. Everything under `Why` is this
plugin's estimate, and is labelled as such. When the two disagree the output says so and the
kubelet wins.

### Preflight: check before you resize

```sh
kubectl resize-status preflight web-5b6c-q8r -n shop --cpu-request 3 --memory-limit 128Mi
kubectl resize-status preflight -f deployment.yaml
```

<img src="docs/images/preflight.svg" alt="preflight predicts the resize would be Deferred because the node lacks 2750m cpu" width="100%">

| Flag | Meaning |
|---|---|
| `--cpu-request`, `--cpu-limit`, `--memory-request`, `--memory-limit` | The proposed values |
| `-c NAME` | Container to resize. Optional when the pod has one container |
| `--pod-level` | Resize pod-level resources (`spec.resources`) instead of a container |
| `-f MANIFEST` | Compare a Pod, Deployment, StatefulSet, DaemonSet or ReplicaSet manifest with the pods it selects that are running now |
| `--check-kubelet` | Also read the node's kubelet configuration (CPU manager, Memory manager, swap). Needs `get` on `nodes/proxy` |

When a memory limit shrinks and the Metrics API is available, current usage is compared with the
new limit. `preflight` exits with 1 unless the verdict is ACCEPTED, so it can gate a pull request.

### Offline snapshots

Every command accepts `--from FILE` and then reads a snapshot instead of the cluster. Useful when
you cannot reach the cluster yourself:

```sh
kubectl get pods,nodes -A -o yaml > snapshot.yaml
kubectl resize-status --from snapshot.yaml
kubectl resize-status explain api-7d9f-x2k --from snapshot.yaml
```

## Verdicts

What `preflight` can answer, and what would happen if you requested the resize anyway:

| Verdict | Meaning | Exit |
|---|---|---|
| ACCEPTED | Nothing found that stops the resize. Warnings and unchecked items are listed | 0 |
| DEFERRED | The node is full now; the kubelet retries when capacity frees up | 1 |
| REFUSED | The API server accepts it but the kubelet does not apply it (memory limit below current usage) | 1 |
| INFEASIBLE | Can never work on this node: beyond allocatable, or a static CPU/Memory manager with a Guaranteed pod | 1 |
| REJECTED | The API server refuses the request: QoS class change, removed limit, request above limit, and so on | 1 |

Each rule, and how it was checked against a real kubelet, is in [docs/rules.md](docs/rules.md).

## How it works

```mermaid
flowchart LR
  A[Cluster API<br>or snapshot file] --> B[state<br>conditions to a state]
  A --> C[capacity<br>what fits on the node]
  B --> D[list / explain]
  C --> D
  A --> E[rules<br>preflight checks]
  C --> E
  E --> F[verdict]
```

- **State** comes from the condition `type` and `reason` only. Kubelet messages are shown but
  never parsed, because their wording changes between versions.
- **Capacity** counts other pods by what the kubelet has allocated to them, which is how the
  kubelet itself admits a resize. In testing the result matched the `used:` figure in the
  kubelet's own message.
- **Rules** are pure functions over the Pod and Node objects, so every one of them has a test
  that needs no cluster.

More in [docs/architecture.md](docs/architecture.md).

## How it compares

| Tool | What it does | Difference |
|---|---|---|
| [`attune`](https://github.com/kubernetes-sigs/krew-index/blob/master/plugins/attune.yaml) | Policies, savings and resize history of the Attune operator | Needs that operator installed. `resize-status` reads only the core Pod and Node API |
| [`kubectl-resize`](https://github.com/maxcao13/kubectl-resize) | Shorter syntax to **perform** a resize | Performs resizes; `resize-status` never changes anything and diagnoses the result |
| `vpa-recommendation`, `kubectl-usage` | Recommend sizes from VPA or usage | Say what size to ask for, not why a resize is stuck |
| `resource-capacity`, `view-allocations` | Requests, limits and utilization per node or pod | Show current allocation; they do not read resize conditions |
| `why-pending`, `can-schedule` | Diagnose scheduling of new pods | Stop at scheduling; resizing a running pod is decided by the kubelet, not the scheduler |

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
- The capacity estimate is an estimate. If the kubelet disagrees, its message is shown and takes
  precedence.
- Behaviour differs between Kubernetes versions; see
  [docs/architecture.md](docs/architecture.md#kubernetes-versions).
- Not yet verified on a real cluster: the Static Memory manager, `LimitedSwap` nodes, Windows
  nodes, and clusters with very many pods.

## Documentation

| | |
|---|---|
| [docs/architecture.md](docs/architecture.md) | Where the data comes from, how state and capacity are computed, package layout, version differences |
| [docs/rules.md](docs/rules.md) | Every preflight rule: what it checks, the result, and how it was verified |
| [docs/development.md](docs/development.md) | Tests, the kind scenarios, regenerating images and golden files, releasing |

## License

[Apache-2.0](LICENSE)
