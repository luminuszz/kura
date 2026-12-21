package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/daviribeiro/kura/internal/config"
	"github.com/daviribeiro/kura/internal/events"
	"github.com/daviribeiro/kura/internal/filter"
	"github.com/daviribeiro/kura/internal/s3client"
	"github.com/daviribeiro/kura/internal/state"
	"github.com/daviribeiro/kura/internal/syncer"
)

func execCLI(t *testing.T, args ...string) (string, error) {
	t.Helper()
	cmd := NewRootCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return out.String(), err
}

func TestInitCommand(t *testing.T) {
	tmp := t.TempDir()
	cfgPath := filepath.Join(tmp, "nested", "kura", "config.yaml")

	out, err := execCLI(t, "init", "--config", cfgPath)
	if err != nil {
		t.Fatalf("init failed: %v (output: %s)", err, out)
	}

	data, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read generated config: %v", err)
	}
	if !strings.Contains(string(data), "targets:") {
		t.Fatalf("expected default config YAML, got:\n%s", string(data))
	}

	// Refuse overwrite without --force.
	if err := os.WriteFile(cfgPath, []byte("custom: true\n"), 0o644); err != nil {
		t.Fatalf("write sentinel: %v", err)
	}
	if _, err := execCLI(t, "init", "--config", cfgPath); err == nil {
		t.Fatalf("expected error when overwriting existing config without --force")
	}
	afterRefuse, _ := os.ReadFile(cfgPath)
	if string(afterRefuse) != "custom: true\n" {
		t.Fatalf("config was overwritten despite missing --force")
	}

	// Overwrite with --force.
	if out, err := execCLI(t, "init", "--force", "--config", cfgPath); err != nil {
		t.Fatalf("init --force failed: %v (output: %s)", err, out)
	}
	afterForce, _ := os.ReadFile(cfgPath)
	if !strings.Contains(string(afterForce), "targets:") {
		t.Fatalf("expected default config YAML after --force, got:\n%s", string(afterForce))
	}
}

