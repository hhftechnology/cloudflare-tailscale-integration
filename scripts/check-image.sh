#!/usr/bin/env bash
# Exercise only a disposable local container. No real provider credentials.
set -euo pipefail
image=${1:?image tag or digest required}
container=cti-test-${RANDOM}-$$
export CTI_MASTER_KEY CTI_SETUP_TOKEN E2E_PASSWORD E2E_BASE_URL
CTI_MASTER_KEY=$(openssl rand -hex 32)
CTI_SETUP_TOKEN=$(openssl rand -hex 32)
E2E_PASSWORD=$(openssl rand -hex 24)
export E2E_SETUP_TOKEN="$CTI_SETUP_TOKEN"
extra=()
tests=()
if [[ ${2:-} == --migration ]]; then
  extra=(-e ENABLE_TAILSCALE=true -e "TARGET_PORTS=8100,8101" -e TAILSCALE_ACCEPT_DNS=false)
  export E2E_MIGRATION=1
  tests=(migration.e2e.ts)
fi
docker run --detach --name "$container" "${extra[@]}" --cap-drop ALL --security-opt no-new-privileges \
  --read-only --tmpfs /run/cti:uid=65532,gid=65532,mode=700,noexec,nosuid,size=8m \
  --tmpfs /data:uid=65532,gid=65532,mode=700,noexec,nosuid,size=128m \
  -e CTI_MASTER_KEY -e CTI_SETUP_TOKEN -e CTI_UPDATE_CHECKS=off -p 127.0.0.1::8080 "$image" >/dev/null
trap 'docker rm -f "$container" >/dev/null' EXIT
E2E_BASE_URL=http://$(docker port "$container" 8080/tcp)
curl -fsS --retry 12 --retry-delay 1 --retry-connrefused "$E2E_BASE_URL/healthz"
docker exec "$container" /manager health
docker exec "$container" /usr/local/bin/cloudflared --version
cd web
pnpm run e2e "${tests[@]}"
