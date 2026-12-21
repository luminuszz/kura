package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func writeTempConfig(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write temp config: %v", err)
	}
	return path
}

func TestLoadDefaultsAndExpansion(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatalf("UserHomeDir: %v", err)
	}

	path := writeTempConfig(t, `
targets:
  - name: photos
    local_path: ~/Pictures
    bucket: my-bucket
    r2_account_id: acc123
`)

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}

	if cfg.API.ListenAddr != "127.0.0.1:4731" {
		t.Errorf("API.ListenAddr = %q, want %q", cfg.API.ListenAddr, "127.0.0.1:4731")
	}

	wantSock := fmt.Sprintf("/run/user/%d/kura.sock", os.Getuid())
	if cfg.API.UnixSocket != wantSock {
		t.Errorf("API.UnixSocket = %q, want %q", cfg.API.UnixSocket, wantSock)
	}

	wantDB := filepath.Join(home, ".local", "share", "kura", "state.db")
	if cfg.StateDB != wantDB {
		t.Errorf("StateDB = %q, want %q", cfg.StateDB, wantDB)
	}

	if cfg.Defaults.DebounceMS != 500 {
		t.Errorf("Defaults.DebounceMS = %d, want 500", cfg.Defaults.DebounceMS)
	}
	if cfg.Defaults.MaxConcurrency != 4 {
		t.Errorf("Defaults.MaxConcurrency = %d, want 4", cfg.Defaults.MaxConcurrency)
	}
	if cfg.Defaults.MultipartChunkSizeMB != 32 {
		t.Errorf("Defaults.MultipartChunkSizeMB = %d, want 32", cfg.Defaults.MultipartChunkSizeMB)
	}
	if cfg.Defaults.MaxFileSize != 0 {
		t.Errorf("Defaults.MaxFileSize = %d, want 0", cfg.Defaults.MaxFileSize)
	}
	if cfg.Defaults.ReconcileIntervalMinutes != 30 {
		t.Errorf("Defaults.ReconcileIntervalMinutes = %d, want 30", cfg.Defaults.ReconcileIntervalMinutes)
	}
	if cfg.Defaults.BandwidthLimitMbps != 0 {
		t.Errorf("Defaults.BandwidthLimitMbps = %v, want 0", cfg.Defaults.BandwidthLimitMbps)
	}
	if cfg.Defaults.StorageClass != "STANDARD" {
		t.Errorf("Defaults.StorageClass = %q, want %q", cfg.Defaults.StorageClass, "STANDARD")
	}
	if cfg.Defaults.DeleteRemote == nil || *cfg.Defaults.DeleteRemote {
		t.Errorf("Defaults.DeleteRemote = %v, want false", cfg.Defaults.DeleteRemote)
	}
	if cfg.Defaults.RespectGitignore == nil || *cfg.Defaults.RespectGitignore {
		t.Errorf("Defaults.RespectGitignore = %v, want false", cfg.Defaults.RespectGitignore)
	}

	tgt := cfg.Targets[0]
	wantLocal := filepath.Join(home, "Pictures")
	if tgt.LocalPath != wantLocal {
		t.Errorf("Target.LocalPath = %q, want %q", tgt.LocalPath, wantLocal)
	}
	if tgt.DebounceMS != 500 {
		t.Errorf("Target.DebounceMS = %d, want 500", tgt.DebounceMS)
	}
	if tgt.MaxConcurrency != 4 {
		t.Errorf("Target.MaxConcurrency = %d, want 4", tgt.MaxConcurrency)
	}
	if tgt.MultipartChunkSizeMB != 32 {
		t.Errorf("Target.MultipartChunkSizeMB = %d, want 32", tgt.MultipartChunkSizeMB)
	}
	if tgt.BandwidthLimitMbps != 0 {
		t.Errorf("Target.BandwidthLimitMbps = %v, want 0", tgt.BandwidthLimitMbps)
	}
	if tgt.StorageClass != "STANDARD" {
		t.Errorf("Target.StorageClass = %q, want %q", tgt.StorageClass, "STANDARD")
	}
	if tgt.EffectiveDeleteRemote() {
		t.Errorf("EffectiveDeleteRemote() = true, want false")
	}
	if tgt.EffectiveRespectGitignore() {
		t.Errorf("EffectiveRespectGitignore() = true, want false")
	}
	if !tgt.IsR2() {
		t.Errorf("IsR2() = false, want true")
	}
	if tgt.EffectiveEndpoint() != "https://acc123.r2.cloudflarestorage.com" {
		t.Errorf("EffectiveEndpoint() = %q, want https://acc123.r2.cloudflarestorage.com", tgt.EffectiveEndpoint())
	}
	if tgt.EffectiveRegion() != "auto" {
		t.Errorf("EffectiveRegion() = %q, want auto", tgt.EffectiveRegion())
	}
}

