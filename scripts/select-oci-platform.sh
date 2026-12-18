#!/usr/bin/env bash
set -euo pipefail
layout=${1:?OCI layout required}
arch=${2:?architecture required}
digest=${3:?Buildx image index digest required}
[[ "$arch" == amd64 || "$arch" == arm64 ]]
[[ "$digest" =~ ^sha256:[a-f0-9]{64}$ ]]

# Buildx can emit several tagged references in index.json. Read the
# immutable image index from this build, not the outer tag catalog.
index="$layout/blobs/sha256/${digest#sha256:}"
actual=$(sha256sum "$index")
if [[ "${actual%% *}" != "${digest#sha256:}" ]]; then
  echo "OCI image index digest does not match Buildx output" >&2
  exit 1
fi

temporary=$(mktemp "$layout/index.XXXXXX")
trap 'rm -f "$temporary"' EXIT
jq -e --arg arch "$arch" '
  .manifests |= map(select(
    .mediaType == "application/vnd.oci.image.manifest.v1+json" and
    .platform.os == "linux" and .platform.architecture == $arch and
    (.digest | test("^sha256:[0-9a-f]{64}$"))))
  | if (.manifests | length) == 1 then . else error("expected one linux/" + $arch + " manifest") end
' "$index" > "$temporary"
echo "Selected linux/$arch manifest $(jq -r '.manifests[0].digest' "$temporary") from $digest"
chmod 0644 "$temporary"
mv "$temporary" "$layout/index.json"
