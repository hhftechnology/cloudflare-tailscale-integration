import { cn } from "../yads/lib/cn";
import { focusRing } from "../yads/lib/focus";
import { useEffect, useState } from "react";
import { Copy, RefreshCw, ArrowUpRight } from "lucide-react";
import { Banner, Button, Choice } from "./ui";
import type { Api, UpdateStatus } from "./api";

const repo = "hhftechnology/cloudflare-tailscale-integration";
const source = "https://github.com/" + repo;
const components = [
  ["manager", "Tunnel Manager"],
  ["cloudflared", "cloudflared"],
  ["tailscale", "Tailscale"],
] as const;
const numeric = /^\d+\.\d+\.\d+$/;
function newer(a: string, b: string) {
  if (!numeric.test(a) || !numeric.test(b)) return false;
  return a.localeCompare(b, "en", { numeric: true }) > 0;
}
export function availability(s: UpdateStatus) {
  if (s.disabled) return "Update checks disabled";
  if (!s.verified || !s.latest || !s.upstream) return "Unable to verify";
  if (!numeric.test(s.installed.manager)) return "Local development build";
  if (newer(s.latest.manager, s.installed.manager))
    return s.latest.fixes?.length
      ? "Security update available"
      : "Update available";
  if (
    s.installed.manager !== s.latest.manager ||
    s.installed.revision !== s.latest.revision
  )
    return "Development build";
  if (
    newer(s.upstream.cloudflared, s.latest.cloudflared) ||
    newer(s.upstream.tailscale, s.latest.tailscale)
  )
    return "Upstream update awaiting an HHF image";
  return "Up to date";
}
export function useUpdates(api: Api, snapshot?: UpdateStatus) {
  const [manual, setManual] = useState<UpdateStatus>();
  const [requestBusy, setRequestBusy] = useState(false);
  const [requestFailed, setRequestFailed] = useState(false);
  useEffect(() => {
    if (snapshot) setManual(undefined);
  }, [snapshot]);
  const status = manual ?? snapshot;
  async function refresh() {
    setRequestBusy(true);
    setRequestFailed(false);
    try {
      setManual(await api.post("/updates", {}));
    } catch {
      setRequestFailed(true);
    } finally {
      setRequestBusy(false);
    }
  }
  return {
    status,
    busy: requestBusy || !!status?.checking,
    refresh,
    requestFailed,
  };
}
export function UpdateBanner({
  status,
  open,
}: {
  status?: UpdateStatus;
  open: () => void;
}) {
  if (!status || status.disabled) return null;
  const title = availability(status);
  if (
    [
      "Up to date",
      "Development build",
      "Local development build",
      "Unable to verify",
    ].includes(title)
  )
    return null;
  return (
    <Banner
      type={title.startsWith("Security") ? "warning" : "info"}
      title={title}
    >
      {title.includes("available") && (
        <span>HHF Tunnel Manager v{status.latest?.manager} · </span>
      )}
      <button
        type="button"
        className={cn("jump rounded-xs", focusRing)}
        onClick={open}
      >
        View updates
      </button>
    </Banner>
  );
}

