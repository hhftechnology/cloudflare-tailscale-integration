#!/usr/bin/env bash
# Build agent & worker targets locally as cti-agent:check and cti-worker:check
# first. Pass the daemon socket's group ID as DOCKER_SOCKET_GID.
set -euo pipefail
cd "$(dirname "$0")/.."
: "${DOCKER_SOCKET_GID:?Set DOCKER_SOCKET_GID to the socket group on the Docker host}"
docker_cmd() { "${DOCKER_BIN:-docker}" --context "${DOCKER_CONTEXT:-kiri}" "$@"; }
worker=$(docker_cmd image inspect --format '{{.ID}}' "${WORKER_IMAGE:-cti-worker:check}" | tr -d '\r')
agent=$(docker_cmd image inspect --format '{{.ID}}' "${AGENT_IMAGE:-cti-agent:check}" | tr -d '\r')
[[ $agent =~ ^sha256:[a-f0-9]{64}$ && $worker =~ ^sha256:[a-f0-9]{64}$ ]]
tmp=$(mktemp -d)
id="ctitest-$(od -An -N8 -tx1 /dev/urandom | tr -d ' ')"
label="cti.fixture=$id"
echo "Worker integration fixture $id"
cleanup(){
  result=$?
  set +e
  rm -f "$tmp/probe"
  rmdir "$tmp"
  for filter in "$label" "cti.worker=$id-red" "cti.worker=$id-blue"; do
    for cid in $(docker_cmd ps -aq --no-trunc --filter "label=$filter" | tr -d '\r'); do
      if ((result)); then
        docker_cmd inspect --format '{{.Name}} {{.State.Status}} {{.State.Error}}' "$cid"
        docker_cmd logs --tail 8 "$cid" 2>&1
      fi
      docker_cmd rm -f "$cid" >/dev/null || result=1
    done
    for volume in $(docker_cmd volume ls -q --filter "label=$filter" | tr -d '\r'); do
      docker_cmd volume rm "$volume" >/dev/null || result=1
    done
  done
  for network in $(docker_cmd network ls -q --no-trunc --filter "label=$label" | tr -d '\r'); do
    docker_cmd network rm "$network" >/dev/null || result=1
  done
  exit "$result"
}
trap cleanup EXIT
CGO_ENABLED=0 GOOS=linux GOARCH="${TARGETARCH:-amd64}" go test -mod=readonly -tags worker_e2e -c -o "$tmp/probe" ./internal/advanced
docker_cmd network create --internal --label "$label" "$id" >/dev/null
docker_cmd volume create --label "$label" "$id-control" >/dev/null
docker_cmd volume create --label "$label" "$id-registry" >/dev/null
docker_cmd run -d --pull never --network none --label "$label" --name "$id-agent" \
  --read-only --cap-drop ALL --security-opt no-new-privileges --group-add "$DOCKER_SOCKET_GID" \
  -v /var/run/docker.sock:/var/run/docker.sock -v "$id-control:/run/control" -v "$id-registry:/data" \
  -e "CTI_WORKER_NETWORK=$id" -e "CTI_WORKER_IMAGE=$worker" -e CTI_TS_CONTROL_URL=http://fixture:8080 "$agent" >/dev/null
docker_cmd create --pull never --network "$id" --network-alias fixture --label "$label" --name "$id-fixture" \
  --cap-drop ALL --security-opt no-new-privileges --user 65532:65532 \
  -v "$id-control:/run/control:ro" -e "CTI_FIXTURE_ID=$id" -e TS_NO_LOGS_NO_SUPPORT=true \
  --entrypoint /probe "$worker" -test.v -test.run '^TestWorkerContainers$' -test.timeout 200s >/dev/null
tar -C "$tmp" -cf - probe | docker_cmd cp - "$id-fixture:/"
docker_cmd start -a "$id-fixture"
[[ $(docker_cmd inspect --format '{{.State.ExitCode}}' "$id-fixture" | tr -d '\r') == 0 ]]