func TestExpandPath(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatalf("UserHomeDir: %v", err)
	}

	tests := []struct {
		in   string
		want string
	}{
		{"~", home},
		{"~/docs/notes", filepath.Join(home, "docs", "notes")},
		{"/var/tmp/data", "/var/tmp/data"},
		{"./relative", "./relative"},
		{"", ""},
	}
	for _, tc := range tests {
		if got := ExpandPath(tc.in); got != tc.want {
			t.Errorf("ExpandPath(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestLoadRelativeLocalPath(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("Getwd: %v", err)
	}

	path := writeTempConfig(t, `
targets:
  - name: rel
    local_path: ./mydir
    bucket: my-bucket
`)

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}

	want := filepath.Join(wd, "mydir")
	if cfg.Targets[0].LocalPath != want {
		t.Errorf("LocalPath = %q, want %q", cfg.Targets[0].LocalPath, want)
	}
	if !filepath.IsAbs(cfg.Targets[0].LocalPath) {
		t.Errorf("LocalPath %q is not absolute", cfg.Targets[0].LocalPath)
	}
}

func TestUnixSocketExplicitEmptyVsOmittedVsCustom(t *testing.T) {
	tests := []struct {
		name     string
		yaml     string
		wantSock string
	}{
		{
			name: "api omitted uses default",
			yaml: `
targets:
  - name: t1
    local_path: /tmp/a
    bucket: b1
`,
			wantSock: fmt.Sprintf("/run/user/%d/kura.sock", os.Getuid()),
		},
		{
			name: "api present unix_socket omitted uses default",
			yaml: `
api:
  listen_addr: 127.0.0.1:9999
targets:
  - name: t1
    local_path: /tmp/a
    bucket: b1
`,
			wantSock: fmt.Sprintf("/run/user/%d/kura.sock", os.Getuid()),
		},
		{
			name: "unix_socket explicitly empty disables it",
			yaml: `
api:
  unix_socket: ""
targets:
  - name: t1
    local_path: /tmp/a
    bucket: b1
`,
			wantSock: "",
		},
		{
			name: "unix_socket custom path",
			yaml: `
api:
  unix_socket: /tmp/custom-kura.sock
targets:
  - name: t1
    local_path: /tmp/a
    bucket: b1
`,
			wantSock: "/tmp/custom-kura.sock",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			path := writeTempConfig(t, tc.yaml)
			cfg, err := Load(path)
			if err != nil {
				t.Fatalf("Load() error = %v", err)
			}
			if cfg.API.UnixSocket != tc.wantSock {
				t.Errorf("UnixSocket = %q, want %q", cfg.API.UnixSocket, tc.wantSock)
			}
		})
	}
}