func TestKeygenCommand(t *testing.T) {
	tmp := t.TempDir()
	keyPath := filepath.Join(tmp, "keys", "age.key")

	out, err := execCLI(t, "keygen", "--out", keyPath)
	if err != nil {
		t.Fatalf("keygen failed: %v (output: %s)", err, out)
	}

	info, err := os.Stat(keyPath)
	if err != nil {
		t.Fatalf("stat key file: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("expected 0600 permissions, got %04o", perm)
	}

	if !strings.Contains(out, "age1") {
		t.Fatalf("expected public key in output, got:\n%s", out)
	}
	if !strings.Contains(out, "config.yaml") {
		t.Fatalf("expected reminder about config.yaml in output, got:\n%s", out)
	}
}

func TestValidateOfflineCommand(t *testing.T) {
	tmp := t.TempDir()
	localDir := filepath.Join(tmp, "docs")
	if err := os.MkdirAll(localDir, 0o755); err != nil {
		t.Fatalf("mkdir localDir: %v", err)
	}

	cfgPath := filepath.Join(tmp, "config.yaml")
	validYAML := `api:
  listen_addr: "127.0.0.1:0"
  unix_socket: ""
state_db: "` + filepath.ToSlash(filepath.Join(tmp, "state.db")) + `"
targets:
  - name: "docs"
    local_path: "` + filepath.ToSlash(localDir) + `"
    bucket: "test-bucket"
    prefix: "docs/"
    exclude_files:
      - "*.tmp"
`
	if err := os.WriteFile(cfgPath, []byte(validYAML), 0o644); err != nil {
		t.Fatalf("write valid config: %v", err)
	}

	out, err := execCLI(t, "validate", "--offline", "--config", cfgPath)
	if err != nil {
		t.Fatalf("validate --offline failed: %v (output: %s)", err, out)
	}

	// Invalid config (missing targets).
	badCfgPath := filepath.Join(tmp, "bad.yaml")
	if err := os.WriteFile(badCfgPath, []byte("targets: []\n"), 0o644); err != nil {
		t.Fatalf("write bad config: %v", err)
	}
	if _, err := execCLI(t, "validate", "--offline", "--config", badCfgPath); err == nil {
		t.Fatalf("expected validate to fail on empty targets")
	}
}

func TestStatusJSONOfflineFallback(t *testing.T) {
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "state.db")
	localDir := filepath.Join(tmp, "docs")
	if err := os.MkdirAll(localDir, 0o755); err != nil {
		t.Fatalf("mkdir localDir: %v", err)
	}

	st, err := state.Open(dbPath)
	if err != nil {
		t.Fatalf("open state db: %v", err)
	}
	ctx := context.Background()
	if err := st.UpsertFile(ctx, state.FileRecord{
		Target:    "docs",
		RelPath:   "hello.txt",
		Size:      42,
		MtimeNS:   time.Now().UnixNano(),
		SHA256:    "abc123",
		RemoteKey: "docs/hello.txt",
		SyncedAt:  time.Now().UTC(),
	}); err != nil {
		t.Fatalf("upsert file: %v", err)
	}
	if err := st.EnqueueRetry(ctx, "docs", "fail.txt", "upload", "network down", time.Minute); err != nil {
		t.Fatalf("enqueue retry: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("close state db: %v", err)
	}

	cfgPath := filepath.Join(tmp, "config.yaml")
	cfgYAML := `api:
  listen_addr: "127.0.0.1:59999"
  unix_socket: "` + filepath.ToSlash(filepath.Join(tmp, "nonexistent.sock")) + `"
state_db: "` + filepath.ToSlash(dbPath) + `"
targets:
  - name: "docs"
    local_path: "` + filepath.ToSlash(localDir) + `"
    bucket: "test-bucket"
`
	if err := os.WriteFile(cfgPath, []byte(cfgYAML), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}

	out, err := execCLI(t, "status", "--json", "--config", cfgPath)
	if err != nil {
		t.Fatalf("status --json failed: %v (output: %s)", err, out)
	}

	var parsed StatusOutput
	if err := json.Unmarshal([]byte(out), &parsed); err != nil {
		t.Fatalf("unmarshal status JSON: %v\noutput:\n%s", err, out)
	}
	if parsed.Online {
		t.Fatalf("expected online=false when daemon is not running")
	}
	if parsed.Status.TotalFiles != 1 || parsed.Status.TotalBytes != 42 {
		t.Fatalf("unexpected totals: %+v", parsed.Status)
	}
	if parsed.Status.QueuedRetries != 1 || len(parsed.Retries) != 1 {
		t.Fatalf("expected 1 queued retry, got status=%d len=%d", parsed.Status.QueuedRetries, len(parsed.Retries))
	}
	if len(parsed.Targets) != 1 || parsed.Targets[0].Name != "docs" || parsed.Targets[0].FileCount != 1 {
		t.Fatalf("unexpected targets: %+v", parsed.Targets)
	}
}

func TestValidateOfflineMissingLocalPath(t *testing.T) {
	tmp := t.TempDir()
	missingDir := filepath.Join(tmp, "does-not-exist")
	cfgPath := filepath.Join(tmp, "missing-dir.yaml")
	cfgYAML := `api:
  listen_addr: "127.0.0.1:0"
  unix_socket: ""
state_db: "` + filepath.ToSlash(filepath.Join(tmp, "state.db")) + `"
targets:
  - name: "docs"
    local_path: "` + filepath.ToSlash(missingDir) + `"
    bucket: "test-bucket"
`
	if err := os.WriteFile(cfgPath, []byte(cfgYAML), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}

	if _, err := execCLI(t, "validate", "--offline", "--config", cfgPath); err == nil {
		t.Fatalf("expected validate --offline to fail on missing local_path directory")
	}

	// Also fail when local_path is a regular file instead of a directory.
	filePath := filepath.Join(tmp, "not-a-dir.txt")
	if err := os.WriteFile(filePath, []byte("hello"), 0o644); err != nil {
		t.Fatalf("write file: %v", err)
	}
	fileCfgPath := filepath.Join(tmp, "file-as-dir.yaml")
	fileCfgYAML := `api:
  listen_addr: "127.0.0.1:0"
  unix_socket: ""
state_db: "` + filepath.ToSlash(filepath.Join(tmp, "state.db")) + `"
targets:
  - name: "docs"
    local_path: "` + filepath.ToSlash(filePath) + `"
    bucket: "test-bucket"
`
	if err := os.WriteFile(fileCfgPath, []byte(fileCfgYAML), 0o644); err != nil {
		t.Fatalf("write file config: %v", err)
	}
	if _, err := execCLI(t, "validate", "--offline", "--config", fileCfgPath); err == nil {
		t.Fatalf("expected validate --offline to fail when local_path is not a directory")
	}
}

type blockingObjectStore struct {
	startedOnce sync.Once
	started     chan struct{}
	release     chan struct{}
}

func (b *blockingObjectStore) HeadBucket(context.Context) error { return nil }

func (b *blockingObjectStore) PutObject(ctx context.Context, _ s3client.PutInput) error {
	b.startedOnce.Do(func() { close(b.started) })
	select {
	case <-b.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (b *blockingObjectStore) GetObject(context.Context, string) (io.ReadCloser, s3client.ObjectMeta, error) {
	return nil, s3client.ObjectMeta{}, errors.New("not implemented")
}

func (b *blockingObjectStore) HeadObject(context.Context, string) (*s3client.ObjectMeta, error) {
	return nil, nil
}

func (b *blockingObjectStore) DeleteObject(context.Context, string) error { return nil }

func (b *blockingObjectStore) ListObjects(context.Context, string) ([]s3client.ObjectMeta, error) {
	return nil, nil
}

func (b *blockingObjectStore) ListMultipartUploads(context.Context, string) ([]s3client.MultipartUpload, error) {
	return nil, nil
}

func (b *blockingObjectStore) AbortMultipartUpload(context.Context, string, string) error {
	return nil
}

func TestDaemonControllerShutdownWaitsAndRejectsTriggers(t *testing.T) {
	tmp := t.TempDir()
	localDir := filepath.Join(tmp, "docs")
	if err := os.MkdirAll(localDir, 0o755); err != nil {
		t.Fatalf("mkdir localDir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(localDir, "hello.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatalf("write sample file: %v", err)
	}

	st, err := state.Open(filepath.Join(tmp, "state.db"))
	if err != nil {
		t.Fatalf("open state db: %v", err)
	}
	defer st.Close()

	tc := config.TargetConfig{
		Name:                 "docs",
		LocalPath:            localDir,
		Bucket:               "test-bucket",
		MaxConcurrency:       1,
		MultipartChunkSizeMB: 32,
		StorageClass:         "STANDARD",
	}
	cfg := &config.Config{
		Targets: []config.TargetConfig{tc},
	}
	matcher, err := filter.New(localDir, filter.Rules{})
	if err != nil {
		t.Fatalf("compile filter: %v", err)
	}

	store := &blockingObjectStore{
		started: make(chan struct{}),
		release: make(chan struct{}),
	}
	runtimes := map[string]*syncer.TargetRuntime{
		"docs": {
			Config:  tc,
			Store:   store,
			Matcher: matcher,
		},
	}

	bus := events.NewBus()
	engine := syncer.New(cfg, st, bus, runtimes)
	baseCtx, cancel := context.WithCancel(context.Background())
	defer cancel()

	ctrl := &daemonController{
		baseCtx: baseCtx,
		cfg:     cfg,
		store:   st,
		bus:     bus,
		engine:  engine,
		logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
	}

	if err := ctrl.TriggerSync(context.Background(), "docs"); err != nil {
		t.Fatalf("TriggerSync failed: %v", err)
	}

	select {
	case <-store.started:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for in-flight PutObject to start")
	}

	waitDone := make(chan struct{})
	go func() {
		defer close(waitDone)
		ctrl.Wait()
	}()

	// Wait() must block while background sync is in-flight.
	select {
	case <-waitDone:
		t.Fatalf("ctrl.Wait() returned before in-flight background sync completed")
	case <-time.After(50 * time.Millisecond):
	}

	// Triggers after shutdown starts must be rejected.
	if err := ctrl.TriggerSync(context.Background(), "docs"); err == nil {
		t.Fatalf("expected TriggerSync to fail during/after shutdown")
	}
	if err := ctrl.FlushRetries(context.Background()); err == nil {
		t.Fatalf("expected FlushRetries to fail during/after shutdown")
	}

	// Releasing the in-flight upload (and cancelling baseCtx) must allow Wait() to return.
	close(store.release)
	cancel()

	select {
	case <-waitDone:
	case <-time.After(3 * time.Second):
		t.Fatalf("ctrl.Wait() did not return after in-flight work finished")
	}
}
