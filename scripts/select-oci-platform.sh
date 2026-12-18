#!/usr/bin/env bash
set -euo pipefail
layout=${1:?OCI layout required}
arch=${2:?architecture required}
[[ "$arch" == amd64 || "$arch" == arm64 ]]
index="$layout/original-index.json"

# Buildx may wrap the multi-platform index in a top-level reference.
if jq -e '(.manifests | length) == 1 and
  .manifests[0].mediaType == "application/vnd.oci.image.index.v1+json"' "$index" >/dev/null; then
  digest=$(jq -er '.manifests[0].digest | select(test("^sha256:[0-9a-f]{64}$"))' "$index")
  index="$layout/blobs/sha256/${digest#sha256:}"
  actual=$(sha256sum "$index")
  [[ "${actual%% *}" == "${digest#sha256:}" ]]
fi

temporary=$(mktemp "$layout/index.XXXXXX")
trap 'rm -f "$temporary"' EXIT
jq -e --arg arch "$arch" '
  .manifests |= map(select(
    .mediaType == "application/vnd.oci.image.manifest.v1+json" and
    .platform.os == "linux" and .platform.architecture == $arch))
  | if (.manifests | length) == 1 then . else error("expected one linux/" + $arch + " manifest") end
' "$index" > "$temporary"
mv "$temporary" "$layout/index.json"