func TestDefaultsMergingIntoTargets(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatalf("UserHomeDir: %v", err)
	}

	path := writeTempConfig(t, `
state_db: ~/custom/kura.db
defaults:
  debounce_ms: 1000
  max_concurrency: 8
  multipart_chunk_size_mb: 16
  max_file_size: 1048576
  delete_remote: true
  respect_gitignore: true
  storage_class: STANDARD_IA
  include_files:
    - "*.jpg"
    - "*.png"
  exclude_files:
    - ".DS_Store"
  exclude_files_types:
    - ".tmp"
targets:
  - name: inherited
    local_path: /tmp/inherited
    bucket: b1
  - name: overridden
    local_path: /tmp/overridden
    bucket: b2
    debounce_ms: 0
    max_concurrency: 2
    multipart_chunk_size_mb: 64
    max_file_size: 0
    delete_remote: false
    respect_gitignore: false
    storage_class: GLACIER
    include_files:
      - "*.md"
    exclude_files:
      - "Thumbs.db"
    exclude_files_types:
      - ".bak"
    encryption:
      enabled: true
      key_file: ~/.config/kura/age.key
`)

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}

	if cfg.StateDB != filepath.Join(home, "custom", "kura.db") {
		t.Errorf("StateDB = %q", cfg.StateDB)
	}

	inh := cfg.Targets[0]
	if inh.DebounceMS != 1000 || inh.MaxConcurrency != 8 || inh.MultipartChunkSizeMB != 16 || inh.MaxFileSize != 1048576 {
		t.Errorf("inherited numeric fields mismatch: %+v", inh)
	}
	if !inh.EffectiveDeleteRemote() || !inh.EffectiveRespectGitignore() {
		t.Errorf("inherited bools should be true")
	}
	if inh.StorageClass != "STANDARD_IA" {
		t.Errorf("inherited StorageClass = %q, want STANDARD_IA", inh.StorageClass)
	}
	if len(inh.IncludeFiles) != 2 || inh.IncludeFiles[0] != "*.jpg" {
		t.Errorf("inherited IncludeFiles = %v", inh.IncludeFiles)
	}
	if len(inh.ExcludeFiles) != 1 || inh.ExcludeFiles[0] != ".DS_Store" {
		t.Errorf("inherited ExcludeFiles = %v", inh.ExcludeFiles)
	}
	if len(inh.ExcludeFileTypes) != 1 || inh.ExcludeFileTypes[0] != ".tmp" {
		t.Errorf("inherited ExcludeFileTypes = %v", inh.ExcludeFileTypes)
	}

	ovr := cfg.Targets[1]
	if ovr.DebounceMS != 0 {
		t.Errorf("overridden DebounceMS = %d, want 0", ovr.DebounceMS)
	}
	if ovr.MaxConcurrency != 2 {
		t.Errorf("overridden MaxConcurrency = %d, want 2", ovr.MaxConcurrency)
	}
	if ovr.MultipartChunkSizeMB != 64 {
		t.Errorf("overridden MultipartChunkSizeMB = %d, want 64", ovr.MultipartChunkSizeMB)
	}
	if ovr.MaxFileSize != 0 {
		t.Errorf("overridden MaxFileSize = %d, want 0", ovr.MaxFileSize)
	}
	if ovr.EffectiveDeleteRemote() {
		t.Errorf("overridden EffectiveDeleteRemote() = true, want false")
	}
	if ovr.EffectiveRespectGitignore() {
		t.Errorf("overridden EffectiveRespectGitignore() = true, want false")
	}
	if ovr.StorageClass != "GLACIER" {
		t.Errorf("overridden StorageClass = %q, want GLACIER", ovr.StorageClass)
	}
	if len(ovr.IncludeFiles) != 1 || ovr.IncludeFiles[0] != "*.md" {
		t.Errorf("overridden IncludeFiles = %v, want [*.md]", ovr.IncludeFiles)
	}
	if len(ovr.ExcludeFiles) != 2 || ovr.ExcludeFiles[0] != ".DS_Store" || ovr.ExcludeFiles[1] != "Thumbs.db" {
		t.Errorf("merged ExcludeFiles = %v, want [.DS_Store Thumbs.db]", ovr.ExcludeFiles)
	}
	if len(ovr.ExcludeFileTypes) != 2 || ovr.ExcludeFileTypes[0] != ".tmp" || ovr.ExcludeFileTypes[1] != ".bak" {
		t.Errorf("merged ExcludeFileTypes = %v, want [.tmp .bak]", ovr.ExcludeFileTypes)
	}
	wantKey := filepath.Join(home, ".config", "kura", "age.key")
	if ovr.Encryption.KeyFile != wantKey {
		t.Errorf("Encryption.KeyFile = %q, want %q", ovr.Encryption.KeyFile, wantKey)
	}
}

