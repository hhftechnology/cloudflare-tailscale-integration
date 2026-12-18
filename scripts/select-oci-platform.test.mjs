import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { createHash } from "node:crypto";
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test } from "node:test";
import { fileURLToPath } from "node:url";

const script = fileURLToPath(new URL("./select-oci-platform.sh", import.meta.url));
const indexType = "application/vnd.oci.image.index.v1+json";

function manifest(architecture, digit) {
  return {
    mediaType: "application/vnd.oci.image.manifest.v1+json",
    digest: "sha256:" + digit.repeat(64),
    platform: { os: architecture === "unknown" ? "unknown" : "linux", architecture },
  };
}

function fixture(t, manifests) {
  const layout = mkdtempSync(join(tmpdir(), "cti-oci-"));
  t.after(() => rmSync(layout, { recursive: true, force: true }));
  const inner = JSON.stringify({ schemaVersion: 2, mediaType: indexType, manifests });
  const hash = createHash("sha256").update(inner).digest("hex");
  const digest = "sha256:" + hash;
  const blobs = join(layout, "blobs", "sha256");
  mkdirSync(blobs, { recursive: true });
  const blob = join(blobs, hash);
  writeFileSync(blob, inner);
  const root = join(layout, "index.json");
  writeFileSync(root, JSON.stringify({
    schemaVersion: 2,
    manifests: ["docker.io/example/worker:dev", "ghcr.io/example/worker:dev"].map((name) => ({
      mediaType: indexType,
      digest,
      annotations: { "org.opencontainers.image.ref.name": name },
    })),
  }));
  const scan = (arch, ref = digest) => spawnSync("bash", [script, layout, arch, ref], { encoding: "utf8" });
  return { blob, root, scan };
}

test("selects each image by the Buildx digest despite duplicate tag references and attestations", (t) => {
  const amd = manifest("amd64", "a");
  const arm = manifest("arm64", "b");
  const { root, scan } = fixture(t, [arm, manifest("unknown", "c"), amd]);
  for (const expected of [amd, arm]) {
    const result = scan(expected.platform.architecture);
    assert.equal(result.status, 0, result.stderr);
    assert.deepEqual(JSON.parse(readFileSync(root, "utf8")).manifests, [expected]);
  }
});

test("rejects missing and ambiguous platforms without rewriting the layout", (t) => {
  for (const entries of [[manifest("amd64", "a")], [manifest("arm64", "b"), manifest("arm64", "c")]]) {
    const { root, scan } = fixture(t, entries);
    const original = readFileSync(root, "utf8");
    assert.notEqual(scan("arm64").status, 0);
    assert.equal(readFileSync(root, "utf8"), original);
  }
});

test("rejects unexpected digests and corrupted index content", (t) => {
  const { blob, root, scan } = fixture(t, [manifest("amd64", "a")]);
  const original = readFileSync(root, "utf8");
  assert.notEqual(scan("amd64", "sha256:../../unexpected").status, 0);
  writeFileSync(blob, readFileSync(blob, "utf8") + " ");
  const result = scan("amd64");
  assert.notEqual(result.status, 0);
  assert.match(result.stderr, /digest does not match/);
  assert.equal(readFileSync(root, "utf8"), original);
});