// Only render validated Compose values. Never interpolate arbitrary server text into a command.
export function commands(s: UpdateStatus, kiri: boolean, tag: string) {
  const image = s.registry || repo;
  if (
    ![repo, "ghcr.io/" + repo].includes(image) ||
    !/^(?:latest|stable|dev(?:-[a-f0-9]{40})?|v\d+\.\d+\.\d+)$/.test(tag)
  )
    return "";
  const docker = kiri ? "docker --context kiri" : "docker";
  const project =
    s.project && /^[a-z0-9][a-z0-9_-]*$/.test(s.project)
      ? " -p " + s.project
      : "";
  const compose =
    docker +
    " compose" +
    project +
    " -f docker-compose.example.yml" +
    (s.advanced ? " -f compose.advanced.yml" : "");
  const set = kiri ? "$env:" : "export ";
  const lines = [
    kiri ? "$ErrorActionPreference = 'Stop'" : "(",
    ...(kiri ? [] : ["set -e"]),
    set + "CTI_REPOSITORY='" + image + "'",
    set + "CTI_TAG='" + tag + "'",
  ];
  if (s.advanced) {
    const worker = image + ":" + tag + "-worker";
    lines.push(
      docker + " pull " + worker,
      set +
        "CTI_WORKER_IMAGE=$(" +
        docker +
        " image inspect --format '{{.Id}}' " +
        worker +
        ")",
      kiri
        ? "if ($env:CTI_WORKER_IMAGE -notmatch '^sha256:[a-f0-9]{64}$') { throw 'Check worker image' }"
        : 'test -n "$CTI_WORKER_IMAGE" || exit 1',
    );
  }
  const keys = [
    "CTI_REPOSITORY",
    "CTI_TAG",
    ...(s.advanced ? ["CTI_WORKER_IMAGE"] : []),
  ];
  // A dedicated file can be reused alongside the deployment's own .env.
  const config = keys.map(
    (k) => '"' + k + "=$" + (kiri ? "env:" : "") + k + '"',
  );
  lines.push(
    kiri
      ? "@(" +
          config.join(", ") +
          ") | Set-Content -Encoding ascii .local/images.env"
      : "printf '%s\\n' " + config.join(" ") + " > .local/images.env",
  );
  const services = s.advanced ? "agent manager" : "manager";
  lines.push(
    compose + " pull " + services,
    compose + " up -d --no-build --force-recreate --wait " + services,
    compose + " ps",
    compose + " exec -T manager /manager health",
  );
  if (s.advanced)
    lines.push(
      docker +
        " ps --filter label=cti.worker --format '{{.Names}} {{.Image}} {{.Status}}'",
    );
  if (!kiri) lines.push(")");
  return lines
    .map((l) =>
      kiri && l.startsWith(docker)
        ? l + "\nif ($LASTEXITCODE) { throw 'Docker command failed' }"
        : l,
    )
    .join("\n");
}

