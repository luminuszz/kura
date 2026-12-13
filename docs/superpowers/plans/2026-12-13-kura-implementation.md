# Kura Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:dispatching-parallel-agents for independent waves. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Build Kura, a Go background file sync & E2EE backup service for Cloudflare R2 / S3 with local REST+SSE API for Niri/Noctalia widgets and an interactive Bubble Tea TUI.

**Architecture:** Modular Go packages under `internal/` with clear interfaces (`ObjectStore`, `StateStore`, `EventBus`, `Controller`) enabling parallel implementation and unit testing without live S3. A single static binary `kura` exposes CLI commands, the background daemon, and the TUI.

**Tech Stack:** Go 1.27, `aws-sdk-go-v2`, `fsnotify`, `filippo.io/age`, `modernc.org/sqlite`, `bmatcuk/doublestar/v4`, `spf13/cobra`, `gopkg.in/yaml.v3`, `charmbracelet/bubbletea`, `charmbracelet/lipgloss`, `charmbracelet/bubbles`.

**Spec:** `docs/superpowers/specs/2026-12-13-kura-design.md`

## Global Constraints
- Go module path: `github.com/daviribeiro/kura`
- Target Go version: `1.24`+ (running on `1.27`)
- R2 compatibility: default region `"auto"` for R2 endpoints; only `STANDARD` and `STANDARD_IA` storage classes allowed on R2; never send `x-amz-server-side-encryption-*`, ACL, tagging, or object-lock headers; `RequestChecksumCalculationWhenRequired` and `ResponseChecksumValidationWhenRequired` on S3 client.
- Default `multipart_chunk_size_mb`: `32` (minimum `5`).
- Default `delete_remote`: `false`; `respect_gitignore`: `false`; `debounce_ms`: `500`; `max_concurrency`: `4`.
- Default API listen address: `127.0.0.1:4731`; Unix socket: `/run/user/$UID/kura.sock` (`0600`).
- Age key files must have `0600` permissions; never store credentials or age keys in `config.yaml`.
- Conventional Commits (`feat:`, `fix:`, `chore:`, `refactor:`, `test:`) on all commits.

---

### Task 1: Project Scaffold & Event Bus (`internal/events`)
**Files:**
- Create: `go.mod`, `internal/events/bus.go`, `internal/events/bus_test.go`

**Interfaces:**
- Produces:
  - `events.EventType` (`transfer.started`, `transfer.progress`, `transfer.completed`, `transfer.failed`, `target.state`, `daemon.state`)
  - `events.Event` struct (`Type`, `Target`, `RelPath`, `BytesTransferred`, `TotalBytes`, `SpeedBps`, `State`, `Error`, `Timestamp`)
  - `events.Bus` (`NewBus()`, `Publish(Event)`, `Subscribe() (<-chan Event, func())`)

- [ ] **Step 1:** Initialize `go.mod` (`github.com/daviribeiro/kura`) and fetch core dependencies.
- [ ] **Step 2:** Write `internal/events/bus_test.go` testing publish/subscribe, non-blocking slow subscribers, and unsubscribe cleanup.
- [ ] **Step 3:** Implement `internal/events/bus.go` and verify `go test ./internal/events/...` passes.
- [ ] **Step 4:** Commit scaffold + `internal/events`.

---

### Task 2: Configuration (`internal/config`) — Parallel Wave 2
**Files:**
- Create: `internal/config/config.go`, `internal/config/config_test.go`

**Interfaces:**
- Produces:
  - `config.Config`, `config.APIConfig`, `config.DefaultsConfig`, `config.TargetConfig`, `config.EncryptionConfig`
  - `config.Load(path string) (*Config, error)`
  - `config.DefaultConfigYAML() string`
  - `(c *Config) Validate() error`
  - `(t *TargetConfig) EffectiveEndpoint() string`, `(t *TargetConfig) EffectiveRegion() string`, `(t *TargetConfig) IsR2() bool`

