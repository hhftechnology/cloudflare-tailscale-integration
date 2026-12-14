import { execFileSync } from "node:child_process";
import {
  mkdtempSync,
  writeFileSync,
  appendFileSync,
  readFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { pathToFileURL } from "node:url";

const semver = /^v(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)$/;
const sha = /^[0-9a-f]{40}$/;

export function nextVersion(tags) {
  const versions = tags
    .filter((t) => semver.test(t))
    .map((t) => t.slice(1).split(".").map(Number));
  versions.sort(([a, b, c], [x, y, z]) => x - a || y - b || z - c);
  if (!versions.length) return "v0.1.0";
  const [major, minor, patch] = versions[0];
  return "v" + major + "." + minor + "." + (patch + 1);
}

export function isDevMerge({
  pulls,
  repo,
  head,
  before,
  parents,
  dev,
  subject,
  onDev,
}) {
  const merged = pulls.filter(
    (p) =>
      p.merged_at &&
      p.base?.ref === "main" &&
      p.base.repo?.full_name === repo &&
      p.merge_commit_sha === head,
  );
  if (merged.length)
    return merged.some(
      (p) => p.head?.repo?.full_name === repo && p.head.ref === "dev",
    );
  // A CLI merge can have no associated PR. Require proof from the dev ref.
  if (!dev) return false;
  if (head === dev) return true;
  return (
    parents.length === 2 &&
    parents[0] === before &&
    (parents[1] === dev ||
      (/^Merge (?:remote-tracking )?branch '(?:origin\/)?dev'(?: |$)/.test(
        subject,
      ) &&
        onDev(parents[1])))
  );
}

function command(file, ...args) {
  return execFileSync(file, args, {
    encoding: "utf8",
    maxBuffer: 32 * 1024 * 1024,
  }).trim();
}

function candidates({ repo, head, source, tag, dir }, run) {
  if (!sha.test(source) || !semver.test(tag)) throw Error("Invalid candidate");
  const tree = run(
    "gh",
    "api",
    "repos/" + repo + "/git/commits/" + source,
    "--jq",
    ".tree.sha",
  );
  if (tree !== run("git", "rev-parse", head + "^{tree}"))
    throw Error("Merged files differ from the dev build");
  const id = run(
    "gh",
    "run",
    "list",
    "--workflow",
    "main.yml",
    "--branch",
    "dev",
    "--commit",
    source,
    "--status",
    "success",
    "--json",
    "databaseId,event",
    "--jq",
    '[.[] | select(.event == "push")][0].databaseId',
  );
  if (!/^\d+$/.test(id))
    throw Error("Wait for the dev image build to pass, then rerun this job");
  run("gh", "run", "download", id, "--pattern", "digest-*", "--dir", dir);
  const targets = [];
  for (const component of ["agent", "worker", "manager"]) {
    const data = readFileSync(
      join(dir, "digest-" + component, component + ".digest"),
      "utf8",
    );
    const [name, digest, builtVersion] = data.trim().split(" ");
    if (builtVersion !== tag)
      throw Error(
        "Candidate version mismatch. Rebuild dev with current release tags.",
      );
    if (name !== component || !/^sha256:[a-f0-9]{64}$/.test(digest))
      throw Error("Invalid image digest for " + component);
    const suffix = component === "manager" ? "" : "-" + component;
    for (const image of [repo, "ghcr.io/" + repo]) {
      const ref = image + "@" + digest;
      run("docker", "buildx", "imagetools", "inspect", ref);
      targets.push({ image, ref, suffix, digest });
    }
  }
  return targets;
}

function promote(repo, tag, targets, run) {
  // Keep the last shell-based image reachable on both registries before
  // replacing latest. The digest was identical on Docker Hub and GHCR.
  if (tag === "v0.1.0") {
    const legacy =
      "sha256:e2499c54b55bde48c0b4ec87af9c7da64bb5ee33aa80f8d55e6ce91f378ac1cb";
    for (const image of [repo, "ghcr.io/" + repo]) {
      retag(image + ":legacy", image + "@" + legacy, legacy);
    }
  }
  // Preserve multi-architecture indexes, provenance and SBOMs. Move the
  // manager last so the matching agent and worker already exist.
  for (const alias of [tag, "stable", "latest"]) {
    for (const { image, ref, suffix, digest } of targets) {
      retag(image + ":" + alias + suffix, ref, digest);
    }
  }
  function retag(target, ref, digest) {
    run("docker", "buildx", "imagetools", "create", "-t", target, ref);
    const info = run("docker", "buildx", "imagetools", "inspect", target);
    if (info.match(/^Digest:\s+(sha256:[a-f0-9]{64})$/m)?.[1] !== digest)
      throw Error("Unexpected index for " + target);
  }
}

export function release(env = process.env, run = command) {
  const { GITHUB_REPOSITORY: repo, GITHUB_SHA: head, BEFORE_SHA: before } = env;
  if (env.GITHUB_EVENT_NAME !== "push" || env.GITHUB_REF !== "refs/heads/main")
    return "No main push";
  if (!sha.test(head) || !sha.test(before) || /^0+$/.test(before))
    throw Error("Missing main history");
  const git = (...a) => run("git", ...a);
  const gh = (...a) => run("gh", ...a);
  const list = (path) =>
    JSON.parse(
      gh("api", "--paginate", "--slurp", "repos/" + repo + "/" + path),
    ).flat();
  if (git("rev-parse", "HEAD") !== head) throw Error("Wrong checkout");
  const pulls = list("commits/" + head + "/pulls?per_page=100");
  const dev = git(
    "for-each-ref",
    "--format=%(objectname)",
    "refs/remotes/origin/dev",
  );
  const parents = git("show", "-s", "--format=%P", head).split(" ");
  const subject = git("show", "-s", "--format=%s", head);
  if (
    !isDevMerge({
      pulls,
      head,
      before,
      repo,
      parents,
      subject,
      dev,
      onDev: (commit) => git("merge-base", commit, dev) === commit,
    })
  )
    return "Skipped unrelated main push";

  const releases = list("releases?per_page=100");
  const source =
    pulls.find(
      (p) =>
        p.merged_at &&
        p.merge_commit_sha === head &&
        p.base?.ref === "main" &&
        p.head?.ref === "dev" &&
        p.head.repo?.full_name === repo,
    )?.head.sha ?? (head === dev ? head : parents[1]);
  const marker = "<!-- hhf-dev-merge " + head + " -->";
  const own = releases.find((r) => r.body?.includes(marker));
  if (own && !own.draft) return "Already published " + own.tag_name;
  const stable = releases
    .filter((r) => !r.draft && !r.prerelease && semver.test(r.tag_name))
    .sort((a, b) => b.published_at.localeCompare(a.published_at));
  const tags = git("tag", "--list", "v*").split("\n");
  const tag =
    own?.tag_name ?? nextVersion([...tags, ...releases.map((r) => r.tag_name)]);
  if (!semver.test(tag) || (own && own.target_commitish !== head))
    throw Error("Unexpected draft target");
  const previous = stable[0]?.tag_name;
  if (
    previous &&
    git("merge-base", previous, head) !== git("rev-list", "-1", previous)
  )
    throw Error("Refusing to publish behind the latest release");
  const from = previous ?? before;
  const repoURL = "https://github.com/" + repo;
  const changes = git(
    "log",
    "--no-merges",
    "--format=%H %s",
    from + ".." + head,
  )
    .split("\n")
    .filter(Boolean)
    .map((line) => {
      const hash = line.slice(0, 40);
      // Render subjects as code so Markdown, mentions and HTML stay inert.
      const label = line.slice(41).replaceAll("`", "ʼ").replaceAll("@", "＠");
      return (
        "- `" +
        label +
        "` ([" +
        hash.slice(0, 7) +
        "](" +
        repoURL +
        "/commit/" +
        hash +
        "))"
      );
    });
  const dir = mkdtempSync(join(tmpdir(), "hhf-release-"));
  const targets =
    env.PROMOTE_IMAGES === "true"
      ? candidates({ repo, head, source, tag, dir }, run)
      : [];
  const pins = JSON.parse(
    readFileSync(
      new URL("../internal/updates/components.json", import.meta.url),
      "utf8",
    ),
  );
  const digests = Object.fromEntries(
    targets
      .filter((t) => t.image === repo)
      .map((t) => [t.suffix.slice(1) || "manager", t.digest]),
  );
  const metadata = join(dir, "release.json");
  writeFileSync(
    metadata,
    JSON.stringify(
      {
        ...pins,
        manager: tag.slice(1),
        revision: source,
        merge: head,
        digests,
      },
      null,
      2,
    ) + "\n",
  );
  const notes =
    own?.body ??
    [
      marker,
      "",
      ...(tag === "v0.1.0"
        ? [
            "**Mandatory migration for existing installations.** The new `latest` image requires a separate data volume and secrets. [Follow the migration guide](" +
              repoURL +
              "/blob/" +
              head +
              "/MIGRATION.md) before upgrading. The previous shell container remains available as `legacy`.",
            "",
          ]
        : []),
      "## Changes",
      "",
      ...changes,
      "",
      "## Components",
      "",
      "- [cloudflared " +
        pins.cloudflared +
        "](https://github.com/cloudflare/cloudflared/releases/tag/" +
        pins.cloudflared +
        ")",
      "- [Tailscale " +
        pins.tailscale +
        "](https://github.com/tailscale/tailscale/releases/tag/v" +
        pins.tailscale +
        ") for embedded nodes and advanced workers",
      ...pins.fixes.map((f) => "- Security fix — " + f),
      ...Object.entries(digests).map(
        ([part, digest]) => "- " + part + " `" + digest + "`",
      ),
      "",
      "[Compare changes](" + repoURL + "/compare/" + from + "..." + head + ")",
      "",
      "Docker Hub and GHCR use the same image indexes as the [dev build](" +
        repoURL +
        "/commit/" +
        source +
        "). Set `CTI_TAG=" +
        tag +
        "` to pin this release.",
    ].join("\n");
  const history = [{ tag_name: tag, body: notes }, ...stable].map(
    (r) =>
      "## [" +
      r.tag_name +
      "](" +
      repoURL +
      "/releases/tag/" +
      r.tag_name +
      ")\n\n" +
      (r.body ?? "")
        .replace(/<!-- hhf-dev-merge [0-9a-f]{40} -->/g, "")
        .trim()
        .replace(/^## /gm, "### "),
  );
  const asset = join(dir, "CHANGELOG.md");
  writeFileSync(
    asset,
    "# HHF Tunnel Manager changelog\n\n" + history.join("\n\n") + "\n",
  );
  const notesFile = join(dir, "notes.md");
  writeFileSync(notesFile, notes + "\n");
  // Publish last. An interrupted upload can resume the matching draft.
  if (!own)
    gh(
      "release",
      "create",
      tag,
      "--draft",
      "--target",
      head,
      "--title",
      "HHF Tunnel Manager " + tag,
      "--notes-file",
      notesFile,
    );
  gh("release", "upload", tag, asset, metadata, "--clobber");
  if (targets.length) promote(repo, tag, targets, run);
  gh("release", "edit", tag, "--draft=false", "--latest");
  return "Published " + repoURL + "/releases/tag/" + tag;
}

if (
  process.argv[1] &&
  import.meta.url === pathToFileURL(process.argv[1]).href
) {
  const message = release();
  console.log(message);
  if (process.env.GITHUB_STEP_SUMMARY)
    appendFileSync(process.env.GITHUB_STEP_SUMMARY, message + "\n");
}
