#!/usr/bin/env bash
# Builds the release archives for the six krew platforms and the krew manifest into dist/.
# Usage: hack/release.sh v0.3.0
set -euo pipefail
cd "$(dirname "$0")/.."

VERSION=${1:?usage: hack/release.sh vX.Y.Z}
[[ $VERSION =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]] || { echo "version must look like v1.2.3" >&2; exit 1; }
REPO=https://github.com/spro1/kubectl-resize-status
MANIFEST=dist/resize-status.yaml

rm -rf dist
mkdir -p dist
cat > "$MANIFEST" <<EOF
apiVersion: krew.googlecontainertools.github.com/v1alpha2
kind: Plugin
metadata:
  name: resize-status
spec:
  version: $VERSION
  homepage: $REPO
  shortDescription: Show why an in-place pod resize is not applied
  description: |
    Lists pods whose in-place resize (PodResizePending, PodResizeInProgress)
    has not been applied, and explains where it is stuck: desired, allocated
    and applied values side by side, how much the node lacks and which pods
    hold that capacity. "preflight" predicts whether a resize would be
    accepted, deferred or infeasible before it is requested.

    Read-only: it never resizes anything and installs nothing in the cluster.
    Needs Kubernetes v1.33 or newer.
  caveats: |
    The node capacity estimate needs "get nodes" and cluster-wide "list pods".
    Without them that part of the output is skipped.
  platforms:
EOF

for target in linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64 windows/arm64; do
  os=${target%/*} arch=${target#*/} bin=kubectl-resize_status
  [ "$os" = windows ] && bin+=.exe
  work=$(mktemp -d)
  CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -trimpath -ldflags "-s -w -X main.version=$VERSION" \
    -o "$work/$bin" ./cmd/kubectl-resize_status
  cp LICENSE "$work/"
  archive=kubectl-resize_status_${os}_${arch}.tar.gz
  tar -czf "dist/$archive" -C "$work" "$bin" LICENSE
  rm -rf "$work"
  cat >> "$MANIFEST" <<EOF
  - selector:
      matchLabels:
        os: $os
        arch: $arch
    uri: $REPO/releases/download/$VERSION/$archive
    sha256: $(shasum -a 256 "dist/$archive" | cut -d' ' -f1)
    bin: $bin
EOF
done

ls -1 dist
