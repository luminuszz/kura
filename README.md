<p align="center">
  <img src="docs/assets/kura-banner.png" alt="Kura — Encrypted File Sync for Cloudflare R2 & S3" width="100%" />
</p>

<p align="center">
  <a href="https://go.dev/"><img src="https://img.shields.io/badge/Go-1.24+-00ADD8?style=flat-square&logo=go&logoColor=white" alt="Go 1.24+" /></a>
  <img src="https://img.shields.io/badge/Storage-Cloudflare%20R2%20%2F%20S3-F38020?style=flat-square&logo=cloudflare&logoColor=white" alt="Cloudflare R2 / S3" />
  <img src="https://img.shields.io/badge/Encryption-age%20E2EE-E63946?style=flat-square" alt="age E2EE" />
  <img src="https://img.shields.io/badge/Desktop-Noctalia%20v5.6%20%2F%20Niri-6366F1?style=flat-square" alt="Noctalia / Niri" />
</p>

<p align="center">
  <strong>Kura (蔵 — storehouse)</strong> is a lightweight, single-binary Go daemon for real-time file synchronization and client-side encrypted (E2EE) backups to <strong>Cloudflare R2</strong> and S3-compatible storage — complete with an interactive terminal dashboard (<code>kura ui</code>) and a native <strong>Noctalia / Niri</strong> desktop widget.
</p>

<p align="center">
  <a href="#features">Features</a> •
  <a href="#architecture">Architecture</a> •
  <a href="#quick-start">Quick Start</a> •
  <a href="#configuration">Configuration</a> •
  <a href="#cli-reference">CLI</a> •
  <a href="#local-api">Local API</a> •
  <a href="#noctalia--niri-widget">Noctalia Widget</a>
</p>

---

## Features

- **Real-Time & Periodic Sync (`Local -> R2/S3`)**
  - Recursive `fsnotify` watcher with per-target debouncing, write-stability verification (prevents uploading half-written downloads), transient-file safety, and periodic background reconciliation (`reconcile_interval_minutes`).
