package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/daviribeiro/kura/internal/state"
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
