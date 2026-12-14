<div align="center">
  <img src="web/public/favicon.svg" width="154" alt="HHF Technology">
  <h1>HHF Tunnel Manager</h1>
  <p><strong>Share a service through Cloudflare Tunnel, Tailscale, or both.<br>See who can reach it and review each route before it goes live.</strong></p>
  <p>
    <a href="#quick-start">Quick start</a> ·
    <a href="#a-tour">Take the tour</a> ·
    <a href="#cloudflare-hostnames">Cloudflare</a> ·
    <a href="#advanced-tailscale-workers">Advanced Tailscale</a> ·
    <a href="https://forum.hhf.technology/t/14892">Community forum</a>
  </p>

[![Build and test](https://github.com/hhftechnology/cloudflare-tailscale-integration/actions/workflows/main.yml/badge.svg?branch=main)](https://github.com/hhftechnology/cloudflare-tailscale-integration/actions/workflows/main.yml)
[![Docker pulls](https://img.shields.io/docker/pulls/hhftechnology/cloudflare-tailscale-integration?style=flat-square)](https://hub.docker.com/r/hhftechnology/cloudflare-tailscale-integration)
[![License](https://img.shields.io/badge/license-MIT-blue?style=flat-square)](LICENSE)

</div>

> [!WARNING]
> **Existing users must [migrate before upgrading](MIGRATION.md).** The `latest` image now runs Tunnel Manager. Updating the old shell container in place will interrupt access. Pause automatic updates, pin the old image and keep its state until you verify the new routes. New installations can go straight to [Quick start](#quick-start).

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/dark/01-dashboard.png">
  <img src="docs/screenshots/light/01-dashboard.png" alt="Dashboard showing four services, five active private routes and two Tailscale identities">
</picture>

<p align="center"><sub>Full-page captures from Kiri with example services and an isolated Tailscale control server. The Cloudflare connector is deliberately stopped. <a href="docs/screenshots/README.md">Browse all 13 screens in both themes</a>.</sub></p>

## What can I share?

Suppose Photos runs on `http://photos:2283`. You want family devices to reach it through Home and a second group to use Office. Add Photos once, then give it a route on each identity. Changing the Office listener leaves the Home port alone.

| Who needs access? | What to add | Example |
| --- | --- | --- |
| Devices in a tailnet | Private TCP listener | `home:2283` |
| People who sign in with Cloudflare Access | Managed hostname and an existing Allow policy | `photos.example.com` |
| Both groups | Two routes to the same destination | `home:2283` and `photos.example.com` |
| Anyone on the internet | Explicit public hostname with an existing Bypass policy and admin confirmation | `status.example.com` |

An **identity** is a Tailscale node. A **tunnel** connects to Cloudflare. Both appear under **Connectors**. A **route** links a connector to a service. Check your tailnet grants and Access rules independently of dashboard roles.

## Quick start

Use Docker with Compose v2 or later, Linux containers, and OpenSSL. The example binds only to `127.0.0.1:8080`. The manager needs outbound network access and a path to your application. It runs as UID 65532 with a read-only filesystem, no Linux capabilities and no Docker socket.

For Linux or macOS, run these commands in a POSIX shell. Create the secrets **once**. The parent directory protects the files on the host while Compose mounts each file for the unprivileged process.

```sh
git clone --branch main https://github.com/hhftechnology/cloudflare-tailscale-integration.git
cd cloudflare-tailscale-integration
mkdir -m 700 .local &&
  openssl rand -hex 32 > .local/master_key &&
  openssl rand -hex 32 > .local/setup_token &&
  chmod 444 .local/master_key .local/setup_token
docker compose -f docker-compose.example.yml pull
docker compose -f docker-compose.example.yml up -d --no-build
```

1. Open [the dashboard](http://127.0.0.1:8080). For a remote Docker host, forward the port over SSH first.
2. Enter the contents of `.local/setup_token` in the first-admin form. Choose a unique password. Store the master key separately from your volume backup.
3. Open **Account** to enable two-step verification. Store the recovery codes offline.

On Windows with Kiri, use PowerShell 7 in a private checkout. Skip secret generation when updating an installation.

```powershell
git clone --branch main https://github.com/hhftechnology/cloudflare-tailscale-integration.git
Set-Location cloudflare-tailscale-integration
if (Test-Path .local) { throw 'Secret directory already exists. Reuse your original files.' }
New-Item -ItemType Directory -Path .local -ErrorAction Stop
foreach ($file in 'master_key','setup_token') {
  $value = [Convert]::ToHexString([Security.Cryptography.RandomNumberGenerator]::GetBytes(32))
  Set-Content -LiteralPath ".local/$file" -Value $value -NoNewline -Encoding ascii
}
docker --context kiri compose -f docker-compose.example.yml up -d --pull always --no-build
```

<details>
<summary>See the first-admin screen</summary>

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/dark/02-setup.png">
  <img src="docs/screenshots/light/02-setup.png" alt="First administrator setup with empty username, password and setup token fields">
</picture>

</details>

The setup token must be at least 32 characters for the first administrator. Complete setup on loopback or through a local SSH forward. The Tailscale management listener does not expose setup. The master key unlocks saved secrets. Enter provider credentials later on the connector form. Do not paste the master key into a browser.

### Connect your app

Make sure the manager can reach the application's internal port. When both services share a Compose network, use the service name. For an app on another Compose network, add that network to the manager. For example, save this as `compose.apps.yml` next to the supplied Compose file and substitute your existing network name.

```yaml
services:
  manager:
    networks: [default, apps]
networks:
  apps:
    external: true
    name: photos_default
```

```sh
docker compose -f docker-compose.example.yml -f compose.apps.yml up -d --no-build
```

Keep the same Compose project and file list for future commands. Only attach trusted networks. The host publishes the dashboard on loopback, but containers on a shared network can reach its internal port. Avoid `localhost` as a service destination.

## A tour

### 1. Start with a private service

Open **Services → Add service**. Enter `Photos` and `http://photos:2283`. Choose **Add a private Tailscale route**, name the identity `Home` and use node hostname `home`. Enter a [Tailscale node auth key](https://tailscale.com/docs/features/access-control/auth-keys) and private TCP port `2283`. Select **Save draft**.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/dark/03-add-service.png">
  <img src="docs/screenshots/light/03-add-service.png" alt="Adding Photos at http://photos:2283 with a private listener on the Home identity">
</picture>

To explore without enrolling a device, clear **Enable connector on apply**. To use Cloudflare alone, leave the private route unchecked.

### 2. Review and apply

Choose **Review changes**. Check the destinations, ports and affected identities before you choose **Apply changes**. For example, the review below moves the Office listener for Grafana from 3000 to 9090. The application still listens on 3000 inside Docker.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/dark/08-review.png">
  <img src="docs/screenshots/light/08-review.png" alt="Review of a Grafana port change from 3000 to 9090 on Office">
</picture>

Only one draft can be open at a time. Its owner or an admin can use **View active** to compare it with the current configuration. **Discard** removes the draft. Once applied, use a new reviewed change to reverse it.

### 3. Verify the route

Check **Operations** for individual results. If one route fails, fix its cause and select **Retry outstanding**. Completed steps stay recorded. Check remote state before retrying an interrupted operation.

<details>
<summary>See the operation history and individual results</summary>

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/dark/09-operations.png">
  <img src="docs/screenshots/light/09-operations.png" alt="Two applied revisions with the individual operation results">
</picture>

</details>

On an allowed device with MagicDNS, open `http://home:2283`. Try the same address from a peer that should be denied. An active listener alone cannot tell you whether the application responds or whether the right users can reach it.

### 4. Add another route

Under **Services**, choose **Add route** beside Photos, select Office and enter the listener port. A port must be unique on each identity. Home and Office can both use 2283. Search by service, destination, hostname or listener.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/dark/04-services.png">
  <img src="docs/screenshots/light/04-services.png" alt="Photos shared through Home and Office, with separate private routes for Grafana, Media and Paperless">
</picture>

<details>
<summary>See the complete mobile layout</summary>

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/dark/12-mobile.png">
  <img src="docs/screenshots/light/12-mobile.png" alt="Services and routes on a phone after applying the Office port change" width="330">
</picture>

</details>

### 5. Check a connector

Open **Connectors** to inspect the desired state, view logs or restart an individual connector. Stopping a tunnel leaves its remote configuration in place. The dashboard reports applied configuration while you edit a draft.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/dark/05-connectors.png">
  <img src="docs/screenshots/light/05-connectors.png" alt="Home and Office connected to a test network and Public sites disabled">
</picture>

## Cloudflare hostnames

Select **Connectors → Add connector → Cloudflare**. Choose the owner before you save. The run token starts `cloudflared`. The API token lets the manager read or change Cloudflare settings. Each tunnel has its own identifiers and hostname list.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/dark/06-cloudflare.png">
  <img src="docs/screenshots/light/06-cloudflare.png" alt="Cloudflare connector form with Cloudflare dashboard ownership and blank credentials">
</picture>

| Ownership | When to use it | What to supply |
| --- | --- | --- |
| Cloudflare dashboard | Keep managing hostnames in Cloudflare | Run token to start the connector. Supply all IDs at creation if you plan to import. |
| Service manager | Configure a new empty, remotely managed tunnel | Matching run token, tunnel ID, account ID, zone ID and scoped API token |

**To import an existing tunnel**, first save it with Cloudflare dashboard ownership, the three IDs and a scoped API token. Apply that draft. With no open draft, select **Preview import**. Review the saved snapshot, hostnames and warnings. Unsupported rules or remote changes block adoption. Apply the import separately before editing routes.

**To protect a hostname**, choose **Services → Add route**, select the managed tunnel and enter the hostname. Keep **Require Cloudflare Access** and select an existing reusable Allow policy. Manage Service Auth policies externally. Check the sign-in challenge in a private window, then test with an approved identity.

**To publish without sign-in**, choose **Public without sign-in** and select an existing Bypass policy. An admin must confirm the hostname at review. This exposes the application to the public. The manager leaves shared policies unchanged. Remove managed hostnames in a reviewed change before removing the tunnel.

<details>
<summary>Scoped API token permissions</summary>

Limit account resources to the tunnel's account and zone resources to the chosen zone. Use the narrowest matching permissions offered by [Cloudflare](https://developers.cloudflare.com/fundamentals/api/reference/permissions/).

| Scope | Permissions |
| --- | --- |
| Account | Cloudflare Tunnel Edit, Access Apps Edit, Access Policies Read, Access Organizations Read |
| Zone | Zone Read, DNS Edit |

Some dashboards group Access permissions. Use Apps and Policies Edit only if the separate permissions are unavailable. Organizations, Identity Providers and Groups Read covers organization lookup. Never use a global API key.

</details>

When changing the policy on a manager-owned Access application, the manager carries forward the settings covered by its Access update schema and verifies them after the write. Use Cloudflare-dashboard ownership for applications requiring custom provider settings outside that schema. The manager keeps revalidating policies before routing changes.

## Accounts and dashboard access

| Role | What it can do |
| --- | --- |
| Viewer | Inspect applied configuration, logs and operations |
| Operator | Also change private routes on existing identities and services, review those changes and restart connectors |
| Admin | Manage accounts, destinations, connectors, imports, hostname policies and public exposure |

<details>
<summary>See the Users page and role assignments</summary>

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/dark/10-users.png">
  <img src="docs/screenshots/light/10-users.png" alt="Accounts for an admin, an operator and a viewer">
</picture>

</details>

Open **Account → Set up authenticator** to enrol a local account. Save the single-use recovery codes offline. Keep one local administrator available during identity-provider outages.

<details>
<summary>See account and two-step verification controls</summary>

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/dark/11-account.png">
  <img src="docs/screenshots/light/11-account.png" alt="Account controls for authenticator enrolment and signing out">
</picture>

</details>

Keep host settings in Compose and routes in the dashboard. Add optional environment variables to the manager service and explicitly mount any secret files.

- **Tailscale dashboard** — set `CTI_MANAGEMENT_AUTH_KEY_FILE` for a dedicated `cti-dashboard` identity. Enable MagicDNS and HTTPS certificates in the tailnet and restrict TCP 443 with grants. Complete bootstrap on localhost.
- **Reverse proxy** — terminate HTTPS, preserve the original Host, overwrite `X-Forwarded-Proto` with `https` and set `CTI_TRUSTED_PROXIES` to the proxy's exact CIDRs. Restrict direct access to the backend.
- **OIDC** — set `CTI_OIDC_ISSUER`, `CTI_OIDC_CLIENT_ID`, `CTI_OIDC_CLIENT_SECRET_FILE` and `CTI_OIDC_REDIRECT_URL` ending in `/api/v1/oidc/callback`. Approve pending accounts in **Users** or set `CTI_OIDC_GROUPS` to a JSON mapping such as `{"network-ops":"operator"}`. Keep a local admin for recovery.

## Advanced Tailscale workers

Use Docker Engine 25.0 or newer. The agent negotiates an API in the supported 1.44–1.47 range and refuses to start if there is no overlap.

Embedded identities handle ordinary private routes. For Tailscale SSH, route advertisement, exit nodes or DNS and route acceptance, use [the advanced overlay](compose.advanced.yml). Its agent has Docker authority. Use a dedicated trusted host with a working `/dev/net/tun`, a dedicated bridge shared with the destination, and an explicitly pinned worker image. SSH grants access inside the worker. Restrict it in the tailnet policy.

<details>
<summary>See advanced worker settings</summary>

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/dark/07-advanced.png">
  <img src="docs/screenshots/light/07-advanced.png" alt="Advanced Tailscale worker settings for Lab gateway with SSH and subnet controls">
</picture>

</details>

```sh
image=hhftechnology/cloudflare-tailscale-integration
docker pull "$image:${CTI_TAG:-latest}-worker"
export CTI_WORKER_IMAGE=$(docker image inspect --format '{{.Id}}' "$image:${CTI_TAG:-latest}-worker")
export CTI_DOCKER_GID=$(stat -c %g /var/run/docker.sock)
export CTI_WORKER_NETWORK=cti-apps
docker network create "$CTI_WORKER_NETWORK"
docker compose -f docker-compose.example.yml -f compose.advanced.yml up -d --pull always --no-build
```

Attach the intended application to `cti-apps` before forwarding traffic. Keep the socket and control volume private. The manager only receives the control socket. Route and exit-node advertising may require approval in the tailnet.

## Migration, backup and recovery

- **Mandatory migration from the shell container** — follow the [cutover and rollback guide](MIGRATION.md) with the [temporary migration overlay](compose.migrate.yml). On a fresh volume with legacy variables, an administrator must import settings before editing routes. Review the draft, stop the original connectors, then apply.
- **Backup** — stop the manager and any workers before snapshotting the complete manager, agent and worker data volumes. Protect node state as credentials. Keep the matching master key and image digests separately. Never run two restored copies of an identity simultaneously.
- **Upgrade** — record current digests, back up, pull the chosen revision, recreate the stack and verify the saved configuration and a real client request. A commit-specific candidate uses `CTI_TAG=dev-<full-commit-sha>`. Update the worker ID separately.
- **Rollback** — stop the new deployment, restore the matching volumes and secret files and start the previous images. Check DNS, ingress and Access separately. A database restore cannot reverse remote writes.
- **Locked out** — with host access, stop the manager and run `docker compose -f docker-compose.example.yml run --rm --no-deps -T manager recover USERNAME < password-file` for an existing local admin. Restart the manager. Protect and remove the temporary password file.

If startup fails, check `docker compose -f docker-compose.example.yml logs manager`, secret file permissions and the original master key. For a failed route, check the connector log, Docker network, target port, enrollment or token scope and policy decision. Share only redacted diagnostics on the [forum](https://forum.hhf.technology).

## Troubleshooting

| Symptom | What to check |
| --- | --- |
| Cannot create the first admin | Use the loopback URL and the original setup token. Verify UID 65532 can read both mounted files. |
| A private listener is active but the app fails | Check the Docker service name, shared network, internal port and tailnet grants. |
| An existing tunnel cannot be adopted | Check all three IDs, token permissions and unsupported rules. Close any other draft first. |
| A public route cannot be saved | Check for an existing reusable Bypass policy in the tunnel’s account. |
| A connector change failed | Open **Logs → Last error** for the category and what to check. The history is kept in memory, not across manager restarts. |
| An advanced worker cannot start | Open the connector’s **Logs** to check its worker health. For host-side diagnosis, run `docker ps -a --filter label=cti.worker=CONNECTOR_ID --format '{{.Names}}'`, verify the container belongs to your deployment, then run `docker logs --tail 50 cti-<nonce>` locally. Don’t share raw logs; they may contain sensitive data. |
| An apply was interrupted | Inspect **Operations** and the provider before retrying. Preserve the old data volume and key. |

## Check for updates

Open **Settings → Updates** to compare installed versions with the latest HHF release and both upstream projects. The dashboard distinguishes a newer connector awaiting packaging from a published image you can install. Security labels require an identified fix in the release metadata. **Unable to verify** means a check failed or the last result is stale.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/dark/13-updates.png">
  <img src="docs/screenshots/light/13-updates.png" alt="Settings showing manager, cloudflared and Tailscale versions and copyable Compose commands with example release data">
</picture>

The manager reads public GitHub releases and the HHF `release.json` asset on startup and every 12 hours. It sends no dashboard or provider credentials. Admins can refresh manually once per 15 minutes, or after GitHub’s rate-limit deadline if later. Set `CTI_UPDATE_CHECKS=off` to disable these outbound checks. The manager never runs the displayed commands.

The dashboard reads update status from the shared `GET /api/v1/state` poll. Authenticated API clients can still read only update status with `GET /api/v1/updates`. `POST /api/v1/updates` requests an asynchronous check and is admin-only. The server’s `verified` value includes freshness; clients should not calculate their own expiry window.

1. Back up your volume and master key. Choose the correct Docker host, including **Kiri · PowerShell 7** on Windows. A version pin or `dev` selection remains in place until you explicitly switch tags.
2. Copy the commands into the original project directory. Preserve the Compose project name, registry, application networks and all custom overlays. Pull and recreate the manager to update both embedded connectors.
3. With advanced workers, also pull the matching agent and worker, resolve the worker's local image ID and persist `CTI_WORKER_IMAGE`. The commands save image settings to `.local/images.env`. Include that file with `--env-file .local/images.env` after your existing environment files on later Compose runs. Remove stale shell overrides.
4. Check manager health and **Operations**. The agent reconciles enabled workers with the new image and retains identity volumes. Verify each worker with `docker inspect --format '{{.Image}}' WORKER_CONTAINER` against the saved image ID and test an actual private route.

## Images and releases

Docker Hub and GHCR publish Linux amd64 and arm64 builds. Use `hhftechnology/cloudflare-tailscale-integration` or prefix it with `ghcr.io/`.

| Tag | Purpose |
| --- | --- |
| `latest`, `stable`, `v0.1.0` | Manager with the web UI, ordinary Tailscale identities and cloudflared |
| `latest-agent`, `stable-agent`, `v0.1.0-agent` | Optional restricted Docker management agent |
| `latest-worker`, `stable-worker`, `v0.1.0-worker` | Optional advanced Tailscale node |
| `dev`, `dev-agent`, `dev-worker` | Development builds for an isolated test installation |
| `legacy` | Previous shell-based image for migration and rollback only |

Compose defaults to `latest`. Set `CTI_TAG=v0.1.0` to pin the first release. Use `CTI_TAG=dev` or `dev-<full-commit-sha>` for testing. The optional images use the same prefix with `-agent` and `-worker` suffixes. Confirm the image digest before deploying.

Developers perform live provider checks before merging. Keep those credentials outside GitHub Actions. Once CI passes, merging `dev` into `main` promotes the same image digests from the successful development build and publishes a [GitHub release](https://github.com/hhftechnology/cloudflare-tailscale-integration/releases) with notes and a cumulative [changelog](CHANGELOG.md). The first release is `v0.1.0`. Each later merge increments the patch number. If the dev build is still running, wait for it to finish and rerun the failed release job.

The [connector updater](.github/workflows/components.yml) runs on a six-hour schedule. **Check for updates** in Settings reads public release metadata only. No workflow exposes a manual run button. When either or both upstream projects publish a new stable version, the updater maintains one draft PR against `dev` with the updated sources and checksums. It runs tests, browser checks and scans on that commit and reports the result on the PR.

Review the PR and test the resulting `dev` build before merging to `main`. One merge advances the HHF version once, even when both connectors change together. For example, `v0.1.9` advances to `v0.1.10` for the manager, agent and worker. Retrying the same merge keeps its version. A check with no changes publishes nothing. If another release advanced the version during a build, push a fresh `dev` commit before merging so all three images contain the next version. Each release includes `release.json` with component versions, commit IDs, verified image digests and recorded fixes.

## Develop and test

The Go server embeds the React 19 and Vite 8 build. The UI uses [Nathan Sanders' Yet Another Design System](web/yads/README.md). Use Go 1.27.5, Node 24, pnpm 12.15.0 and sandboxed Chrome.

```sh
go mod verify
go vet ./...
go test -race -shuffle=on -timeout=5m -coverprofile=coverage.out ./...
node scripts/go-coverage.mjs coverage.out $(go list ./...)
cd web
pnpm install --frozen-lockfile
pnpm run check-api
pnpm test
pnpm run build
pnpm exec playwright --version
cd ..
node scripts/components.mjs --check
node --test scripts/*.test.mjs
```

CI measures covered Go statements per package, including all three commands and their internal packages. Every package must meet 90% before rounding; high coverage in one package cannot offset another. The coverage profile is retained for diagnosis. The browser and Docker worker suites remain separate required checks.

Build the packaged app from the repository root on Kiri. To test edits, use the local tag with Compose and a disposable project and secrets.

```powershell
docker --context kiri buildx build --load --target manager -t cti-manager:check .
$env:CTI_REPOSITORY = 'cti-manager'
$env:CTI_TAG = 'check'
docker --context kiri compose -p cti-sandbox -f docker-compose.example.yml up -d --no-build --pull never
```

On a Linux shell with Docker and the web dependencies installed, run `bash scripts/check-image.sh cti-manager:check` for the disposable browser suite. For the optional worker suite, build the `agent` and `worker` targets as `cti-agent:check` and `cti-worker:check`. Run `DOCKER_SOCKET_GID=0 DOCKER_CONTEXT=kiri bash scripts/test-workers.sh` with the actual socket group. The fixture uses an isolated control server and cleans up its test containers and volumes.

## Get help and contribute

Ask a question on the [HHF Technology forum](https://forum.hhf.technology) or [report a bug](https://github.com/hhftechnology/cloudflare-tailscale-integration/issues). Include the image tag, architecture, connector type and redacted operation result. Keep tokens, private keys and recovery codes out of screenshots and logs.

The interface uses [Nathan Sanders’ Yet Another Design System](https://github.com/nathan-sanders/yet-another-design-system). The guide follows the visual tour in [Middleware Manager](https://github.com/hhftechnology/middleware-manager/tree/dev-refactor).

[MIT licence](LICENSE) · HHF Technology