- [ ] **Step 1:** Write `internal/config/config_test.go` covering defaults inheritance, `r2_account_id` -> endpoint + `"auto"` region, R2 invalid storage class rejection (`GLACIER`), `multipart_chunk_size_mb < 5` rejection, `~` path expansion, and `DefaultConfigYAML()`.
- [ ] **Step 2:** Implement `internal/config/config.go` and run `go test ./internal/config/...`.

---

### Task 3: File Filtering (`internal/filter`) — Parallel Wave 2
**Files:**
- Create: `internal/filter/filter.go`, `internal/filter/filter_test.go`

**Interfaces:**
- Produces:
  - `filter.Rules` struct (`IncludeFiles`, `ExcludeFiles`, `ExcludeFileTypes`, `RespectGitignore`)
  - `filter.New(root string, rules Rules) (*Matcher, error)`
  - `(m *Matcher) Match(relPath string, isDir bool) bool`

- [ ] **Step 1:** Write `internal/filter/filter_test.go` covering: empty `include_files` includes all, populated `include_files` acts as allowlist, `exclude_files` and `exclude_files_types` (`.tmp` and `tmp`, case-insensitive) always override `include_files`, `**` globs, and `.gitignore` support when `RespectGitignore` is true.
- [ ] **Step 2:** Implement `internal/filter/filter.go` using `bmatcuk/doublestar/v4` and run `go test ./internal/filter/...`.

---

### Task 4: Client-Side Encryption (`internal/crypto`) — Parallel Wave 2
**Files:**
- Create: `internal/crypto/age.go`, `internal/crypto/age_test.go`

**Interfaces:**
- Produces:
  - `crypto.GenerateKeyFile(path string) (publicKey string, err error)` (writes `0600`)
  - `crypto.LoadIdentity(keyFile string) (*age.X25519Identity, error)` (checks `0600` on file, also supports `KURA_AGE_KEY` / `KURA_AGE_KEY_FILE`)
  - `crypto.EncryptStream(dst io.Writer, src io.Reader, recipient age.Recipient) error`
  - `crypto.DecryptStream(dst io.Writer, src io.Reader, identity age.Identity) error`
  - `crypto.HashFileSHA256(path string) (string, int64, error)`

- [ ] **Step 1:** Write `internal/crypto/age_test.go` covering keygen (`0600` mode check), rejecting world-readable key files (`0644`), round-trip streaming encrypt/decrypt, and SHA-256 file hashing.
- [ ] **Step 2:** Implement `internal/crypto/age.go` and run `go test ./internal/crypto/...`.

---

### Task 5: Local State & Retry Queue (`internal/state`) — Parallel Wave 2
**Files:**
- Create: `internal/state/sqlite.go`, `internal/state/sqlite_test.go`

**Interfaces:**
- Produces:
  - `state.FileRecord`, `state.RetryRecord`, `state.ActivityRecord`, `state.TargetStats`
  - `state.Store` interface + `state.SQLiteStore` (`Open(dbPath string) (*SQLiteStore, error)`, `Close() error`, `GetFile`, `UpsertFile`, `DeleteFile`, `ListFilesByTarget`, `GetTargetStats`, `EnqueueRetry`, `DueRetries`, `DeleteRetry`, `ListRetries`, `RecordActivity`, `RecentActivity`)

- [ ] **Step 1:** Write `internal/state/sqlite_test.go` covering schema migration, file upsert/get/delete, target stats aggregation, retry enqueue/backoff/due/delete, and recent activity.
- [ ] **Step 2:** Implement `internal/state/sqlite.go` with `modernc.org/sqlite` (WAL mode) and run `go test ./internal/state/...`.

---

### Task 6: S3 / Cloudflare R2 Client (`internal/s3client`) — Parallel Wave 3
**Files:**
- Create: `internal/s3client/store.go`, `internal/s3client/store_test.go`