func TestTargetHelperMethods(t *testing.T) {
	t.Run("R2 via endpoint", func(t *testing.T) {
		tgt := TargetConfig{
			Endpoint: "https://xyz.r2.cloudflarestorage.com",
		}
		if !tgt.IsR2() {
			t.Errorf("IsR2() = false, want true")
		}
		if tgt.EffectiveEndpoint() != "https://xyz.r2.cloudflarestorage.com" {
			t.Errorf("EffectiveEndpoint() = %q", tgt.EffectiveEndpoint())
		}
		if tgt.EffectiveRegion() != "auto" {
			t.Errorf("EffectiveRegion() = %q, want auto", tgt.EffectiveRegion())
		}
	})

	t.Run("R2 explicit endpoint overrides account id", func(t *testing.T) {
		tgt := TargetConfig{
			R2AccountID: "acc123",
			Endpoint:    "https://custom.example.com",
			Region:      "wnam",
		}
		if !tgt.IsR2() {
			t.Errorf("IsR2() = false, want true")
		}
		if tgt.EffectiveEndpoint() != "https://custom.example.com" {
			t.Errorf("EffectiveEndpoint() = %q", tgt.EffectiveEndpoint())
		}
		if tgt.EffectiveRegion() != "wnam" {
			t.Errorf("EffectiveRegion() = %q, want wnam", tgt.EffectiveRegion())
		}
	})

	t.Run("Standard S3 defaults", func(t *testing.T) {
		tgt := TargetConfig{
			Bucket: "my-s3-bucket",
		}
		if tgt.IsR2() {
			t.Errorf("IsR2() = true, want false")
		}
		if tgt.EffectiveEndpoint() != "" {
			t.Errorf("EffectiveEndpoint() = %q, want empty", tgt.EffectiveEndpoint())
		}
		if tgt.EffectiveRegion() != "us-east-1" {
			t.Errorf("EffectiveRegion() = %q, want us-east-1", tgt.EffectiveRegion())
		}
	})
}

func TestValidateErrors(t *testing.T) {
	baseTarget := func() TargetConfig {
		return TargetConfig{
			Name:                 "valid",
			LocalPath:            "/tmp/data",
			Bucket:               "my-bucket",
			DebounceMS:           500,
			MaxConcurrency:       4,
			MultipartChunkSizeMB: 32,
			StorageClass:         "STANDARD",
		}
	}

	tests := []struct {
		name   string
		cfg    Config
		env    map[string]string
		wantOK bool
	}{
		{
			name:   "no targets",
			cfg:    Config{},
			wantOK: false,
		},
		{
			name: "empty target name",
			cfg: Config{Targets: []TargetConfig{
				func() TargetConfig { t := baseTarget(); t.Name = ""; return t }(),
			}},
			wantOK: false,
		},
		{
			name: "duplicate target names",
			cfg: Config{Targets: []TargetConfig{
				baseTarget(),
				baseTarget(),
			}},
			wantOK: false,
		},
		{
			name: "empty local_path",
			cfg: Config{Targets: []TargetConfig{
				func() TargetConfig { t := baseTarget(); t.LocalPath = ""; return t }(),
			}},
			wantOK: false,
		},
		{
			name: "empty bucket",
			cfg: Config{Targets: []TargetConfig{
				func() TargetConfig { t := baseTarget(); t.Bucket = ""; return t }(),
			}},
			wantOK: false,
		},
		{
			name: "chunk size below 5",
			cfg: Config{Targets: []TargetConfig{
				func() TargetConfig { t := baseTarget(); t.MultipartChunkSizeMB = 4; return t }(),
			}},
			wantOK: false,
		},
		{
			name: "negative debounce_ms",
			cfg: Config{Targets: []TargetConfig{
				func() TargetConfig { t := baseTarget(); t.DebounceMS = -1; return t }(),
			}},
			wantOK: false,
		},
		{
			name: "max_concurrency < 1",
			cfg: Config{Targets: []TargetConfig{
				func() TargetConfig { t := baseTarget(); t.MaxConcurrency = 0; return t }(),
			}},
			wantOK: false,
		},
		{
			name: "R2 rejects GLACIER storage class",
			cfg: Config{Targets: []TargetConfig{
				func() TargetConfig {
					t := baseTarget()
					t.R2AccountID = "acc1"
					t.StorageClass = "GLACIER"
					return t
				}(),
			}},
			wantOK: false,
		},
		{
			name: "R2 rejects GLACIER_IR storage class",
			cfg: Config{Targets: []TargetConfig{
				func() TargetConfig {
					t := baseTarget()
					t.Endpoint = "https://acc1.r2.cloudflarestorage.com"
					t.StorageClass = "GLACIER_IR"
					return t
				}(),
			}},
			wantOK: false,
		},
		{
			name: "R2 accepts STANDARD_IA",
			cfg: Config{Targets: []TargetConfig{
				func() TargetConfig {
					t := baseTarget()
					t.R2AccountID = "acc1"
					t.StorageClass = "STANDARD_IA"
					return t
				}(),
			}},
			wantOK: true,
		},
		{
			name: "encryption enabled without key_file or env",
			cfg: Config{Targets: []TargetConfig{
				func() TargetConfig {
					t := baseTarget()
					t.Encryption.Enabled = true
					return t
				}(),
			}},
			wantOK: false,
		},
		{
			name: "encryption enabled with KURA_AGE_KEY",
			cfg: Config{Targets: []TargetConfig{
				func() TargetConfig {
					t := baseTarget()
					t.Encryption.Enabled = true
					return t
				}(),
			}},
			env:    map[string]string{"KURA_AGE_KEY": "AGE-SECRET-KEY-1..."},
			wantOK: true,
		},
		{
			name: "negative reconcile_interval_minutes",
			cfg: Config{
				Defaults: DefaultsConfig{ReconcileIntervalMinutes: -1},
				Targets:  []TargetConfig{baseTarget()},
			},
			wantOK: false,
		},
		{
			name: "negative defaults bandwidth_limit_mbps",
			cfg: Config{
				Defaults: DefaultsConfig{BandwidthLimitMbps: -0.5},
				Targets:  []TargetConfig{baseTarget()},
			},
			wantOK: false,
		},
		{
			name: "negative target bandwidth_limit_mbps",
			cfg: Config{Targets: []TargetConfig{
				func() TargetConfig { t := baseTarget(); t.BandwidthLimitMbps = -1; return t }(),
			}},
			wantOK: false,
		},
		{
			name: "encryption enabled with KURA_AGE_KEY_FILE",
			cfg: Config{Targets: []TargetConfig{
				func() TargetConfig {
					t := baseTarget()
					t.Encryption.Enabled = true
					return t
				}(),
			}},
			env:    map[string]string{"KURA_AGE_KEY_FILE": "/tmp/age.key"},
			wantOK: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("KURA_AGE_KEY", "")
			t.Setenv("KURA_AGE_KEY_FILE", "")
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			err := tc.cfg.Validate()
			if tc.wantOK && err != nil {
				t.Errorf("Validate() unexpected error = %v", err)
			}
			if !tc.wantOK && err == nil {
				t.Errorf("Validate() = nil, want error")
			}
		})
	}
}

