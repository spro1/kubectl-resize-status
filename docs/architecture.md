# Architecture

How `kubectl resize-status` turns Pod and Node objects into a state, a reason and a prediction.

- [Principles](#principles)
- [Where the data comes from](#where-the-data-comes-from)
- [State](#state)
- [Capacity](#capacity)
- [Preflight](#preflight)
- [Packages](#packages)
- [Kubernetes versions](#kubernetes-versions)
- [Scaling and permissions](#scaling-and-permissions)

## Principles

1. **Read-only.** The plugin only issues `get` and `list`. It never patches a pod and installs
   nothing in the cluster.
2. **Two layers, kept apart.** What the kubelet reported is passed through as it is. What the
   plugin worked out is labelled as an estimate. If they disagree, the kubelet wins and the output
   says that they disagree.
3. **Never parse kubelet messages.** Their wording changes between versions. Decisions use the
   condition `type` and `reason` only; the message is displayed and nothing else.
4. **Say what was not checked.** Where the Pod API cannot answer (kubelet settings, memory usage),
   the output carries a `?` line instead of a guess.
5. **Check claims against a real kubelet.** Every rule that predicts kubelet or API server
   behaviour is listed in [rules.md](rules.md) with how it was verified.

## Where the data comes from

| Field | Meaning |
|---|---|
| `spec.containers[*].resources` | Desired values |
| `status.containerStatuses[*].allocatedResources` | Requests the kubelet has admitted |
| `status.containerStatuses[*].resources` | Values applied to the running container |
| `status.conditions[type=PodResizePending]` | Reason `Deferred` or `Infeasible`, and a message |
| `status.conditions[type=PodResizeInProgress]` | Being applied; reason `Error` and a message if it failed |
| `metadata.generation`, `status.observedGeneration` | Whether the kubelet has seen the latest spec |
| `spec.resources`, `status.resources`, `status.allocatedResources` | The same three values for pod-level resources |
| `node.status.allocatable` | Node capacity available to pods |
| `node.status.nodeInfo.swap` | Whether the node has swap space |

Optional sources, used only by `preflight`:

| Source | Used for | When |
|---|---|---|
| `/apis/metrics.k8s.io/v1beta1/.../pods/NAME` | Current memory usage per container | A memory limit shrinks |
| `/api/v1/nodes/NAME/proxy/configz` | `cpuManagerPolicy`, `memoryManagerPolicy`, `memorySwap.swapBehavior` | `--check-kubelet` is given |

All of it goes through one interface, `collect.Source`, with two implementations: a live cluster
(client-go, paged lists) and a snapshot file (the output of `kubectl get pods,nodes -A -o yaml`).
The commands do not know which one they are reading, which is why `--from` works everywhere.

## State

`state.Of(pod)` is a pure function. The first matching row wins:

| State | Condition |
|---|---|
| `Error` | `PodResizeInProgress` is True with reason `Error` |
| `Pending` (`Deferred` or `Infeasible`) | `PodResizePending` is True |
| `InProgress` | `PodResizeInProgress` is True |
| `NotObserved` | `metadata.generation` is greater than `status.observedGeneration` |
| `Done` | None of the above |

```mermaid
stateDiagram-v2
  [*] --> NotObserved: spec changed
  NotObserved --> Pending: kubelet cannot admit it
  NotObserved --> InProgress: kubelet admitted it
  Pending --> InProgress: capacity freed (Deferred only)
  InProgress --> Error: applying failed
  InProgress --> Done: applied
  Error --> Done: a new request that can be applied
```

Details worth knowing:

- `Error` is checked before `Pending`, because a pod can carry both conditions.
- `NotObserved` is only reported when the kubelet publishes `observedGeneration`. If the field is
  0 (an unscheduled pod, or an older kubelet) the plugin does not guess, so a healthy pod is never
  listed as stuck.
- Each resizable value becomes one row with desired, allocated and applied side by side. Rows
  exist for regular containers, sidecars (restartable init containers) and pod-level resources.
  Plain init containers and ephemeral containers cannot be resized and get no rows.
- The applied value is only read from a running container.
- Applied values are read back from cgroups by the kubelet and can differ from the spec by
  rounding. Seen on v1.36: a pod-level cpu request of 300m reported as 284m. `explain` says so
  when nothing is pending.

## Capacity

For a `Deferred` resize the useful question is "how much is missing, and who has it".
`capacity.Check(pod, node, podsOnNode)` answers it per resource:

```
others = sum of what the kubelet has allocated to every other pod on the node
free   = node allocatable - others
lacks  = this pod's desired total request - free
```

**Other pods count by their allocation, not by their spec.** A pod whose own resize is still
Deferred holds its old size, not the size it asked for. This is how the kubelet admits a resize,
and it is not how the scheduler counts (the scheduler takes the largest of desired, allocated and
applied). The difference matters on a full node: with scheduler accounting, one large Deferred
request makes every later small resize look impossible, while the kubelet would accept it.

This was checked on kind v1.35: the plugin's `requested by other pods` figure equals the `used:`
value in the kubelet's message, for example `requested: 4000, used: 7000, capacity: 8000`.

If a pod reports no allocation (not started yet, or a kubelet that does not publish it), the
largest of desired and applied is used, which errs towards predicting Deferred.

Pod totals come from `k8s.io/component-helpers/resource.PodRequests`, the same helper the
scheduler and kubelet use, so init containers, sidecars, overhead and pod-level resources are
summed the standard way.

The holders shown are the pods on the node with the largest requests whose priority is not higher
than the pod being explained. The kubelet does not preempt for a resize; the list is there so a
person can decide what to move.

## Preflight

`preflight` builds the pod as it would look after the resize and runs `rules.Check` on the pair
(current, desired). The desired pod comes from flags (`rules.Apply`) or from a workload manifest
(`rules.FromTemplate`, containers matched by name).

Each rule returns a finding with a level. The verdict is the highest level found:

| Level | Mark | Verdict |
|---|---|---|
| OK | ✓ | ACCEPTED |
| Unknown | ? | ACCEPTED, as far as could be checked |
| Warn | ! | ACCEPTED, with warnings |
| Deferred | ✗ | DEFERRED |
| Refused | ✗ | REFUSED by the kubelet |
| Infeasible | ✗ | INFEASIBLE |
| Rejected | ✗ | REJECTED by the API server |

The rules themselves are in [rules.md](rules.md).

## Packages

```
cmd/kubectl-resize_status/   flags and wiring (cobra, cli-runtime)
pkg/collect/                 Source interface: live cluster or snapshot file
pkg/state/                   condition -> state, and the desired/allocated/applied rows
pkg/capacity/                what fits on a node, and who holds the rest
pkg/rules/                   preflight rules and the verdict
pkg/render/                  table, wide, json, yaml, explain and preflight output
```

```mermaid
flowchart TD
  main[cmd/kubectl-resize_status] --> collect
  main --> state
  main --> capacity
  main --> rules
  main --> render
  rules --> capacity
  rules --> collect
  render --> state
  render --> capacity
  render --> rules
```

`state`, `capacity` and `rules` take API objects and return plain values. They do no I/O, so they
are tested with objects built in the test, without a cluster. `render` is tested against golden
files. The behaviour of real kubelets is covered by `hack/e2e.sh` on kind.

Kubeconfig, context and namespace flags come from `cli-runtime`, so they behave exactly as they do
in kubectl, including `--as` for impersonation.

## Kubernetes versions

| Version | What changes for this plugin |
|---|---|
| below v1.33 | The resize conditions do not exist. The plugin prints a warning and finds nothing |
| v1.33, v1.34 | Supported in principle (same conditions), not tested |
| v1.35 | Tested. A request above node allocatable stays `Pending` / `Infeasible` |
| v1.36 | Tested. The API server rejects a request above node allocatable outright, so that case never reaches the kubelet. Pod-level resource resize is beta and works |

Other behaviour observed on real clusters:

- **Memory limit below usage (v1.35, v1.36).** The condition is `PodResizeInProgress` at first and
  gets reason `Error` shortly after, with a message naming the usage. The pod is listed as
  `InProgress`, then `Error`.
- **Static CPU manager (v1.35).** Every resize of a Guaranteed pod is `Infeasible`, whether or not
  the pod holds exclusive CPUs and whichever resource changes.
- **Deferred resizes complete by themselves.** After the pod holding the capacity was deleted,
  the Deferred resize was applied without any further request.

## Scaling and permissions

- Pods are listed in pages of 500 and processed as they arrive; the list command keeps only pods
  with an unfinished resize.
- `--node` is sent to the API server as a field selector on `spec.nodeName`.
- `explain` and `preflight` list the pods of one node across all namespaces to compute capacity.
  Without that permission, or without `get` on nodes, the capacity section is replaced by a line
  that says what was denied; the rest of the output is unaffected.
- `preflight -f` lists the workload's namespace and filters by selector in the client.

Not measured yet: behaviour on clusters with very many pods.
