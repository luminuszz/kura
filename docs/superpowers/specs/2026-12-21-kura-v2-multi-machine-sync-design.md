# Kura v2 — Multi-Machine Bidirectional Sync Design Spec

**Date:** 2026-12-21
**Status:** Draft (Approved for Future Implementation)
**Scope:** Architectural extension to [Kura v1 Design Spec](2026-12-13-kura-design.md)

---

## 1. Overview & Goals

Kura v1 provides unidirectional real-time backup (`Local -> R2/S3`) with manual `kura restore`. Kura v2 introduces **optional per-target bidirectional synchronization (`Local <-> R2/S3`)** across multiple machines (e.g., desktop + laptop) using **zero additional infrastructure** beyond the existing Cloudflare R2 / S3 bucket.

### Design Principles
- **100% Backwards-Compatible:** Existing targets default to `mode: "backup"` (v1 behavior unchanged).
- **Zero Extra Infrastructure:** Direct client-to-R2 communication using 3-way reconciliation (`Local`, `SQLite Baseline`, `Remote`) and R2 Conditional Operations (`If-Match` / `If-None-Match`).
- **Zero Data Loss:** Concurrent edits never silently overwrite each other; conflicts preserve both versions via deterministic conflict copies, and remote deletions move local files to Trash by default.
- **R2 Cost-Aware:** Uses `ListObjectsV2` ETag comparisons (zero `HeadObject` calls for unchanged files) to stay well inside R2's free Class A operation tier.

### Non-Goals
- Real-time sub-second server push (requires a custom backend/Worker + Queue; out of scope for v2).
- Block-level delta sync or deduplicated repository format (keeps `1 file = 1 S3 object` and emergency decryption with standard `age -d`).

---

## 2. Configuration Schema Extensions

New optional fields in `~/.config/kura/config.yaml` (inheritable from `defaults` into `targets`):

```yaml
defaults:
  mode: "backup"                  # "backup" (default, v1) | "bidirectional"
  remote_poll_interval_seconds: 180 # polling interval for bidirectional targets (min: 30)
  remote_delete_policy: "trash"   # "trash" (default) | "delete" | "ignore"
  machine_id: ""                  # defaults to sanitized os.Hostname()

targets:
  - name: "documentos"
    local_path: "~/Documentos"
    bucket: "kura-storage"
    prefix: "documentos/"
    r2_account_id: "your-cloudflare-account-id"
    aws_profile: "r2"
    mode: "bidirectional"
    remote_poll_interval_seconds: 180
    remote_delete_policy: "trash"
    encryption:
      enabled: true
      key_file: "~/.config/kura/age.key" # same key file shared securely across machines
```

### Validation Rules
- `mode` must be `"backup"` or `"bidirectional"`.
- `remote_delete_policy` must be `"trash"`, `"delete"`, or `"ignore"`.
- When `mode == "bidirectional"`: `remote_poll_interval_seconds` must be `>= 30` (protects against accidental R2 Class A bill spikes).
- In `bidirectional` mode, `delete_remote` is implicitly enabled for clean local deletions (propagated to R2 so peer machines observe the removal).

---

## 3. SQLite State Schema Evolution (`state.db`)

Incremental `ALTER TABLE` / `CREATE TABLE IF NOT EXISTS` migrations (backwards-compatible with existing v1 databases):

1. **Extend `files` table** to store the remote baseline version:
   ```sql
   ALTER TABLE files ADD COLUMN remote_etag TEXT NOT NULL DEFAULT '';
   ALTER TABLE files ADD COLUMN remote_last_modified_ns INTEGER NOT NULL DEFAULT 0;
   ```
   - On first v2 startup for a `bidirectional` target, any existing v1 row with `remote_etag == ''` is bootstrapped by matching its `remote_key` against the first `ListObjectsV2` snapshot (verifying plaintext SHA-256 via `HeadObject` only if `mtime`/size differ).

2. **Add `conflicts` table** for CLI, TUI, and Noctalia visibility:
   ```sql
   CREATE TABLE IF NOT EXISTS conflicts (
       id INTEGER PRIMARY KEY AUTOINCREMENT,
       target TEXT NOT NULL,
       rel_path TEXT NOT NULL,
       conflict_path TEXT NOT NULL,
       remote_etag TEXT NOT NULL,
       detected_at TEXT NOT NULL,
       resolved INTEGER NOT NULL DEFAULT 0
   );
   ```

