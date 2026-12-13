package service

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestUnitPath_Default(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("HOME", "/tmp/kura-test-home")

	got, err := UnitPath()
	if err != nil {
		t.Fatalf("UnitPath() unexpected error: %v", err)
	}

	want := filepath.Join("/tmp/kura-test-home", ".config", "systemd", "user", "kura.service")
	if got != want {
		t.Fatalf("UnitPath() = %q, want %q", got, want)
	}
}

func TestUnitPath_XDGConfigHome(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", "/tmp/kura-xdg-config")
	t.Setenv("HOME", "/tmp/kura-test-home")

	got, err := UnitPath()
	if err != nil {
		t.Fatalf("UnitPath() unexpected error: %v", err)
	}

	want := filepath.Join("/tmp/kura-xdg-config", "systemd", "user", "kura.service")
	if got != want {
		t.Fatalf("UnitPath() = %q, want %q", got, want)
	}
}

func TestRenderUnit_WithConfig(t *testing.T) {
	got := RenderUnit("/usr/local/bin/kura", "/home/user/.config/kura/config.yaml")

	wantLines := []string{
		"[Unit]",
		"Description=Kura File Sync & Encrypted Backup Daemon",
		"After=network-online.target",
		"Wants=network-online.target",
		"[Service]",
		"Type=simple",
		"ExecStart=/usr/local/bin/kura daemon --config /home/user/.config/kura/config.yaml",
		"Restart=on-failure",
		"RestartSec=5",
		"[Install]",
		"WantedBy=default.target",
	}

	for _, line := range wantLines {
		if !strings.Contains(got, line) {
			t.Errorf("RenderUnit() missing line %q\ngot:\n%s", line, got)
		}
	}
}

func TestRenderUnit_WithoutConfig(t *testing.T) {
	got := RenderUnit("/usr/local/bin/kura", "")

	if !strings.Contains(got, "ExecStart=/usr/local/bin/kura daemon\n") {
		t.Errorf("RenderUnit() missing expected ExecStart without --config\ngot:\n%s", got)
	}
	if strings.Contains(got, "--config") {
		t.Errorf("RenderUnit() should not contain --config when configPath is empty\ngot:\n%s", got)
	}
}

func TestInstallTo_Success(t *testing.T) {
	tmpDir := t.TempDir()
	unitPath := filepath.Join(tmpDir, "systemd", "user", "kura.service")

	var cmds [][]string
	runCmd := func(args ...string) error {
		cmds = append(cmds, args)
		return nil
	}

	err := installTo(unitPath, "/usr/bin/kura", "/etc/kura/config.yaml", runCmd)
	if err != nil {
		t.Fatalf("installTo() unexpected error: %v", err)
	}

	data, err := os.ReadFile(unitPath)
	if err != nil {
		t.Fatalf("failed to read written unit file: %v", err)
	}
	wantContent := RenderUnit("/usr/bin/kura", "/etc/kura/config.yaml")
	if string(data) != wantContent {
		t.Errorf("written unit file = %q, want %q", string(data), wantContent)
	}

	wantCmds := [][]string{
		{"systemctl", "--user", "daemon-reload"},
		{"systemctl", "--user", "enable", "kura.service"},
	}
	if !reflect.DeepEqual(cmds, wantCmds) {
		t.Errorf("commands = %v, want %v", cmds, wantCmds)
	}
}

func TestInstallTo_CommandError(t *testing.T) {
	tmpDir := t.TempDir()
	unitPath := filepath.Join(tmpDir, "kura.service")

	runCmd := func(args ...string) error {
		if len(args) >= 3 && args[2] == "enable" {
			return errors.New("enable failed")
		}
		return nil
	}

	err := installTo(unitPath, "/usr/bin/kura", "", runCmd)
	if err == nil {
		t.Fatal("installTo() expected error, got nil")
	}
}

func TestUninstallFrom_Success(t *testing.T) {
	tmpDir := t.TempDir()
	unitPath := filepath.Join(tmpDir, "kura.service")
	if err := os.WriteFile(unitPath, []byte("[Unit]\n"), 0o644); err != nil {
		t.Fatalf("setup WriteFile: %v", err)
	}

	var cmds [][]string
	runCmd := func(args ...string) error {
		cmds = append(cmds, args)
		return nil
	}

	err := uninstallFrom(unitPath, runCmd)
	if err != nil {
		t.Fatalf("uninstallFrom() unexpected error: %v", err)
	}

	if _, err := os.Stat(unitPath); !os.IsNotExist(err) {
		t.Errorf("expected unit file %q to be removed, stat err = %v", unitPath, err)
	}

	wantCmds := [][]string{
		{"systemctl", "--user", "stop", "kura.service"},
		{"systemctl", "--user", "disable", "kura.service"},
		{"systemctl", "--user", "daemon-reload"},
	}
	if !reflect.DeepEqual(cmds, wantCmds) {
		t.Errorf("commands = %v, want %v", cmds, wantCmds)
	}
}

func TestUninstallFrom_IgnoresInactiveStopDisableAndMissingFile(t *testing.T) {
	tmpDir := t.TempDir()
	unitPath := filepath.Join(tmpDir, "nonexistent.service")

	var cmds [][]string
	runCmd := func(args ...string) error {
		cmds = append(cmds, args)
		if len(args) >= 3 && (args[2] == "stop" || args[2] == "disable") {
			return errors.New("unit not loaded")
		}
		return nil
	}

	err := uninstallFrom(unitPath, runCmd)
	if err != nil {
		t.Fatalf("uninstallFrom() unexpected error: %v", err)
	}

	if len(cmds) != 3 {
		t.Errorf("expected 3 commands (stop, disable, daemon-reload), got %d: %v", len(cmds), cmds)
	}
}

func TestUninstallFrom_DaemonReloadError(t *testing.T) {
	tmpDir := t.TempDir()
	unitPath := filepath.Join(tmpDir, "kura.service")

	runCmd := func(args ...string) error {
		if len(args) >= 3 && args[2] == "daemon-reload" {
			return errors.New("daemon-reload failed")
		}
		return nil
	}

	err := uninstallFrom(unitPath, runCmd)
	if err == nil {
		t.Fatal("uninstallFrom() expected error on daemon-reload failure, got nil")
	}
}

func TestStartWith(t *testing.T) {
	var got []string
	err := startWith(func(args ...string) error {
		got = args
		return nil
	})
	if err != nil {
		t.Fatalf("startWith() unexpected error: %v", err)
	}
	want := []string{"systemctl", "--user", "start", "kura.service"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("startWith() args = %v, want %v", got, want)
	}
}

func TestStopWith(t *testing.T) {
	var got []string
	err := stopWith(func(args ...string) error {
		got = args
		return nil
	})
	if err != nil {
		t.Fatalf("stopWith() unexpected error: %v", err)
	}
	want := []string{"systemctl", "--user", "stop", "kura.service"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("stopWith() args = %v, want %v", got, want)
	}
}

func TestStatusWith(t *testing.T) {
	var got []string
	out, err := statusWith(func(args ...string) (string, error) {
		got = args
		return "active (running)", nil
	})
	if err != nil {
		t.Fatalf("statusWith() unexpected error: %v", err)
	}
	if out != "active (running)" {
		t.Errorf("statusWith() output = %q, want %q", out, "active (running)")
	}
	want := []string{"systemctl", "--user", "status", "kura.service"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("statusWith() args = %v, want %v", got, want)
	}
}