**Interfaces:**
- Consumes: `config.TargetConfig`
- Produces:
  - `s3client.ObjectMeta` (`Key`, `Size`, `ETag`, `Encrypted`, `PlaintextSHA256`, `LastModified`)
  - `s3client.ObjectStore` interface (`HeadBucket`, `PutObject`, `GetObject`, `HeadObject`, `DeleteObject`, `ListObjects`)
  - `s3client.NewS3Store(ctx context.Context, target config.TargetConfig) (*S3Store, error)`
  - `s3client.ProgressReader` helper for tracking upload bytes/speed

- [ ] **Step 1:** Write `internal/s3client/store_test.go` testing R2 endpoint/region/checksum client options, `PutObject` vs multipart upload threshold (`multipart_chunk_size_mb`), metadata headers (`x-amz-meta-kura-encrypted`, `x-amz-meta-kura-sha256`), and `ProgressReader`.
- [ ] **Step 2:** Implement `internal/s3client/store.go` using `aws-sdk-go-v2` and run `go test ./internal/s3client/...`.

---

### Task 7: Filesystem Watcher & Debouncer (`internal/watcher`) — Parallel Wave 3
**Files:**
- Create: `internal/watcher/watcher.go`, `internal/watcher/watcher_test.go`

**Interfaces:**
- Produces:
  - `watcher.Op` (`OpUpsert`, `OpRemove`)
  - `watcher.Event` (`Target string`, `AbsPath string`, `Op Op`)
  - `watcher.Manager` (`New(debounce time.Duration, onEvent func(Event))`, `AddRoot(target, root string) error`, `RemoveTarget(target string)`, `Start(ctx context.Context) error`)

- [ ] **Step 1:** Write `internal/watcher/watcher_test.go` covering recursive directory watching, new subdirectory auto-registration, per-path debouncing (coalescing rapid writes into 1 event), and delete events.
- [ ] **Step 2:** Implement `internal/watcher/watcher.go` using `fsnotify` and run `go test ./internal/watcher/...`.

---

### Task 8: Systemd User Service (`internal/service`) — Parallel Wave 3
**Files:**
- Create: `internal/service/systemd.go`, `internal/service/systemd_test.go`

**Interfaces:**
- Produces:
  - `service.RenderUnit(binPath, configPath string) string`
  - `service.Install(binPath, configPath string) error`
  - `service.Uninstall() error`
  - `service.Start() error`, `service.Stop() error`, `service.Status() (string, error)`

- [ ] **Step 1:** Write `internal/service/systemd_test.go` verifying unit file rendering (ExecStart, Restart=on-failure, XDG paths) and dry unit file generation in a temp dir.
- [ ] **Step 2:** Implement `internal/service/systemd.go` and run `go test ./internal/service/...`.

---

### Task 9: Sync Engine & Restore (`internal/syncer`)
**Files:**
- Create: `internal/syncer/engine.go`, `internal/syncer/restore.go`, `internal/syncer/engine_test.go`

**Interfaces:**
- Consumes: `config.Config`, `filter.Matcher`, `crypto`, `state.Store`, `s3client.ObjectStore`, `events.Bus`
- Produces:
  - `syncer.Engine` (`New(...)`, `SyncAll(ctx, dryRun)`, `SyncTarget(ctx, name, dryRun)`, `HandleFileEvent(ctx, target, relPath, op)`, `ProcessRetries(ctx)`, `FlushRetries(ctx)`, `Pause(target)`, `Resume(target)`, `IsPaused(target)`, `Snapshot()`)
  - `syncer.Restore(ctx, opts RestoreOptions) (*RestoreResult, error)`

