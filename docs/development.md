# Development

## Build and run

```sh
go build -o bin/kubectl-resize_status ./cmd/kubectl-resize_status
bin/kubectl-resize_status -A                      # against your current context
bin/kubectl-resize_status --from pkg/collect/testdata/snapshot.yaml   # no cluster needed
```

Put the binary on your `PATH` to call it as `kubectl resize-status`.

## Tests

| Layer | Command | What it covers |
|---|---|---|
| Unit | `go test ./...` | State classification, capacity arithmetic, every preflight rule, the snapshot loader |
| Golden | `go test ./pkg/render` | Exact output of list (table, wide, json, yaml), explain and preflight |
| Cluster | `hack/e2e.sh` | Real kubelet behaviour on kind |

CI runs gofmt, `go vet`, the unit and golden tests, and the release build on every push and pull
request. The cluster scenarios run locally.

### Golden files

After an intended output change:

```sh
go test ./pkg/render -update
git diff pkg/render/testdata    # review before committing
```

### Cluster scenarios

`hack/e2e.sh` needs Docker and [kind](https://kind.sigs.k8s.io/). It creates a cluster, fills the
node, and requests three resizes: one that must be Deferred, one beyond the node, and a memory
limit below current usage. Before each request it runs `preflight` with the same values, so the
script checks the prediction and then the reality.

```sh
hack/e2e.sh                              # kind v1.35, cluster deleted afterwards
KEEP=1 hack/e2e.sh                       # keep the cluster to look around
IMAGE=kindest/node:v1.36.4 hack/e2e.sh   # another Kubernetes version
```

The script knows that from v1.36 the API server rejects the request beyond the node instead of
leaving it Infeasible.

Things that were checked by hand and are not in the script: the static CPU manager (needs a kind
config with a `KubeletConfiguration` patch), the Metrics API comparison (needs metrics-server),
pod-level resources (v1.36), and a user with only `get`/`list` on pods.

## Adding a preflight rule

1. Add the check to `Check` in `pkg/rules/rules.go`. Choose the level by what would really
   happen: `Rejected` if the API server refuses, `Infeasible`, `Refused` or `Deferred` if the
   kubelet does not apply it, `Warn` if it applies with a side effect, `Unknown` if the answer
   needs data the plugin does not have.
2. Add a case to the table in `pkg/rules/rules_test.go`.
3. Reproduce it on a cluster if you can, and record the result in [rules.md](rules.md). If you
   cannot, write "Unit test only" there.

Do not read the kubelet's message to decide anything. Use the condition type and reason.

## README images

The images in `docs/images/` are rendered from captured plugin output, not typed by hand:

```sh
kubectl resize-status -A > list.txt
hack/term-svg.py docs/images/list.svg 'kubectl resize-status -A' list.txt
```

## Releasing

```sh
git tag v0.5.0 && git push origin v0.5.0
```

The release workflow tests, builds archives for six platforms with `hack/release.sh`, attaches
them to the GitHub release, and writes `plugins/resize-status.yaml` on `main` with the new version
and checksums. That file is the krew manifest, so `kubectl krew upgrade` picks the release up.

To check a manifest the way krew-index does:

```sh
go run sigs.k8s.io/krew/cmd/validate-krew-manifest@latest -manifest plugins/resize-status.yaml
```