- **Client-Side E2EE (`age`)**
  - Optional per-target streaming encryption via [`filippo.io/age`](https://age-encryption.org/) with O(1) memory overhead even for multi-GB files. File contents are encrypted before leaving your machine while object keys remain readable for selective restores.
- **Built for Cloudflare R2**
  - Shortcut `r2_account_id` automatically configures the R2 endpoint and `region: "auto"`.
  - Enforces R2 Storage Classes (`STANDARD` / `STANDARD_IA`), omits unsupported AWS SSE/ACL/Tagging headers, sets `RequestChecksumCalculationWhenRequired`, and uses a 32 MiB multipart threshold + local SQLite state to minimize R2 Class A operations.
- **Precise File Filtering**
  - Doublestar globs (`**`) with `include_files`, `exclude_files`, `exclude_files_types` (excludes always win), optional `.gitignore` support, and default ignores for partial downloads (`*.part`, `*.part-Frag*`, `*.crdownload`, `*.ytdl`, `*.aria2`, etc.).
- **Safe Backup, Restore & Maintenance**
  - `delete_remote: false` by default (safe against accidental local deletes, especially valuable on R2).
  - Safe `kura restore` (skips identical SHA-256 files, never overwrites locally modified files unless `--force` is passed), plus `kura ls`, `kura verify`, and `kura prune [--dry-run]`.
- **Resource & Network Friendly**
  - Per-target `max_concurrency` semaphore (~45–65 MB steady RSS), optional `bandwidth_limit_mbps` upload throttling, and a pure-Go SQLite retry queue with exponential backoff.
- **Interactive TUI + Local REST/SSE API + Noctalia Widget**
  - Monitor live upload progress, targets, retries, and controls from `kura ui`, any HTTP/SSE script, or the bundled **Noctalia v5.6** bar widget with an animated Kitsune fox icon.

---

## Architecture

```mermaid
flowchart LR
    FS["Local Folders"] -->|fsnotify + debounce| W["Watcher"]
    W --> E["Sync Engine (Filter + SHA-256 + Stability)"]
    E -->|age E2EE stream + rate limit| R2["Cloudflare R2 / S3"]
    E <--> DB[("SQLite state.db")]
    E -->|live events| BUS["Event Bus"]
    BUS --> API["Local API (127.0.0.1:4731 + Unix Socket)"]
    API --> TUI["kura ui (Bubble Tea TUI)"]
    API --> NOC["Noctalia / Niri Widget"]
```

---

## Quick Start

### 1. Build & Install
Requires **Go 1.24+**:
```bash
git clone https://github.com/luminuszz/kura.git
cd kura
make install   # builds ./kura and installs to ~/.local/bin/kura
```

### 2. Configure Cloudflare R2 Credentials
Create an R2 API Token (**Object Read & Write**) in the Cloudflare Dashboard and add a profile to `~/.aws/credentials` (`chmod 600 ~/.aws/credentials`):

```ini
[r2]
aws_access_key_id = YOUR_R2_ACCESS_KEY_ID
aws_secret_access_key = YOUR_R2_SECRET_ACCESS_KEY
```

> Credentials and private keys are **never** stored in `config.yaml`.

### 3. Initialize Config & Encryption Key
```bash
kura init      # writes ~/.config/kura/config.yaml
kura keygen    # generates ~/.config/kura/age.key (chmod 600)
```

> **Important:** Back up `~/.config/kura/age.key` in a password manager or offline vault. Without it, encrypted objects in R2 cannot be decrypted.

### 4. Validate & Start Background Service
Edit `~/.config/kura/config.yaml` with your `r2_account_id`, `bucket`, `aws_profile: "r2"`, and `local_path`, then run:

```bash
kura validate          # verifies YAML, filters, key permissions, and R2 access
kura service install   # installs ~/.config/systemd/user/kura.service
kura service start     # starts kura daemon on login / background
kura ui                # opens the live interactive dashboard
```

---

## Configuration

Default path: `~/.config/kura/config.yaml` (override with `--config <path>`). Changes are hot-reloaded automatically by `kura daemon` (or via `SIGHUP`).

```yaml
api:
  listen_addr: "127.0.0.1:4731"
  # Set to "" to disable the Unix domain socket (default: /run/user/$UID/kura.sock)
  # unix_socket: "/run/user/1000/kura.sock"

state_db: "~/.local/share/kura/state.db"

defaults:
  debounce_ms: 1500
  max_concurrency: 4
  multipart_chunk_size_mb: 32
  reconcile_interval_minutes: 30  # 0 = disabled
  bandwidth_limit_mbps: 0         # 0 = unlimited
  max_file_size: 0                # 0 = unlimited
  delete_remote: false
  respect_gitignore: false
  storage_class: "STANDARD"       # R2 supports STANDARD or STANDARD_IA
  exclude_files:
    - ".DS_Store"
    - "Thumbs.db"
    - "**/.git/**"
    - "**/node_modules/**"
    - "**/*.part"
    - "**/*.part-Frag*"
    - "**/*.ytdl"
    - "**/*.crdownload"
  exclude_files_types:
    - "tmp"
    - "swp"
    - "iso"

targets:
  - name: "documents"
    local_path: "~/Documents"
    bucket: "my-r2-bucket"
    prefix: "documents/"
    r2_account_id: "your-cloudflare-account-id"
    aws_profile: "r2"
    encryption:
      enabled: true
      key_file: "~/.config/kura/age.key"
```

---

## CLI Reference

| Command | Description |
|---|---|
| `kura init [--force]` | Generate a starter R2-ready `config.yaml` |
| `kura keygen [--out <path>]` | Generate an `age` X25519 private key file (`0600`) |
| `kura validate [--offline]` | Validate config, globs, R2 storage class, key permissions, and bucket access |
| `kura sync [--target] [--dry-run]` | Run a one-shot sync |
| `kura restore [--target] [--prefix] [--output] [--force] [--dry-run]` | Safely restore and decrypt files from R2/S3 |
| `kura ls [--target] [--prefix]` | List remote objects stored in R2/S3 |
| `kura verify [--target]` | Audit `state.db` against remote bucket objects and local disk |
| `kura prune [--target] [--dry-run]` | Inspect or delete remote orphan objects no longer present locally |
| `kura gc [--target] [--older-than 24h] [--dry-run]` | List or abort incomplete multipart uploads in S3/R2 |
| `kura daemon` | Run the background sync daemon in foreground |
| `kura ui` | Open the interactive Bubble Tea TUI (`p` pause, `s` sync, `r` retry, `1-4`/`tab` views, `q` quit) |
| `kura status [--json]` | Print live daemon status (or offline `state.db` summary) |
| `kura service <install\|start\|stop\|status\|uninstall>` | Manage the `systemd --user` service |

---

## Local API

`kura daemon` exposes a loopback-only HTTP API (`127.0.0.1:4731`) and Unix socket (`/run/user/$UID/kura.sock`, `0600`) for desktop bars, scripts, and the TUI:

| Method & Endpoint | Description |
|---|---|
| `GET /v1/health` | Daemon health, version, and uptime |
| `GET /v1/status` | Compact snapshot (`state`, `active_uploads`, `queued_retries`, `error_count`, `total_files`, `total_bytes`, `paused`) |
| `GET /v1/targets` | Per-target stats, state, and last sync timestamp |
| `GET /v1/transfers` | Active uploads (progress %, bytes, speed) and recent activity |
| `GET /v1/retries` | Pending retry queue and last errors |
| `GET /v1/events` | Live **Server-Sent Events (SSE)** stream |
| `POST /v1/sync[?target=<name>]` | Trigger an immediate sync |
| `POST /v1/pause[?target=<name>]` | Pause syncing globally or for one target |
| `POST /v1/resume[?target=<name>]` | Resume syncing globally or for one target |
| `POST /v1/retries/flush` | Force immediate retry of queued failures |

---

## Noctalia / Niri Widget

[`integrations/noctalia-kura/`](integrations/noctalia-kura/) includes a native **Noctalia v5.6** Luau plugin (`plugin.toml`, `service.luau`, `widget.luau`, `panel.luau`) featuring:

- Custom pictographic TrueType Kitsune font (`kura-fox.ttf`): **howling animation** during active uploads and **sleeping fox** when idle.
- Attached **Mini UI panel** on left-click with live upload progress bars, targets, retries, and Sync/Pause/Retry buttons (right-click triggers immediate sync).
- Automatic desktop error notifications via `noctalia.notifyError`.

### Install Plugin
```bash
ln -sfn "$(pwd)/integrations/noctalia-kura" ~/.config/noctalia/plugins/kura
noctalia plugins lint ~/.config/noctalia/plugins/kura
```
Then enable `"daviribeiro/kura"` and add `"kura"` to your bar in `~/.local/state/noctalia/settings.toml`.

---

## Security & Emergency Recovery

- Private keys (`~/.config/kura/age.key`), credentials (`~/.aws/credentials`), and the Unix socket enforce strict `0600` permissions.
- The local HTTP API binds strictly to `127.0.0.1`.
- Because Kura uses standard `age` encryption format, any file downloaded directly from R2 can be decrypted in an emergency even without Kura:
  ```bash
  age -d -i ~/.config/kura/age.key downloaded-file > restored-file
  ```

---

## Development

```bash
make test    # go test -count=1 -race ./...
make vet     # go vet ./...
make build   # build ./kura binary
make install # build and install to ~/.local/bin/kura
```