func TestDefaultConfigPath(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatalf("UserHomeDir: %v", err)
	}

	t.Run("without XDG_CONFIG_HOME", func(t *testing.T) {
		t.Setenv("XDG_CONFIG_HOME", "")
		want := filepath.Join(home, ".config", "kura", "config.yaml")
		if got := DefaultConfigPath(); got != want {
			t.Errorf("DefaultConfigPath() = %q, want %q", got, want)
		}
	})

	t.Run("with XDG_CONFIG_HOME", func(t *testing.T) {
		t.Setenv("XDG_CONFIG_HOME", "/tmp/xdg-cfg")
		want := filepath.Join("/tmp/xdg-cfg", "kura", "config.yaml")
		if got := DefaultConfigPath(); got != want {
			t.Errorf("DefaultConfigPath() = %q, want %q", got, want)
		}
	})
}

func TestDefaultConfigYAML(t *testing.T) {
	raw := DefaultConfigYAML()
	if strings.TrimSpace(raw) == "" {
		t.Fatal("DefaultConfigYAML() returned empty string")
	}
	if !strings.Contains(raw, "r2_account_id") {
		t.Errorf("DefaultConfigYAML() should mention r2_account_id")
	}
	var cfg Config
	if err := yaml.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatalf("DefaultConfigYAML() is not valid YAML: %v", err)
	}
	if len(cfg.Targets) == 0 {
		t.Errorf("DefaultConfigYAML() should include at least one starter target")
	}
	if cfg.Defaults.ReconcileIntervalMinutes != 30 {
		t.Errorf("DefaultConfigYAML() Defaults.ReconcileIntervalMinutes = %d, want 30", cfg.Defaults.ReconcileIntervalMinutes)
	}
	if cfg.Defaults.BandwidthLimitMbps != 0 {
		t.Errorf("DefaultConfigYAML() Defaults.BandwidthLimitMbps = %v, want 0", cfg.Defaults.BandwidthLimitMbps)
	}
	if !strings.Contains(raw, "reconcile_interval_minutes") {
		t.Errorf("DefaultConfigYAML() should include reconcile_interval_minutes")
	}
	if !strings.Contains(raw, "bandwidth_limit_mbps") {
		t.Errorf("DefaultConfigYAML() should include bandwidth_limit_mbps")
	}
}

