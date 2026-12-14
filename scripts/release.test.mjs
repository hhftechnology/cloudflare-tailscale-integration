import test from "node:test";
import assert from "node:assert/strict";
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { isDevMerge, nextVersion, release } from "./release.mjs";

const head = "a".repeat(40),
  before = "b".repeat(40),
  dev = "c".repeat(40);
const repo = "example/manager";
const env = {
  GITHUB_EVENT_NAME: "push",
  GITHUB_REF: "refs/heads/main",
  GITHUB_SHA: head,
  BEFORE_SHA: before,
  GITHUB_REPOSITORY: repo,
};
const branch = (ref) => ({ ref, repo: { full_name: repo } });
const pr = {
  merged_at: "2026-01-01",
  merge_commit_sha: head,
  base: branch("main"),
  head: { ...branch("dev"), sha: dev },
};
const args = {
  repo,
  head,
  before,
  dev,
  parents: [before],
  subject: "squashed",
  pulls: [pr],
};
test("first release and numeric patch increments", () => {
  assert.equal(nextVersion([]), "v0.1.0");
  assert.equal(
    nextVersion(["v0.1.0", "v0.1.2", "v0.1.10", "v1.0.0-rc.1", "dev"]),
    "v0.1.11",
  );
  assert.equal(nextVersion(["v2.1.0", "v1.99.99"]), "v2.1.1");
});
test("same-repository PR supports merge, squash and rebase", () => {
  assert.ok(isDevMerge(args));
  assert.ok(isDevMerge({ ...args, dev: "" }));
  assert.ok(isDevMerge({ ...args, parents: [before, dev] }));
  for (const change of [
    { merged_at: null },
    { merge_commit_sha: before },
    { head: branch("feature") },
    { head: { ref: "dev", repo: { full_name: "fork/manager" } } },
  ]) {
    assert.equal(isDevMerge({ ...args, pulls: [{ ...pr, ...change }] }), false);
  }
});
test("CLI merges require dev ancestry, unrelated pushes are ignored", () => {
  const cli = { ...args, pulls: [] };
  assert.ok(isDevMerge({ ...cli, parents: [before, dev] }));
  assert.ok(isDevMerge({ ...cli, dev: head }));
  assert.equal(isDevMerge(cli), false);
  const after = {
    ...cli,
    subject: "Merge branch 'dev'",
    parents: [before, "d".repeat(40)],
  };
  assert.ok(isDevMerge({ ...after, onDev: () => true }));
  assert.equal(isDevMerge({ ...after, onDev: () => false }), false);
});
test("dev pushes and PR validation never call the release API", () => {
  const fail = () => assert.fail("unexpected command");
  release({ ...env, GITHUB_EVENT_NAME: "pull_request" }, fail);
  release({ ...env, GITHUB_EVENT_NAME: "workflow_dispatch" }, fail);
  release({ ...env, GITHUB_EVENT_NAME: "schedule" }, fail);
  release({ ...env, GITHUB_REF: "refs/heads/dev" }, fail);
});
function fake(initial = []) {
  const calls = [];
  let releases = [...initial];
  const run = (file, ...args) => {
    const [verb, sub, tag] = args;
    if (file === "git") {
      if (verb === "show")
        return sub === "-s" && args[2] === "--format=%P" ? before : "merge";
      const v = {
        "rev-parse": head,
        "for-each-ref": dev,
        tag: "",
        "merge-base": before,
        "rev-list": before,
        log: head + " Add route (@person)",
      }[verb];
      if (v === undefined) throw Error("unexpected git call");
      return v;
    }
    if (verb === "api")
      return JSON.stringify([args.at(-1).includes("pulls?") ? [pr] : releases]);
    calls.push(sub);
    if (sub === "create") {
      assert.equal(args[args.indexOf("--target") + 1], head);
      assert.ok(args.includes("--draft"));
      releases.unshift({
        draft: true,
        tag_name: tag,
        target_commitish: head,
        body: readFileSync(args.at(-1), "utf8"),
      });
    }
    if (sub === "upload") {
      const manifest = JSON.parse(readFileSync(args[4], "utf8"));
      assert.equal(manifest.manager, tag.slice(1));
      assert.equal(manifest.revision, dev);
      assert.match(manifest.cloudflared, /^\d+\.\d+\.\d+$/);
      const md = readFileSync(args[3], "utf8");
      assert.ok(md.includes("Add route"));
      assert.ok(md.includes(tag));
      assert.ok(!md.includes("@person"));
      if (initial.length) assert.ok(md.includes("Prior notes"));
    }
    if (sub === "edit") releases[0].draft = false;
    return "";
  };
  return { run, calls };
}
test("publishes only after attaching the changelog and skips reruns", () => {
  const { run, calls } = fake();
  assert.match(release(env, run), /v0\.1\.0$/);
  assert.match(release(env, run), /Already published/);
  assert.deepEqual(calls, ["create", "upload", "edit"]);
});
test("preserves previous notes and resumes a failed upload", () => {
  const { run, calls } = fake([
    { tag_name: "v0.1.9", body: "Prior notes", published_at: "2026-01-01" },
  ]);
  assert.throws(
    () =>
      release(env, (...cmd) => {
        if (cmd[2] === "upload") throw Error("interrupted");
        return run(...cmd);
      }),
    /interrupted/,
  );
  assert.match(release(env, run), /v0\.1\.10$/);
  assert.deepEqual(calls, ["create", "upload", "edit"]);
});

