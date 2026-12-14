#!/usr/bin/env bash
# Exercise only a disposable local container. No real provider credentials.
set -euo pipefail
image=${1:?image tag or digest required}
container=cti-test-${RANDOM}-$$
export CTI_MASTER_KEY=$(openssl rand -hex 32)
export CTI_SETUP_TOKEN=$(openssl rand -hex 32)
export E2E_PASSWORD=$(openssl rand -hex 24)
export E2E_SETUP_TOKEN="$CTI_SETUP_TOKEN"
docker run --detach --name "$container" --cap-drop ALL --security-opt no-new-privileges \
  --read-only --tmpfs /run/cti:uid=65532,gid=65532,mode=700,noexec,nosuid,size=8m \
  --tmpfs /data:uid=65532,gid=65532,mode=700,noexec,nosuid,size=128m \
  -e CTI_MASTER_KEY -e CTI_SETUP_TOKEN -p 127.0.0.1::8080 "$image" >/dev/null
trap 'docker rm -f "$container" >/dev/null' EXIT
export E2E_BASE_URL=http://$(docker port "$container" 8080/tcp)
curl -fsS --retry 12 --retry-delay 1 --retry-connrefused "$E2E_BASE_URL/healthz"
docker exec "$container" /manager health
docker exec "$container" /usr/local/bin/cloudflared --version
cd web
pnpm run e2e
