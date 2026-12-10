#!/usr/bin/env bash
# Run on Linux with Docker. All prune targets live inside a new disposable daemon.
set -euo pipefail

root=$(cd "$(dirname "$0")/.." && pwd)
cd "$root"
fixture=$(mktemp -d)
marker=$(basename "$fixture" | tr '[:upper:].' '[:lower:]-')
daemon="sdk-prune-$marker"
cleanup() {
  docker rm -fv "$daemon" >/dev/null 2>&1 || true
  rm -rf -- "$fixture"
}
trap cleanup EXIT
go build -o "$fixture/dm" .
docker run -d --privileged --name "$daemon" -e DOCKER_TLS_CERTDIR= \
  -v "$fixture:/fixture" docker:29-dind dockerd --host unix:///fixture/prune.sock \
  --label "dm.prune.fixture=$marker" --storage-driver=vfs >/dev/null
target="unix://$fixture/prune.sock"
for _ in {1..40}; do
  if docker exec "$daemon" test -S /fixture/prune.sock; then
    docker exec "$daemon" chown "$(id -u):$(id -g)" /fixture/prune.sock
    if docker --host "$target" info >/dev/null 2>&1; then break; fi
  fi
  sleep 1
done
docker --host "$target" info >/dev/null || { docker logs "$daemon"; exit 1; }
docker pull busybox:1.36 >/dev/null
docker image save busybox:1.36 | docker --host "$target" image load
mkdir "$fixture/context"
printf 'prune cache fixture\n' > "$fixture/context/content"
printf 'FROM scratch\nCOPY content /content\n' > "$fixture/context/Dockerfile"
DOCKER_HOST="$target" DOCKER_BUILDKIT=1 BUILDX_BUILDER=default docker build \
  --provenance=false -t "sdk-prune-cache:$marker" "$fixture/context"
cd "$root/sdk"
DM_TEST_PRUNE_ENGINE="$target" DM_TEST_PRUNE_MARKER="$marker" DM_TEST_PRUNE_CLI="$fixture/dm" \
  go test -v -count=1 -run '^TestDisposableEnginePrune$' ./prune
