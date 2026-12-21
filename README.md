# Kura

**Kura** is a lightweight Go background file synchronization and client-side encrypted (E2EE) backup daemon optimized for **Cloudflare R2** and S3-compatible object storage, with an interactive **Bubble Tea TUI** and a **local REST + SSE API** for desktop widgets (including a native **Noctalia v5.6 / Niri** plugin with an animated Kitsune fox icon).

## Features

- **Real-time & Periodic Sync (`Local -> R2/S3`):** Recursive `fsnotify` watcher with per-target debouncing, write-stability verification, transient-file safety, and configurable periodic reconciliation (`reconcile_interval_minutes`).
- **Client-Side E2EE (`age`):** Optional per-target streaming encryption (`filippo.io/age`) encrypting file contents with O(1) memory while keeping object keys readable for selective restore.
- **Cloudflare R2 Optimized:** Automatic `auto` region & endpoint resolution via `r2_account_id`, R2 Storage Class validation (`STANDARD` / `STANDARD_IA`), no unsupported AWS SSE/ACL/Tagging headers, `RequestChecksumCalculationWhenRequired`, and 32 MiB multipart threshold to minimize Class A operations.
- **Flexible Filtering:** Doublestar globs (`**`) with `include_files`, `exclude_files`, `exclude_files_types` (excludes always win), optional `.gitignore` support, and default exclusions for partial downloads (`*.part`, `*.part-Frag*`, `*.crdownload`, `*.ytdl`, etc.).
- **Safe Backup & Maintenance:** `delete_remote: false` by default, safe `kura restore` (skips identical SHA-256, refuses overwriting modified local files without `--force`), `kura ls`, `kura verify`, and `kura prune [--dry-run]`.
- **Bandwidth & Concurrency Control:** Per-target `max_concurrency` semaphore and optional `bandwidth_limit_mbps` upload throttling.
- **Local State & Retry Queue:** Pure-Go SQLite (`~/.local/share/kura/state.db`) with exponential backoff retries across restarts/offline periods.
- **Interactive TUI & Local API:** `kura ui` dashboard + `127.0.0.1:4731` HTTP REST/SSE and `/run/user/$UID/kura.sock` (`0600`) Unix socket.
- **Noctalia v5.6 / Niri Widget:** Native Luau plugin in [`integrations/noctalia-kura/`](integrations/noctalia-kura/) with animated howling/sleeping Kitsune pictographic font, attached mini UI panel, and desktop error notifications.

## Installation

### Requirements
- Go 1.24+

### Build & Install
```bash
make install
```
This compiles `./kura` and installs it to `~/.local/bin/kura`.

## Quick Start (Cloudflare R2)

1. **Configure R2 S3 credentials** in `~/.aws/credentials` (`chmod 600 ~/.aws/credentials`):
   ```ini
   [r2]
   aws_access_key_id = YOUR_R2_ACCESS_KEY_ID
   aws_secret_access_key = YOUR_R2_SECRET_ACCESS_KEY
   ```
   *(Never store credentials or private keys inside `config.yaml`.)*

2. **Initialize configuration and encryption key:**
   ```bash
   kura init       # creates ~/.config/kura/config.yaml
   kura keygen     # creates ~/.config/kura/age.key (chmod 600)
   ```
   > **Important:** Back up `~/.config/kura/age.key` safely (e.g., in a password manager). Without it, encrypted files in R2 cannot be decrypted.

3. **Edit `~/.config/kura/config.yaml`** with your `r2_account_id`, `bucket`, `aws_profile: "r2"`, and `local_path`, then validate:
   ```bash
   kura validate
   ```

4. **Run as a `systemd --user` background service:**
   ```bash
   kura service install
   kura service start
   kura ui
   ```

## CLI Commands

| Command | Description |
|---|---|
| `kura init [--force]` | Write starter R2-ready configuration file |
| `kura keygen [--out <path>]` | Generate an `age` X25519 key file (`0600`) |
| `kura validate [--offline]` | Validate YAML, filters, `age` key permissions, and R2 bucket access |
| `kura sync [--target <name>] [--dry-run]` | One-shot sync |
| `kura restore [--target] [--prefix] [--output] [--force] [--dry-run]` | Safely restore & decrypt files from R2/S3 |
| `kura ls [--target <name>] [--prefix <p>]` | List remote objects stored in R2/S3 |
| `kura verify [--target <name>]` | Audit `state.db` against remote objects and local files |
| `kura prune [--target <name>] [--dry-run]` | Find or delete remote orphan objects no longer present locally |
| `kura daemon` | Run the background sync daemon in foreground (supports `SIGHUP` + hot-reload) |
| `kura ui` | Launch the interactive Bubble Tea TUI dashboard |
| `kura status [--json]` | Snapshot of daemon state, targets, and retries |
| `kura service <install\|start\|stop\|status\|uninstall>` | Manage `systemd --user` service |

## Local API (Noctalia / Niri / Scripts)

Served on `http://127.0.0.1:4731` and `/run/user/$UID/kura.sock` (`0600`):

- `GET /v1/health` — daemon health, version, uptime
- `GET /v1/status` — compact status (`state`, `active_uploads`, `queued_retries`, `error_count`, `total_files`, `total_bytes`, `paused`)
- `GET /v1/targets` — per-target stats and state
- `GET /v1/transfers` — active uploads (progress, speed) and recent activity
- `GET /v1/retries` — pending retries and errors
- `GET /v1/events` — Server-Sent Events (SSE) live stream
- `POST /v1/pause` / `POST /v1/resume` (optional `?target=<name>`)
- `POST /v1/sync` (optional `?target=<name>`)
- `POST /v1/retries/flush`

## Noctalia v5.6 Plugin

Symlink the plugin directory and enable `daviribeiro/kura` in `~/.local/state/noctalia/settings.toml`:

```bash
ln -sfn "$(pwd)/integrations/noctalia-kura" ~/.config/noctalia/plugins/kura
noctalia plugins lint ~/.config/noctalia/plugins/kura
```

## Development

```bash
make test    # go test -count=1 -race ./... && go vet ./...
make build   # build ./kura binary
make install # build and install to ~/.local/bin/kura
```
