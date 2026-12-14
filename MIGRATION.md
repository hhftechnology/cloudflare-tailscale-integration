# Mandatory migration from the shell container

**Before pulling `latest`, pause automatic updates.** The image now starts HHF Tunnel Manager. The old Compose file lacks the new master key, setup token and encrypted data volume. Restarting the old service with the new image will interrupt access. Use a separate installation and switch traffic only after reviewing the import.

Already upgraded and seeing **migration required** in the logs? Restore the old Compose service with its original image digest and volumes first. If you used the last official shell image, it is preserved on Docker Hub and GHCR as `hhftechnology/cloudflare-tailscale-integration:legacy` at `sha256:e2499c54b55bde48c0b4ec87af9c7da64bb5ee33aa80f8d55e6ce91f378ac1cb`. Keep a local recovery path that does not depend on the tunnel.

New installations and existing **Go manager** installations can skip this procedure. See [normal setup and backups](README.md#quick-start).

## 1. Preserve the old installation

1. Record the running image ID with `docker inspect --format '{{.Image}}' OLD_CONTAINER`. Keep the original Compose files, protected environment file and a consistent backup of all volumes. If Tailscale state lives in the container filesystem, preserve the stopped container and copy that state into protected storage before removing anything.
2. Record the current hostname rules, Access policies, private ports, node permissions, routes and application network. Pin the old Compose service to its original image digest. Keep the original stack available for rollback.
3. Use a new checkout, Compose project name and empty manager volume for each old instance. Multiple instances can later be consolidated manually in the dashboard. Never mount old daemon state into the new manager.

## 2. Stage a separate manager

Use Docker Compose 2.30 or newer for the raw environment file. In a fresh checkout, follow the [Linux or Windows quick start](README.md#quick-start) through secret creation only. Skip its startup command. Keep the master key backed up separately. Use `docker --context kiri compose` in place of `docker compose` on Kiri.

Create `.local/legacy.env` with **only** the relevant lines below. Use the effective values from the old deployment, one literal value per line without shell quotes. This file is ignored by Git. Limit host access to the administrator. Remove unused lines. Never include unrelated application secrets.

```dotenv
ENABLE_TAILSCALE=true
TAILSCALE_HOSTNAME=home
TARGET_PORTS=3000,8080
TAILSCALE_ACCEPT_DNS=false
ENABLE_CLOUDFLARE=true
```

| Old setting | What to review |
| --- | --- |
| `ENABLE_TAILSCALE`, `ENABLE_CLOUDFLARE` | Use lowercase `true` or `false`. Only enabled providers are imported. |
| `TAILSCALE_AUTH_KEY` | Omit it to stage a disabled node. Enter a fresh key in the dashboard when ready. Enrollment creates a new node. Update grants, names and clients as needed. |
| `TAILSCALE_HOSTNAME`, `TARGET_PORTS` | Each port becomes a private TCP route to `app` on the same port. The old default was 3000. Check Docker network aliases and edit each destination before applying. |
| `TAILSCALE_ACCEPT_DNS`, `TAILSCALE_ACCEPT_ROUTES`, `TAILSCALE_SSH`, `TAILSCALE_ADVERTISE_ROUTES`, `TAILSCALE_ADVERTISE_EXIT_NODE` | Retaining these features can require the [advanced worker overlay](README.md#advanced-tailscale-workers). The old DNS default differs from embedded nodes. |
| `CLOUDFLARE_TUNNEL_TOKEN`, `CLOUDFLARE_TUNNEL_ID` | A run token takes precedence. An ID alone leaves the connector disabled. You can omit the token and enter it later. Hostnames remain externally managed until you explicitly adopt them. |
| `TAILSCALE_AUTHKEY`, `CLOUDFLARED_TOKEN`, `SERVICE_PORT` | Earlier examples used these aliases. The old scripts ignored them. Resolve conflicts and use the effective names above. |

Environment values can be read by Docker administrators. Prefer entering fresh provider credentials in the dashboard. Connect the manager to the [application network](README.md#connect-your-app) before enabling routes. Add your network and advanced overlays to each relevant command.

```sh
docker compose -p hhf-migration -f docker-compose.example.yml -f compose.migrate.yml up -d --no-build --pull always
```

If port 8080 is occupied, set `CTI_PORT` to a free loopback port before running Compose. Open the [dashboard](http://127.0.0.1:8080) on that port and create the first admin with `.local/setup_token`. A fresh manager refuses to start unless its setup token is at least 32 characters.

## 3. Review before cutover

1. When the manager detects legacy variables on a fresh installation it blocks editing until an administrator selects **Services → Import legacy settings → Import draft**. No traffic moves on import. Discarding the draft restores the migration requirement.
2. Open **Review changes** and inspect the warnings, ports, enabled connectors, DNS and access requirements. Correct the draft before continuing. If you need the agent, configure its pinned worker image and private bridge first.
3. Stop the old service with its original Compose project. Keep its volumes and container. Apply the reviewed draft. For each disabled connector, supply the required credentials and explicitly enable it through a second reviewed change when ready.
4. Check **Operations**, then request the actual application from permitted and denied clients. Check each hostname with an unsigned browser and an approved identity. Confirm DNS, Access, private TCP ports and independent restarts. Keep the previous installation until those checks pass.
5. Recreate the manager without the temporary environment file, keeping the same project, volume, master key and permanent overlays. The encrypted configuration survives recreation.

```sh
docker compose -p hhf-migration -f docker-compose.example.yml up -d --no-build --force-recreate
```

Verify the saved routes again. Remove the temporary `.local/legacy.env` from the new checkout. Rotate any credentials exposed during migration. Never use `down -v` during cutover.

## Roll back

Stop the new manager and any new workers. Restore the original Compose service with its original state, image and credentials. Restore any changed DNS, tunnel rules, Access applications and tailnet grants independently. Confirm the original endpoints work before retiring replacement nodes. Keep the new volume and master key for investigation.