func TestReconcileIntervalExplicitZeroVsOmittedVsCustom(t *testing.T) {
	tests := []struct {
		name string
		yaml string
		want int
	}{
		{
			name: "omitted defaults to 30",
			yaml: `
targets:
  - name: t1
    local_path: /tmp/a
    bucket: b1
`,
			want: 30,
		},
		{
			name: "defaults section without reconcile_interval_minutes defaults to 30",
			yaml: `
defaults:
  debounce_ms: 250
targets:
  - name: t1
    local_path: /tmp/a
    bucket: b1
`,
			want: 30,
		},
		{
			name: "explicit 0 disables periodic reconciliation",
			yaml: `
defaults:
  reconcile_interval_minutes: 0
targets:
  - name: t1
    local_path: /tmp/a
    bucket: b1
`,
			want: 0,
		},
		{
			name: "custom positive interval",
			yaml: `
defaults:
  reconcile_interval_minutes: 15
targets:
  - name: t1
    local_path: /tmp/a
    bucket: b1
`,
			want: 15,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			path := writeTempConfig(t, tc.yaml)
			cfg, err := Load(path)
			if err != nil {
				t.Fatalf("Load() error = %v", err)
			}
			if cfg.Defaults.ReconcileIntervalMinutes != tc.want {
				t.Errorf("ReconcileIntervalMinutes = %d, want %d", cfg.Defaults.ReconcileIntervalMinutes, tc.want)
			}
		})
	}
}

func TestBandwidthLimitInheritanceAndOverride(t *testing.T) {
	path := writeTempConfig(t, `
defaults:
  bandwidth_limit_mbps: 12.5
targets:
  - name: inherited
    local_path: /tmp/a
    bucket: b1
  - name: custom
    local_path: /tmp/b
    bucket: b2
    bandwidth_limit_mbps: 50.0
  - name: unlimited
    local_path: /tmp/c
    bucket: b3
    bandwidth_limit_mbps: 0
`)

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}

	if cfg.Defaults.BandwidthLimitMbps != 12.5 {
		t.Errorf("Defaults.BandwidthLimitMbps = %v, want 12.5", cfg.Defaults.BandwidthLimitMbps)
	}
	if cfg.Targets[0].BandwidthLimitMbps != 12.5 {
		t.Errorf("inherited BandwidthLimitMbps = %v, want 12.5", cfg.Targets[0].BandwidthLimitMbps)
	}
	if cfg.Targets[1].BandwidthLimitMbps != 50.0 {
		t.Errorf("custom BandwidthLimitMbps = %v, want 50.0", cfg.Targets[1].BandwidthLimitMbps)
	}
	if cfg.Targets[2].BandwidthLimitMbps != 0 {
		t.Errorf("unlimited BandwidthLimitMbps = %v, want 0", cfg.Targets[2].BandwidthLimitMbps)
	}
}

func TestLoadValidationErrorsForReconcileAndBandwidth(t *testing.T) {
	tests := []struct {
		name string
		yaml string
	}{
		{
			name: "negative reconcile_interval_minutes",
			yaml: `
defaults:
  reconcile_interval_minutes: -5
targets:
  - name: t1
    local_path: /tmp/a
    bucket: b1
`,
		},
		{
			name: "negative defaults bandwidth_limit_mbps",
			yaml: `
defaults:
  bandwidth_limit_mbps: -1.5
targets:
  - name: t1
    local_path: /tmp/a
    bucket: b1
`,
		},
		{
			name: "negative target bandwidth_limit_mbps",
			yaml: `
targets:
  - name: t1
    local_path: /tmp/a
    bucket: b1
    bandwidth_limit_mbps: -10
`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			path := writeTempConfig(t, tc.yaml)
			if _, err := Load(path); err == nil {
				t.Errorf("Load() = nil, want validation error")
			}
		})
	}
}
