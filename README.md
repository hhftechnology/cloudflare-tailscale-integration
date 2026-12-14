# HHF Tunnel Manager

Run Cloudflare Tunnels and Tailscale identities alongside your services. Publish one service on several networks, share a connector across services, and review changes before they take effect.

[Community forum](https://forum.hhf.technology) · [Source on GitHub](https://github.com/hhftechnology/cloudflare-tailscale-integration) · [Report a problem](https://github.com/hhftechnology/cloudflare-tailscale-integration/issues)

![Tunnel Manager dashboard on Kiri with four example services, three stopped identities and the most recent deployment](docs/dashboard.png)

The screenshot shows a local test installation with private connectors deliberately stopped. **The `dev` image is a preview.** Keep existing installations on their current version until you have a backup and have tested the migration.

## Start locally

Use Docker with Compose v2 or later, Linux containers, and OpenSSL. The example binds only to `127.0.0.1:8080`. The manager needs outbound network access and a path to your application. It runs as UID 65532 with a read-only filesystem, no Linux capabilities and no Docker socket.

From a fresh checkout of `dev`, run these commands in a POSIX shell. Create the secrets **once**. The parent directory protects the files on the host while Compose mounts each file for the unprivileged process.

```sh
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

On Windows with Kiri, create the files in a private checkout using PowerShell 7 and run the same Compose project with the Kiri context.

```powershell
New-Item -ItemType Directory -Path .local -ErrorAction Stop
foreach ($file in 'master_key','setup_token') {
  $value = [Convert]::ToHexString([Security.Cryptography.RandomNumberGenerator]::GetBytes(32))
  Set-Content -LiteralPath ".local/$file" -Value $value -NoNewline -Encoding ascii
}
docker --context kiri compose -f docker-compose.example.yml up -d --pull always --no-build
```

### Add a private service

Make the destination reachable from the manager. For another Compose service, attach the manager to the application's Docker network and use its service name, for example `http://photos:2283`. Use a dedicated network with trusted containers. The published dashboard port is loopback-only, but peers sharing a Docker network can reach the container.

1. Open **Services → Add service**. Enter a name and a destination with an explicit port and no path.
2. Select **Add a private Tailscale route**. Choose an identity name, a unique node hostname, a private TCP port and a test enrollment key.
3. Select **Save draft → Review changes → Apply changes**. Check **Operations**, then connect from an allowed tailnet peer, for example `http://studio:2283`. Tailnet grants determine which peers can connect.

Private routes forward TCP. Pick a distinct listener port on each identity. The same port can be reused on another identity. For another service on this identity, create the service and use **Add route**. Connector health describes the local listener or tunnel connection. Verify the application response from a client as well.

![Services and their private routes on Kiri](docs/services.png)

### Publish a Cloudflare hostname

For Cloudflare only, leave the private route unchecked. To use both providers, add a Cloudflare route to the same service. Use an HTTP or HTTPS destination for Cloudflare.

- Under **Connectors**, add a tunnel. Its run token starts `cloudflared`. External ownership leaves DNS, ingress and Access under your control.
- For a new managed configuration, use an empty remotely managed tunnel. Supply its account, zone and tunnel IDs, run token and a scoped API token. Allow tunnel configuration, zone lookup, DNS edits, Access organization and reusable policy reads, and Access application edits only where needed. Use credentials for the same tunnel and account.
- For an existing tunnel, start with external ownership. Supply its identifiers and API token, apply, then open the guided import with no draft pending. Review the snapshot and warnings. Unsupported rules or changed remote settings stop adoption. Apply the import separately before editing hostnames.
- Under **Services → Add route**, select the tunnel and hostname. Select a reusable Access policy. A new public hostname requires an existing Bypass policy and explicit admin confirmation. Shared policies stay unchanged. Check both allowed and denied access from outside the origin network.

Remove managed hostnames in a separate reviewed change before removing the tunnel. Stopping a connector leaves remote configuration in place.

## Access and operations

| Role | Dashboard access |
| --- | --- |
| Viewer | Inspect applied services, connectors, logs and operation results |
| Operator | Also edit private routes on existing services and identities, review those changes and restart connectors |
| Admin | Manage accounts, destinations, connectors, policies, imports and public exposure |

Only one draft is open at a time. Its owner or an admin can review it. Saving does not deploy. Use **View active** to compare, or **Discard** to abandon the draft. After a partial deployment, open **Operations → Retry outstanding**. Successful steps stay recorded. Check provider state before retrying an interrupted change.

Keep host settings in Compose and routes in the dashboard. Add optional environment variables to the manager service and explicitly mount any secret files.

- **Tailscale dashboard** — set `CTI_MANAGEMENT_AUTH_KEY_FILE` for a dedicated `cti-dashboard` identity. Enable MagicDNS and HTTPS certificates in the tailnet and restrict TCP 443 with grants. Complete bootstrap on localhost.
- **Reverse proxy** — terminate HTTPS, preserve the original Host, overwrite `X-Forwarded-Proto` with `https` and set `CTI_TRUSTED_PROXIES` to the proxy's exact CIDRs. Restrict direct access to the backend.
- **OIDC** — set `CTI_OIDC_ISSUER`, `CTI_OIDC_CLIENT_ID`, `CTI_OIDC_CLIENT_SECRET_FILE` and `CTI_OIDC_REDIRECT_URL` ending in `/api/v1/oidc/callback`. Approve pending accounts in **Users** or set `CTI_OIDC_GROUPS` to a JSON mapping such as `{"network-ops":"operator"}`. Keep a local admin for recovery.

### Advanced Tailscale workers

Embedded identities handle ordinary private routes. For Tailscale SSH, route advertisement, exit nodes or DNS and route acceptance, use [the advanced overlay](compose.advanced.yml). Its agent has Docker authority. Use a dedicated trusted host with a working `/dev/net/tun`, a dedicated bridge shared with the destination, and an explicitly pinned worker image. SSH grants access inside the worker. Restrict it in the tailnet policy.

```sh
image=hhftechnology/cloudflare-tailscale-integration
docker pull "$image:dev-worker"
export CTI_WORKER_IMAGE=$(docker image inspect --format '{{.Id}}' "$image:dev-worker")
export CTI_DOCKER_GID=$(stat -c %g /var/run/docker.sock)
export CTI_WORKER_NETWORK=cti-apps
docker network create "$CTI_WORKER_NETWORK"
docker compose -f docker-compose.example.yml -f compose.advanced.yml up -d --pull always --no-build
```

Attach the intended application to `cti-apps` before forwarding traffic. Keep the socket and control volume private. The manager only receives the control socket. Route and exit-node advertising may require approval in the tailnet.

## Migration, backup and recovery

- **Migrating from the shell container** — save the original Compose file, image digest and state volumes. Start with a separate empty manager volume. Pass the original environment to the manager temporarily. Before the first apply, choose **Services → Import legacy settings** and check each destination, flag and warning. The importer reads `ENABLE_TAILSCALE`, `TAILSCALE_AUTH_KEY`, `TAILSCALE_HOSTNAME`, `TARGET_PORTS`, `ENABLE_CLOUDFLARE` and `CLOUDFLARE_TUNNEL_TOKEN`. Resolve conflicting aliases first. It imports settings only. Enrollment with a fresh key creates a new node. Keep the original state and plan a separate identity cutover. Stop the old connector before enabling its replacement. Remove legacy environment values after import.
- **Backup** — stop the manager and any workers before snapshotting the complete manager, agent and worker data volumes. Protect node state as credentials. Keep the matching master key and image digests separately. Never run two restored copies of an identity simultaneously.
- **Upgrade** — record current digests, back up, pull the chosen revision, recreate the stack and verify the saved configuration and a real client request. A commit-specific candidate uses `CTI_TAG=dev-<full-commit-sha>`. Update the worker ID separately.
- **Rollback** — stop the new deployment, restore the matching volumes and secret files and start the previous images. Check DNS, ingress and Access separately. A database restore cannot reverse remote writes.
- **Locked out** — with host access, stop the manager and run `docker compose -f docker-compose.example.yml run --rm --no-deps -T manager recover USERNAME < password-file` for an existing local admin. Restart the manager. Protect and remove the temporary password file.

If startup fails, check `docker compose -f docker-compose.example.yml logs manager`, secret file permissions and the original master key. For a failed route, check the connector log, Docker network, target port, enrollment or token scope and policy decision. Share only redacted diagnostics on the [forum](https://forum.hhf.technology).

## Develop and test

The Go server embeds the React 19 and Vite 8 build. The UI uses [Nathan Sanders' Yet Another Design System](web/yads/README.md). Use Go 1.27.5, Node 24, pnpm 12.15.0 and sandboxed Chrome.

```sh
go mod verify
go vet ./...
go test -race -timeout=5m -cover ./...
cd web
pnpm install --frozen-lockfile
pnpm run check-api
pnpm test
pnpm run build
pnpm exec playwright --version
```

Build the packaged app from the repository root on Kiri. To test edits, use the local tag with Compose and a disposable project and secrets.

```powershell
docker --context kiri buildx build --load --target manager -t cti-manager:check .
$env:CTI_REPOSITORY = 'cti-manager'
$env:CTI_TAG = 'check'
docker --context kiri compose -p cti-sandbox -f docker-compose.example.yml up -d --no-build --pull never
```

On a Linux shell with Docker and the web dependencies installed, run `bash scripts/check-image.sh cti-manager:check` for the disposable browser suite. For the optional worker suite, build the `agent` and `worker` targets as `cti-agent:check` and `cti-worker:check`. Run `DOCKER_SOCKET_GID=0 DOCKER_CONTEXT=kiri bash scripts/test-workers.sh` with the actual socket group. The fixture uses an isolated control server and cleans up its test containers and volumes.

The [workflow](.github/workflows/main.yml) tests pull requests and builds Linux amd64 and arm64 candidates. Only `dev` publishes the `dev`, `dev-agent` and `dev-worker` tags on Docker Hub and GHCR. Stable promotion requires separate approval and matching local and live provider evidence.