---

## 4. Three-Way Reconciliation Algorithm

Every `remote_poll_interval_seconds` (and on daemon startup / manual `POST /v1/sync`), each `bidirectional` target runs a 3-way reconciliation comparing:
- **Local (`L`):** current filesystem state (`size`, `mtime`, lazy `sha256`).
- **Baseline (`B`):** last mutually synced state in `state.db` (`size`, `mtime`, `sha256`, `remote_etag`).
- **Remote (`R`):** current R2 bucket snapshot from `ListObjectsV2` (`key`, `size`, `etag`, `last_modified`).

### Decision Matrix

| # | Local (`L`) | Baseline (`B`) | Remote (`R`) | Action |
|---|---|---|---|---|
| 1 | Present, `L == B` | Present | Present, `R.etag == B.etag` | **No-op** (in sync) |
| 2 | Present | Absent | Absent | **Upload** with `If-None-Match: *` -> update `B` |
| 3 | Absent | Absent | Present | **Download** (+ decrypt if `age`) -> update `B` |
| 4 | Present, `L != B` | Present | Present, `R.etag == B.etag` | **Upload** with `If-Match: B.etag` -> update `B` |
| 5 | Present, `L == B` | Present | Present, `R.etag != B.etag` | **Download** (+ decrypt) atomically -> update `B` |
| 6 | Present, `L != B` | Present | Present, `R.etag != B.etag` | **Conflict check:** fetch `HeadObject` (`x-amz-meta-kura-sha256`). If `L.sha256 == R.sha256` -> fast-forward `B.etag = R.etag` (no conflict!). Else -> **Conflict Copy** (§5) |
| 7 | Present | Absent | Present | **Conflict check:** same SHA-256 check as #6; if identical -> adopt `B`; else -> **Conflict Copy** (§5) |
| 8 | Absent | Present | Present, `R.etag == B.etag` | **Local Delete:** `DeleteObject` on R2 -> remove `B` |
| 9 | Absent | Present | Present, `R.etag != B.etag` | **Delete vs Remote Edit:** remote edit wins -> **Download** `R` -> update `B` |
| 10 | Present, `L == B` | Present | Absent | **Remote Delete:** apply `remote_delete_policy` (`trash` / `delete` / `ignore`) -> remove `B` |
| 11 | Present, `L != B` | Present | Absent | **Local Edit vs Remote Delete:** local edit wins -> **Upload** with `If-None-Match: *` -> update `B` |

---

## 5. Conditional Writes, Conflict Copies & Echo Suppression

### 5.1 R2 Conditional Operations (`s3client`)
Extend `s3client.PutInput` with:
- `IfMatch string` — sent on updates (`PutObject` and `CompleteMultipartUpload`) using `B.remote_etag`.
- `IfNoneMatch string` — sent as `"*"` on creates.

If R2 returns HTTP **`412 Precondition Failed`** (or `ConditionalRequestConflict`), `PutObject` returns a typed `s3client.ErrPreconditionFailed`. The sync engine catches `ErrPreconditionFailed` and routes immediately to the **Conflict Copy** flow instead of retrying as an error.

### 5.2 Conflict Copy Semantics (Zero Data Loss)
When a true content conflict is detected (`L.sha256 != R.sha256`):
1. Rename the local conflicting file to:
   `<stem>.conflict-<machine_id>-<YYYYMMDD-HHMMSS><ext>`
   *(Guard: if `<relPath>` already contains `.conflict-`, do not recursively nest conflict suffixes; append a short counter instead.)*
2. Download the remote object to the canonical `<relPath>` (atomically via temp file + `os.Rename`) and update `B` with `R.etag` and `R.sha256`.
3. Upload the newly created conflict copy to R2 (with `If-None-Match: *`) so all peer machines see it.
4. Record a row in `conflicts` and publish `events.EventConflictDetected` (surfaced in TUI and Noctalia `noctalia.notifyError`).

