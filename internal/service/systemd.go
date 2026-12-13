package service

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const unitName = "kura.service"

// UnitPath returns the systemd user unit file path, respecting XDG_CONFIG_HOME.
func UnitPath() (string, error) {
	configDir := os.Getenv("XDG_CONFIG_HOME")
	if configDir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("resolve home directory: %w", err)
		}
		configDir = filepath.Join(home, ".config")
	}
	return filepath.Join(configDir, "systemd", "user", unitName), nil
}

// RenderUnit renders a systemd user unit file for the Kura daemon.
func RenderUnit(binPath, configPath string) string {
	execStart := binPath + " daemon"
	if configPath != "" {
		execStart += " --config " + configPath
	}

	return strings.Join([]string{
		"[Unit]",
		"Description=Kura File Sync & Encrypted Backup Daemon",
		"After=network-online.target",
		"Wants=network-online.target",
		"",
		"[Service]",
		"Type=simple",
		"ExecStart=" + execStart,
		"Restart=on-failure",
		"RestartSec=5",
		"",
		"[Install]",
		"WantedBy=default.target",
		"",
	}, "\n")
}

// Install writes the systemd user unit file, reloads systemd, and enables kura.service.
func Install(binPath, configPath string) error {
	unitPath, err := UnitPath()
	if err != nil {
		return err
	}
	return installTo(unitPath, binPath, configPath, runCommand)
}

func installTo(unitPath, binPath, configPath string, runCmd func(...string) error) error {
	if err := os.MkdirAll(filepath.Dir(unitPath), 0o755); err != nil {
		return fmt.Errorf("create unit directory: %w", err)
	}
	if err := os.WriteFile(unitPath, []byte(RenderUnit(binPath, configPath)), 0o644); err != nil {
		return fmt.Errorf("write unit file: %w", err)
	}
	if err := runCmd("systemctl", "--user", "daemon-reload"); err != nil {
		return fmt.Errorf("systemd daemon-reload: %w", err)
	}
	if err := runCmd("systemctl", "--user", "enable", unitName); err != nil {
		return fmt.Errorf("enable %s: %w", unitName, err)
	}
	return nil
}

// Uninstall stops and disables kura.service, removes the unit file, and reloads systemd.
func Uninstall() error {
	unitPath, err := UnitPath()
	if err != nil {
		return err
	}
	return uninstallFrom(unitPath, runCommand)
}

func uninstallFrom(unitPath string, runCmd func(...string) error) error {
	_ = runCmd("systemctl", "--user", "stop", unitName)
	_ = runCmd("systemctl", "--user", "disable", unitName)

	if err := os.Remove(unitPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove unit file: %w", err)
	}
	if err := runCmd("systemctl", "--user", "daemon-reload"); err != nil {
		return fmt.Errorf("systemd daemon-reload: %w", err)
	}
	return nil
}

// Start starts kura.service via systemctl --user.
func Start() error {
	return startWith(runCommand)
}

func startWith(runCmd func(...string) error) error {
	return runCmd("systemctl", "--user", "start", unitName)
}

// Stop stops kura.service via systemctl --user.
func Stop() error {
	return stopWith(runCommand)
}

func stopWith(runCmd func(...string) error) error {
	return runCmd("systemctl", "--user", "stop", unitName)
}

// Status returns the output of systemctl --user status kura.service.
func Status() (string, error) {
	return statusWith(runCommandOutput)
}

func statusWith(runCmdOut func(...string) (string, error)) (string, error) {
	return runCmdOut("systemctl", "--user", "status", unitName)
}

func runCommand(args ...string) error {
	cmd := exec.Command(args[0], args[1:]...)
	if out, err := cmd.CombinedOutput(); err != nil {
		msg := strings.TrimSpace(string(out))
		if msg != "" {
			return fmt.Errorf("%w: %s", err, msg)
		}
		return err
	}
	return nil
}

func runCommandOutput(args ...string) (string, error) {
	cmd := exec.Command(args[0], args[1:]...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}