export function Updates({
  status: s,
  busy,
  refresh,
  requestFailed,
  admin,
}: ReturnType<typeof useUpdates> & { admin: boolean }) {
  const [shell, setShell] = useState<"posix" | "kiri">("posix");
  const [copy, setCopy] = useState("");
  const [upgrade, setUpgrade] = useState(false);
  const checking = busy || !s;
  const title =
    !s || (busy && !s.verified) ? "Checking versions…" : availability(s);
  const coolingDown = !!s?.retryAt && Date.parse(s.retryAt) > Date.now();
  const failure = requestFailed
    ? "Could not request an update check."
    : s?.failure === "rate_limited"
      ? "GitHub rate limit reached. Try again after the time below."
      : s?.failure === "invalid_metadata"
        ? "GitHub release metadata did not pass verification."
        : s?.failure
          ? "The latest update check could not reach GitHub."
          : "";
  const trusted = !!s?.verified && title !== "Unable to verify";
  const tag = s?.tag || "latest";
  const target = trusted && s?.latest ? "v" + s.latest.manager : tag;
  const pinned = tag.startsWith("v") || tag.startsWith("dev");
  const script =
    s && trusted
      ? commands(s, shell === "kiri", upgrade && pinned ? target : tag)
      : "";
  return (
    <>
      <section className="panel summary">
        <div className="bar">
          <h2>Updates</h2>
          {admin && !s?.disabled && (
            <Button
              appearance="secondary"
              startIcon={RefreshCw}
              disabled={checking || coolingDown}
              onClick={() => void refresh()}
            >
              {checking ? "Checking…" : "Check for updates"}
            </Button>
          )}
        </div>
        <strong>{title}</strong>
        {failure && (
          <p role="status">
            {failure}
            {trusted && " Showing the last verified results."}
          </p>
        )}
        {coolingDown && s?.retryAt && (
          <p className="subtle">
            Next manual check · {new Date(s.retryAt).toLocaleString()}
          </p>
        )}
        <p className="subtle">
          Last successful check ·{" "}
          {s?.lastSuccess ? new Date(s.lastSuccess).toLocaleString() : "Never"}
        </p>
        {s && (
          <div className="metrics">
            {components.map(([key, label]) => (
              <section key={key} className="panel summary version-card">
                <h3>
                  <strong>{label}</strong>
                </h3>
                <p>
                  Installed <code>{s.installed[key]}</code>
                </p>
                <p>
                  HHF release <code>{trusted ? s.latest?.[key] : "—"}</code>
                </p>
                {key !== "manager" && (
                  <p className="subtle">
                    Upstream <code>{trusted ? s.upstream?.[key] : "—"}</code>
                  </p>
                )}
                {key !== "manager" &&
                  trusted &&
                  s.latest &&
                  s.upstream &&
                  newer(s.upstream[key], s.latest[key]) && (
                    <p>Awaiting an HHF image</p>
                  )}
              </section>
            ))}
          </div>
        )}
        {trusted && s?.latest?.fixes?.map((f) => <p key={f}>{f}</p>)}
        <a
          className={cn("jump line rounded-xs", focusRing)}
          target="_blank"
          rel="noopener noreferrer"
          href={source + "/releases" + (trusted ? "/tag/" + target : "")}
        >
          Release notes <ArrowUpRight size={14} />
        </a>
        <p className="subtle">
          Checks run every 12 hours. Manual checks are limited to once every 15
          minutes or longer if GitHub requests it. This dashboard never changes
          your Docker host.
        </p>
      </section>
      {s && admin && (
        <section className="panel summary">
          <h2>
            {s.advanced
              ? "Update the manager, agent and workers"
              : "Update the manager"}
          </h2>
          <p>
            Using{" "}
            <code>
              {s.registry || repo}:{tag}
            </code>
            . The manager includes cloudflared and embedded Tailscale.
          </p>
          <p>
            Running the old shell container?{" "}
            <a
              className={cn("jump rounded-xs", focusRing)}
              href={source + "/blob/main/MIGRATION.md"}
              target="_blank"
              rel="noopener noreferrer"
            >
              Complete the required migration
            </a>{" "}
            before switching to latest.
          </p>
          {trusted && (
            <>
              <Choice
                label="Docker host"
                value={shell}
                set={setShell}
                options={[
                  ["posix", "Linux or macOS"],
                  ["kiri", "Kiri · PowerShell 7"],
                ]}
              />
              {pinned && target !== tag && (
                <Choice
                  label="Image tag"
                  value={upgrade ? "release" : "current"}
                  set={(v) => setUpgrade(v === "release")}
                  options={[
                    ["current", "Keep " + tag],
                    ["release", "Switch to " + target],
                  ]}
                />
              )}
              <p>
                Back up the volume and master key. Run from the original project
                directory. Keep your existing network overlays and project name.
                These commands replace only the image settings file at{" "}
                <code>.local/images.env</code>.
              </p>
              {script ? (
                <>
                  <div className="bar">
                    <strong>Compose commands</strong>
                    <Button
                      appearance="secondary"
                      startIcon={Copy}
                      onClick={async () => {
                        try {
                          await navigator.clipboard.writeText(script);
                          setCopy("Copied");
                        } catch {
                          setCopy("Select and copy the commands below");
                        }
                      }}
                    >
                      Copy commands
                    </Button>
                  </div>
                  {copy && <p role="status">{copy}</p>}
                  <pre className="update-commands">{script}</pre>
                  <p>
                    For future recreations, keep the image settings in your
                    deployment environment or pass{" "}
                    <code>--env-file .local/images.env</code> after your
                    existing environment files.
                  </p>
                  {s.advanced && (
                    <p>
                      Check that each running worker uses the new image ID.
                      Review Connectors and Operations, then test a private
                      route. Keep the original volumes for rollback.
                    </p>
                  )}
                </>
              ) : (
                <p>
                  Use the pinned image and project settings from your custom
                  deployment.
                </p>
              )}
            </>
          )}
        </section>
      )}
    </>
  );
}
