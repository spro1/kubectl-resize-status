# Preflight rules

Every check `kubectl resize-status preflight` runs, what it concludes, and how that conclusion was
verified. The code is in [`pkg/rules/rules.go`](../pkg/rules/rules.go); each row has a case in
[`rules_test.go`](../pkg/rules/rules_test.go).

"Verified" means the resize was actually requested on a kind cluster and the API server or kubelet
answered as predicted. "Unit test only" means the rule follows the Kubernetes documentation but
has not been reproduced on a cluster yet.

## Rejected by the API server

The request itself is refused; the pod does not change.

| Rule | Finding | Verified |
|---|---|---|
| A resource other than cpu or memory changes | Only cpu and memory can be resized in place | Unit test only |
| The QoS class would change | QoS class is fixed at pod creation | v1.35, v1.36. API server: `Pod QOS Class may not change as a result of resizing` |
| A request or limit is removed | A value cannot be removed once set | v1.35. API server: `resource limits cannot be removed` |
| A request ends up above its limit | Request exceeds its limit | v1.35. API server: `must be less than or equal to memory limit` |
| The target is a non-restartable init container | Only sidecars and regular containers can be resized | v1.35. API server: `resources for non-sidecar init containers are immutable` |
| The target is an ephemeral container | Ephemeral containers cannot be resized | Unit test only |
| The pod runs on Windows | Windows pods do not support in-place resize | Unit test only |
| `resizePolicy: RestartContainer` on a pod with `restartPolicy: Never` | Not allowed together | Unit test only |

QoS is computed with the same helper kubectl uses, so pod-level resources count: a pod that is
Guaranteed through `spec.resources` alone was handled correctly on v1.36.

## Infeasible

The kubelet will never apply it on this node.

| Rule | Finding | Verified |
|---|---|---|
| The pod's total request exceeds node allocatable | Can never fit on this node | v1.35: `Pending` / `Infeasible`. v1.36: the API server rejects it instead, `node didn't have enough allocatable resources` |
| Guaranteed pod on a node with `cpuManagerPolicy: static` | Any resize is Infeasible | v1.35. Kubelet: `Resize is infeasible for Guaranteed Pods alongside CPU Manager policy "static"`. Applies to pods with fractional CPUs too |
| Guaranteed pod on a node with `memoryManagerPolicy: Static` | Any resize is Infeasible | Unit test only |

The two manager rules need `--check-kubelet`. Without it a Guaranteed pod gets a `?` line saying
the kubelet configuration was not checked.

## Refused

The API server accepts the request, the kubelet does not apply it.

| Rule | Finding | Verified |
|---|---|---|
| A memory limit shrinks below the container's current usage (policy `NotRequired`) | The kubelet refuses a limit below current usage | v1.35, v1.36. The pod stays `InProgress`, then gets reason `Error`: `cannot decrease memory limits ... below current usage` |

Usage comes from the Metrics API. Without it (not installed, or no permission) the rule becomes a
warning that usage was not checked.

The baseline is the limit the container runs with now, not the spec. If an earlier shrink is still
unapplied, the spec already holds a lower number, and comparing against it would hide the shrink.

## Deferred

| Rule | Finding | Verified |
|---|---|---|
| The request fits node allocatable but other pods hold the capacity | The node lacks N; the largest holders are listed | v1.35, v1.36. Kubelet: `Node didn't have enough resource`. The resize was applied by itself once the holder was deleted |

Only checked for a resource whose total request grows. See
[architecture.md](architecture.md#capacity) for how other pods are counted.

## Warnings and notes

These do not change the verdict from ACCEPTED.

| Rule | Finding | Verified |
|---|---|---|
| The changed resource has `resizePolicy: RestartContainer` | The container will restart | v1.35. `restartCount` went from 0 to 1 when the resize was applied |
| A memory limit shrinks and usage is unknown | Refused if usage is above the new limit | See Refused |
| Burstable pod, memory changes without `RestartContainer`, node kubelet uses `LimitedSwap` | Memory may only be resizable with `RestartContainer` | Unit test only |

## Not checked

Shown with `?`. The verdict becomes "ACCEPTED, as far as could be checked".

| Situation | What is missing |
|---|---|
| Guaranteed pod, no `--check-kubelet` | CPU manager and Memory manager policy |
| Node reports swap space, memory changes, no `--check-kubelet` | The kubelet's swap behaviour. Swap space alone means nothing: the default is `NoSwap` |
| No access to the node or to pods cluster-wide | Node capacity |
| The pod is not assigned to a node | All node checks |

## What preflight does not know

- Admission webhooks, LimitRange and ResourceQuota. A resize that passes here can still be denied
  by them.
- Changes between the check and the request. The answer describes the cluster at that moment.
- With `-f`, only resources are compared. A workload controller rolls its pods when the template
  changes, so `-f` answers "could the running pods take these sizes in place", which is the
  question when an operator or VPA applies the template's sizes through the resize subresource.