### 5.3 Safe Local Deletion (`remote_delete_policy`)
- **`trash` (default):** moves the local file to the FreeDesktop XDG Trash (`~/.local/share/Trash/files/` + `.trashinfo` metadata), falling back to `<target_root>/.kura-trash/<timestamp>/<relPath>` if cross-filesystem rename fails. (`.kura-trash/**` is automatically excluded from sync.)
- **`delete`:** removes the local file via `os.Remove`.
- **`ignore`:** keeps the local file and removes its `B` row (note: without a tombstone, the next scan would re-upload unless ignored; therefore `ignore` marks the row `sync_ignored = 1` until locally modified again).

### 5.4 Watcher Echo Suppression
When Kura writes a downloaded file or moves a file to Trash during remote pull, `fsnotify` will emit `Write`/`Create`/`Remove` events for that path.
- Maintain an in-memory `suppressMap` keyed by `(target, relPath)` with `(expectedSize, expectedMtimeNS, expiresAt = now + 5s)`.
- `HandleFileEvent` skips events matching an active suppression entry (and consumes it), preventing upload-download feedback loops.

---

## 6. Multi-Machine E2EE (`age`) Considerations

- All machines participating in a `bidirectional` encrypted target share the **same `age` identity file** (`~/.config/kura/age.key`, `0600`), transferred out-of-band (e.g., password manager or USB).
- Because `age` uses a random per-upload file key/nonce, two machines encrypting identical plaintext produce different ciphertexts and different S3 ETags.
- **False-conflict prevention:** Before creating a conflict copy (Matrix cases #6 and #7), Kura reads `x-amz-meta-kura-sha256` via `HeadObject`. If the remote plaintext SHA-256 equals the local plaintext SHA-256, Kura adopts the remote `ETag` into `state.db` without downloading or creating a conflict copy.

---

## 7. Cloudflare R2 Cost & Performance Budget

- **Polling cost:** `ListObjectsV2` returns up to `1,000` objects per request (1 Class A op).
  - Example: `12,000` files = `12` Class A ops per poll.
  - At `remote_poll_interval_seconds: 180` (3 min) for 10h/day = `2,400` ops/day ≈ `72,000` ops/month — **7.2% of R2's 1,000,000 free Class A ops/month**.
- **Unchanged files:** `ListObjectsV2` already includes `ETag` and `Size`, so unchanged files require **0 `HeadObject` or `GetObject` calls**.

---

## 8. CLI, API, TUI & Noctalia Extensions

- **CLI:**
  - `kura conflicts [--target <name>]` — lists unresolved conflict copies recorded in `state.db`.
  - `kura conflicts resolve <id>` — marks a conflict as acknowledged/resolved (after the user merges/deletes the conflict file).
- **Local API:**
  - `GET /v1/status` adds `conflict_count` (`int`).
  - `GET /v1/targets` adds `mode` (`"backup" | "bidirectional"`).
  - `GET /v1/conflicts` returns unresolved conflicts.
  - `GET /v1/events` emits `conflict.detected`.
- **TUI & Noctalia:**
  - `kura ui` displays conflict count in the header and surfaces conflicts in the Retries/Errors tab.
  - `integrations/noctalia-kura/service.luau` triggers `noctalia.notifyError` when `conflict_count` increases.

---

## 9. Verification & Testing Strategy

1. **In-Memory Multi-Machine Harness (`internal/syncer/bidirectional_test.go`):**
   - Two independent `syncer.Engine` instances (`machine-a`, `machine-b`) with separate temp directories and SQLite `state.db` files sharing one mock `ObjectStore` that enforces `If-Match` / `If-None-Match` (`412 Precondition Failed`).
   - Cover all 11 matrix cases, including:
     - Concurrent edit conflict -> conflict copy created on both machines, zero bytes lost.
     - Identical plaintext uploaded by both machines with E2EE `age` -> fast-forward without false conflict.
     - Remote delete with `trash` policy -> file moved to trash, not lost.
     - Edit vs Delete -> local edit preserved and re-uploaded.
     - Watcher echo suppression -> downloaded file does not re-trigger an upload.
2. **S3Client Conditional Header Tests (`internal/s3client/store_test.go`):**
   - Verify `If-Match` and `If-None-Match` headers on `PutObject` and `CompleteMultipartUpload`, and HTTP `412` mapping to `ErrPreconditionFailed`.
3. **Race Detector:** All tests pass under `go test -count=1 -race ./...`.
