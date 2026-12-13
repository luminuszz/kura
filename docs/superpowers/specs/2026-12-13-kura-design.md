# Kura — File Sync & Encrypted Backup Service Design Spec

**Date:** 2026-12-13
**Stack:** Go 1.27+ (single static binary)

## 1. Overview
Kura is a background file synchronization and encrypted backup daemon written in Go. It watches local directories, encrypts files client-side (optional per target), and syncs them to S3-compatible object storage—specifically optimized for **Cloudflare R2**—while exposing a local REST + SSE API for desktop widgets (Niri / Noctalia) and an interactive TUI dashboard (`kura ui`).

## 2. Core Architecture & Sync Model
- **Direction:** Unidirectional (`Local -> S3/R2`) in real time via `fsnotify` + initial startup reconciliation.
- **Restore (`kura restore`):** Manual on-demand pull. Safe by default: skips identical files (SHA-256 match), downloads missing files, refuses to overwrite locally modified files unless `--force` is passed. Supports `--target`, `--prefix`, `--output`, `--force`, `--dry-run`.
- **Deletions:** Configurable per target via `delete_remote` (default `false` = safe backup; `true` = mirror local deletions to S3).
- **Edge cases:** Symlinks ignored by default, empty directories ignored, configurable `debounce_ms` (default `500`), `max_concurrency` (default `4`), `max_file_size` (default `0` = unlimited).

## 3. Cloudflare R2 & S3 Compatibility
- Endpoint via `endpoint` or shortcut `r2_account_id` -> `https://<account_id>.r2.cloudflarestorage.com`.
- Region defaults to `"auto"` when `r2_account_id` or an `.r2.cloudflarestorage.com` endpoint is used; otherwise `"us-east-1"` or configured `region`.
- `force_path_style` configurable (default `false`).
- Credentials via AWS default chain (`~/.aws/credentials`, `aws_profile`, env vars `AWS_ACCESS_KEY_ID` / `AWS_SECRET_ACCESS_KEY`). Never stored in `config.yaml`.
- `RequestChecksumCalculationWhenRequired` and `ResponseChecksumValidationWhenRequired` enabled on `aws-sdk-go-v2` S3 client.
- R2-specific restrictions enforced in `kura validate` and upload logic:
  - Only `STANDARD` and `STANDARD_IA` storage classes allowed for R2 endpoints.
  - No `x-amz-server-side-encryption-*`, no ACL headers, no object tagging, no object locking.
  - Multipart chunk size configurable (`multipart_chunk_size_mb`, default `32`, minimum `5`). All parts except the last have equal size.

## 4. Client-Side Encryption (E2EE)
- Optional per target (`encryption.enabled: true`).
- Uses `filippo.io/age` (`age.Encrypt` / `age.Decrypt` streaming).
- Encrypts file contents only; S3 object keys/paths remain readable.
- Key loaded from `encryption.key_file` (must have `0600` permissions, validated at load) or `KURA_AGE_KEY` / `KURA_AGE_KEY_FILE` env vars.
- Object metadata stored on S3:
  - `x-amz-meta-kura-encrypted`: `"true"` or `"false"`
  - `x-amz-meta-kura-sha256`: plaintext SHA-256 hex digest

## 5. Configuration (`~/.config/kura/config.yaml`, overridable via `--config`)
- YAML format with `api`, `defaults`, and `targets` list.
- `api`: `listen_addr` (default `127.0.0.1:4731`), `unix_socket` (default `/run/user/$UID/kura.sock`, empty to disable).
- `defaults`: inheritable settings (`debounce_ms`, `max_concurrency`, `multipart_chunk_size_mb`, `max_file_size`, `delete_remote`, `respect_gitignore`, `storage_class`, `include_files`, `exclude_files`, `exclude_files_types`).
- **Filter precedence:**
  1. `exclude_files` (doublestar globs `**`) and `exclude_files_types` (normalized extensions, e.g. `.tmp` or `tmp`, case-insensitive) **always win** over `include_files`.
  2. `.gitignore` rules (when `respect_gitignore: true`) also exclude matching files.
  3. If `include_files` is non-empty, only files matching at least one `include_files` glob are included. If empty, all non-excluded files are included.
- Hot-reload of `config.yaml` in `kura daemon` via file watcher and `SIGHUP`.

## 6. Local State & Reliability (`~/.local/share/kura/state.db`)
- Pure-Go SQLite (`modernc.org/sqlite`).
- Tracks synced files: `(target, rel_path, size, mtime_ns, sha256, remote_key, encrypted, synced_at)`.
- Tracks persistent retry queue: `(id, target, rel_path, op, attempts, next_retry_at, last_error, created_at)` with exponential backoff.
- Tracks recent activity/transfers for `status` and API.

## 7. Local API (for Niri / Noctalia & TUI)
- Served by `kura daemon` on HTTP (`127.0.0.1:4731`) and optional Unix Socket (`0600`).
- **REST Endpoints:**
  - `GET /v1/health` -> `{status, version, uptime_seconds}`
  - `GET /v1/status` -> `{state, active_uploads, queued_retries, error_count, total_files, total_bytes, paused}`
  - `GET /v1/targets` -> list of targets with `{name, local_path, bucket, state, paused, file_count, total_bytes, last_sync_at, last_error}`
  - `GET /v1/transfers` -> `{active: [...], recent: [...]}`
  - `GET /v1/retries` -> list of pending retries & errors
  - `GET /v1/events` -> SSE stream (`transfer.started`, `transfer.progress`, `transfer.completed`, `transfer.failed`, `target.state`, `daemon.state`)
  - `POST /v1/pause` (optional `?target=<name>`)
  - `POST /v1/resume` (optional `?target=<name>`)
  - `POST /v1/sync` (optional `?target=<name>`)
  - `POST /v1/retries/flush`

## 8. CLI & TUI
- `kura init`: generates starter `~/.config/kura/config.yaml` (R2-ready template).
- `kura keygen`: generates `age` X25519 identity file with `0600` permissions.
- `kura validate`: validates YAML, filter globs, R2 storage class rules, key permissions, and S3 bucket connectivity (`HeadBucket` / `ListObjectsV2` with `MaxKeys=1`).
- `kura sync [--target] [--dry-run]`: one-shot sync.
- `kura restore [--target] [--prefix] [--output] [--force] [--dry-run]`: safe restore with automatic `age` decryption.
- `kura daemon`: runs watcher + reconciler + worker pool + API + hot-reload.
- `kura ui`: interactive Bubble Tea + Lip Gloss dashboard connected to daemon HTTP + SSE.
- `kura status [--json]`: quick CLI snapshot (queries daemon API if running, or reads `state.db` offline).
- `kura service <install|start|stop|status|uninstall>`: manages `systemd --user` unit.
