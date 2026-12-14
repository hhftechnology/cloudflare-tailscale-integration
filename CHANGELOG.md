# HHF Tunnel Manager changelog

[Browse all releases](https://github.com/hhftechnology/cloudflare-tailscale-integration/releases) · [Download the cumulative changelog](https://github.com/hhftechnology/cloudflare-tailscale-integration/releases/latest/download/CHANGELOG.md)

Each tested merge from `dev` to `main` publishes its own notes and a cumulative `CHANGELOG.md` asset. Each subsequent merge increments the patch version.

## v0.1.0

**Breaking change.** Existing shell-based installations must [migrate before pulling the new latest image](MIGRATION.md). The old image remains available as `legacy`.

- Manage multiple Cloudflare tunnels and Tailscale identities in one dashboard.
- Review route changes before applying them and retry failed steps independently.
- Sign in with local accounts or OIDC and assign dashboard roles.
- Run isolated advanced workers when SSH or subnet routing is needed.
- Follow the [illustrated setup guide](README.md) or [browse the full tour](docs/screenshots/README.md).
