import { execFileSync } from "node:child_process";
import { readFileSync, writeFileSync } from "node:fs";
import { pathToFileURL } from "node:url";

const file = "internal/updates/components.json";
const run = (bin, ...args) =>
  execFileSync(bin, args, { encoding: "utf8" }).trim();
const api = (path) => JSON.parse(run("gh", "api", "repos/" + path));
const read = (path) => readFileSync(path, "utf8");
const stable = /^(?:0|[1-9]\d{0,6})\.(?:0|[1-9]\d{0,6})\.(?:0|[1-9]\d{0,6})$/;
export function version(release, prefix) {
  const tag = release.tag_name;
  if (
    release.draft ||
    release.prerelease ||
    !tag?.startsWith(prefix) ||
    !stable.test(tag.slice(prefix.length))
  )
    throw Error("Invalid upstream release");
  return tag.slice(prefix.length);
}
export function newer(a, b) {
  if (!stable.test(a) || !stable.test(b)) throw Error("Invalid version");
  const old = b.split(".").map(Number);
  for (const [i, n] of a.split(".").map(Number).entries())
    if (n !== old[i]) return n > old[i];
  return false;
}
function check() {
  const pins = JSON.parse(read(file));
  const docker = read("Dockerfile");
  const mod = read("go.mod");
  if (
    !stable.test(pins.cloudflared) ||
    !stable.test(pins.tailscale) ||
    !mod.includes("tailscale.com v" + pins.tailscale + "\n") ||
    !read("go.sum").includes("tailscale.com v" + pins.tailscale + " h1:") ||
    !docker.includes("main.Version=" + pins.cloudflared + "-cti ") ||
    !docker.includes("tailscale.com@v" + pins.tailscale + "/") ||
    !docker.includes("longStamp=" + pins.tailscale + "-cti ") ||
    !docker.includes("shortStamp=" + pins.tailscale + '"') ||
    !Array.isArray(pins.fixes) ||
    !pins.fixes.every((f) => typeof f === "string" && f.length <= 200)
  )
    throw Error("Component pins are inconsistent");
  return pins;
}
function update() {
  const pins = check();
  const cf = version(api("cloudflare/cloudflared/releases/latest"), "");
  const ts = version(api("tailscale/tailscale/releases/latest"), "v");
  let docker = read("Dockerfile");
  const changes = [];
  if (newer(cf, pins.cloudflared)) {
    const sha = api("cloudflare/cloudflared/commits/" + cf).sha;
    if (!/^[0-9a-f]{40}$/.test(sha)) throw Error("Invalid revision");
    const mod = JSON.parse(
      run(
        "go",
        "mod",
        "download",
        "-json",
        "github.com/cloudflare/cloudflared@" + sha,
      ),
    );
    if (
      !/^v0\.0\.0-\d{14}-[a-f0-9]{12}$/.test(mod.Version) ||
      !mod.Version.endsWith(sha.slice(0, 12)) ||
      !/^h1:[a-zA-Z0-9+/]{43}=$/.test(mod.Sum)
    )
      throw Error("Invalid source pin or checksum");
    docker = docker
      .replace(
        /cloudflared@v0\.0\.0-\d{14}-[a-f0-9]{12}/,
        "cloudflared@" + mod.Version,
      )
      .replace(/"Sum": "h1:[^"]+"/, '"Sum": "' + mod.Sum + '"')
      .replace(
        "main.Version=" + pins.cloudflared + "-cti",
        "main.Version=" + cf + "-cti",
      )
      .replace(
        /main.BuildTime=[0-9-]+/,
        "main.BuildTime=" +
          mod.Version.split("-")[1]
            .slice(0, 8)
            .replace(/^(\d{4})(\d{2})(\d{2})$/, "$1-$2-$3"),
      );
    changes.push(["cloudflare/cloudflared", cf]);
    pins.cloudflared = cf;
  }
  if (newer(ts, pins.tailscale)) {
    run("go", "mod", "edit", "-require=tailscale.com@v" + ts);
    run("go", "mod", "tidy");
    run("go", "mod", "verify");
    docker = docker
      .replace(
        "tailscale.com@v" + pins.tailscale + "/",
        "tailscale.com@v" + ts + "/",
      )
      .replace(
        "longStamp=" + pins.tailscale + "-cti",
        "longStamp=" + ts + "-cti",
      )
      .replace("shortStamp=" + pins.tailscale + '"', "shortStamp=" + ts + '"');
    pins.tailscale = ts;
    changes.push(["tailscale/tailscale", "v" + ts]);
  }
  if (!changes.length) {
    console.log("Component pins are current");
    return;
  }
  pins.fixes = [];
  for (const [repo, tag] of changes) {
    const advisories = api(
      repo + "/security-advisories?state=published&per_page=100",
    );
    for (const item of advisories) {
      if (!/^GHSA-[a-z0-9-]+$/.test(item.ghsa_id) || item.withdrawn_at)
        continue;
      if (
        item.vulnerabilities?.some(
          (v) =>
            v.patched_versions?.replace(/^v/, "") === tag.replace(/^v/, ""),
        )
      ) {
        pins.fixes.push(repo + " " + tag + " fixes " + item.ghsa_id);
      }
    }
  }
  writeFileSync("Dockerfile", docker);
  writeFileSync(file, JSON.stringify(pins, null, 2) + "\n");
  check();
}
if (
  process.argv[1] &&
  import.meta.url === pathToFileURL(process.argv[1]).href
) {
  if (process.argv[2] === "--update") update();
  else check();
}