function buildFixture(failure, tag = "v0.1.0", history = []) {
  const { run: base, calls } = fake(history);
  const refs = new Map();
  const run = (file, ...args) => {
    if (file === "gh" && args[0] === "api" && args[1].includes("/git/commits/"))
      return failure === "tree" ? before : head;
    if (file === "gh" && args[0] === "run") {
      if (args[1] === "list") {
        assert.ok(args.includes(dev));
        return failure === "build" ? "" : "177";
      }
      for (const part of ["manager", "agent", "worker"]) {
        const dir = join(args.at(-1), "digest-" + part);
        mkdirSync(dir);
        const digest =
          failure === "artifact" && part === "worker"
            ? "bad"
            : "sha256:" + "d".repeat(64);
        const built =
          failure === "version" && part === "worker" ? "v0.0.9" : tag;
        writeFileSync(
          join(dir, part + ".digest"),
          [part, digest, built].join(" "),
        );
      }
      return "";
    }
    if (file === "docker") {
      if (args[2] === "create") {
        assert.ok(!calls.includes("edit"));
        refs.set(args[4], args[5].split("@")[1]);
        return "";
      }
      return (
        "Digest:    " + (failure === "registry" ? "bad" : refs.get(args.at(-1)))
      );
    }
    return base(file, ...args);
  };
  return { run, refs, calls };
}
test("promotes the dev indexes, preserves rollback and moves latest before publishing", () => {
  const { run, refs, calls } = buildFixture();
  release({ ...env, PROMOTE_IMAGES: "true" }, run);
  for (const image of [repo, "ghcr.io/" + repo]) {
    assert.ok(refs.get(image + ":legacy").startsWith("sha256:e2499c54"));
    for (const suffix of ["", "-worker", "-agent"]) {
      for (const alias of ["v0.1.0", "latest", "stable"])
        assert.equal(
          refs.get(image + ":" + alias + suffix),
          "sha256:" + "d".repeat(64),
        );
    }
  }
  assert.deepEqual(calls, ["create", "upload", "edit"]);
});
test("one component merge advances all three images once, even when retried", () => {
  const { run, refs, calls } = buildFixture(null, "v0.1.10", [
    { tag_name: "v0.1.9", body: "Prior notes", published_at: "2026-01-01" },
  ]);
  const promote = { ...env, PROMOTE_IMAGES: "true" };
  assert.match(release(promote, run), /v0\.1\.10$/);
  assert.match(release(promote, run), /Already published v0\.1\.10/);
  for (const suffix of ["", "-agent", "-worker"]) {
    assert.ok(refs.has(repo + ":v0.1.10" + suffix));
    assert.equal(
      refs.get(repo + ":latest" + suffix),
      refs.get(repo + ":v0.1.10" + suffix),
    );
  }
  assert.deepEqual(calls, ["create", "upload", "edit"]);
});
for (const failure of ["tree", "build", "artifact", "registry", "version"]) {
  test("blocks publication on invalid " + failure, () => {
    const { run, refs, calls } = buildFixture(failure);
    assert.throws(
      () => release({ ...env, PROMOTE_IMAGES: "true" }, run),
      /differ|dev image build|Invalid image|Unexpected index|version mismatch/,
    );
    assert.ok(!calls.includes("edit"));
    assert.ok(!refs.has(repo + ":latest"));
  });
}