- [ ] **Step 1:** Write `internal/syncer/engine_test.go` using an in-memory mock `ObjectStore` + temp SQLite: initial reconciliation, skipping unchanged files (same size/mtime or SHA-256), uploading encrypted & unencrypted files, `delete_remote: false` vs `true`, retry enqueue on upload error, pause/resume, and safe `Restore` (skip identical, refuse overwrite modified without `--force`, overwrite with `--force`, decrypt `age`).
- [ ] **Step 2:** Implement `internal/syncer/engine.go` and `internal/syncer/restore.go`, run `go test ./internal/syncer/...`.

---

### Task 10: Local REST + SSE API & Client (`internal/api`) — Parallel Wave 5
**Files:**
- Create: `internal/api/types.go`, `internal/api/server.go`, `internal/api/client.go`, `internal/api/server_test.go`

**Interfaces:**
- Consumes: `events.Bus`, `state.Store`
- Produces:
  - `api.Controller` interface (`Snapshot()`, `Targets()`, `ActiveTransfers()`, `RecentActivity()`, `Retries()`, `Pause(target)`, `Resume(target)`, `TriggerSync(target)`, `FlushRetries()`)
  - `api.Server` (`NewServer(listenAddr, unixSock string, ctrl Controller, bus *events.Bus)`, `Start(ctx) error`)
  - `api.Client` (`NewClient(baseURL, unixSock string)`, `Status(ctx)`, `Targets(ctx)`, `Transfers(ctx)`, `Retries(ctx)`, `SubscribeEvents(ctx)`, `Pause(ctx, target)`, `Resume(ctx, target)`, `TriggerSync(ctx, target)`, `FlushRetries(ctx)`)

- [ ] **Step 1:** Write `internal/api/server_test.go` testing all REST endpoints (`/v1/health`, `/v1/status`, `/v1/targets`, `/v1/transfers`, `/v1/retries`, `/v1/pause`, `/v1/resume`, `/v1/sync`, `/v1/retries/flush`), SSE `/v1/events` streaming, and Unix socket listener (`0600`).
- [ ] **Step 2:** Implement `internal/api/types.go`, `internal/api/server.go`, `internal/api/client.go` and run `go test ./internal/api/...`.

---

### Task 11: Interactive TUI Dashboard (`internal/tui`) — Parallel Wave 5
**Files:**
- Create: `internal/tui/model.go`, `internal/tui/view.go`, `internal/tui/model_test.go`

**Interfaces:**
- Consumes: `api.Client`, `api.StatusResponse`, `api.TargetStatus`, `api.TransfersResponse`, `api.RetryItem`, `events.Event`
- Produces:
  - `tui.Run(client *api.Client) error`

- [ ] **Step 1:** Write `internal/tui/model_test.go` testing Bubble Tea `Update` state transitions for SSE events (`transfer.started`, `transfer.progress`, `transfer.completed`), tab switching (`1-4`/`tab`), and keybindings (`p`, `s`, `r`, `q`).
- [ ] **Step 2:** Implement `internal/tui/model.go` & `internal/tui/view.go` with Bubble Tea + Lip Gloss + Bubbles progress bar, run `go test ./internal/tui/...`.

---

### Task 12: CLI Commands (`internal/cli` & `cmd/kura/main.go`)
**Files:**
- Create: `cmd/kura/main.go`, `internal/cli/root.go`, `internal/cli/commands.go`, `internal/cli/daemon.go`, `internal/cli/commands_test.go`

**Interfaces:**
- Consumes: all `internal/*` packages
- Produces: Cobra CLI (`init`, `keygen`, `validate`, `sync`, `restore`, `daemon`, `ui`, `status`, `service`)

- [ ] **Step 1:** Write `internal/cli/commands_test.go` testing `init`, `keygen`, `validate`, `status --json` against temp config/db.
- [ ] **Step 2:** Implement `cmd/kura/main.go` and `internal/cli/*.go` (including daemon hot-reload on config change / `SIGHUP` and `slog` structured logging).
- [ ] **Step 3:** Run `go test ./...` and `go build -o kura ./cmd/kura`.
- [ ] **Step 4:** Commit & verify final binary.
