package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

const (
	defaultListenAddr               = "127.0.0.1:4731"
	defaultStateDB                  = "~/.local/share/kura/state.db"
	defaultDebounceMS               = 500
	defaultMaxConcurrency           = 4
	defaultMultipartChunkSizeMB     = 32
	defaultReconcileIntervalMinutes = 30
	defaultStorageClass             = "STANDARD"
	r2EndpointSuffix                = ".r2.cloudflarestorage.com"
)

// Config holds the full Kura daemon and CLI configuration.
type Config struct {
	API      APIConfig      `yaml:"api"`
	Defaults DefaultsConfig `yaml:"defaults"`
	Targets  []TargetConfig `yaml:"targets"`
	StateDB  string         `yaml:"state_db"`
}

// APIConfig configures the local HTTP and Unix socket control API.
type APIConfig struct {
	ListenAddr string `yaml:"listen_addr"`
	UnixSocket string `yaml:"unix_socket"`
}

// UnmarshalYAML distinguishes an omitted unix_socket from an explicit empty string.
func (a *APIConfig) UnmarshalYAML(value *yaml.Node) error {
	var raw struct {
		ListenAddr string  `yaml:"listen_addr"`
		UnixSocket *string `yaml:"unix_socket"`
	}
	if err := value.Decode(&raw); err != nil {
		return err
	}
	a.ListenAddr = raw.ListenAddr
	if raw.UnixSocket != nil {
		a.UnixSocket = *raw.UnixSocket
	}
	return nil
}

// DefaultsConfig defines inheritable defaults applied to targets.
type DefaultsConfig struct {
	DebounceMS               int      `yaml:"debounce_ms"`
	MaxConcurrency           int      `yaml:"max_concurrency"`
	MultipartChunkSizeMB     int      `yaml:"multipart_chunk_size_mb"`
	MaxFileSize              int64    `yaml:"max_file_size"`
	ReconcileIntervalMinutes int      `yaml:"reconcile_interval_minutes"`
	BandwidthLimitMbps       float64  `yaml:"bandwidth_limit_mbps"`
	DeleteRemote             *bool    `yaml:"delete_remote"`
	RespectGitignore         *bool    `yaml:"respect_gitignore"`
	StorageClass             string   `yaml:"storage_class"`
	IncludeFiles             []string `yaml:"include_files"`
	ExcludeFiles             []string `yaml:"exclude_files"`
	ExcludeFileTypes         []string `yaml:"exclude_files_types"`

	hasDebounceMS        bool
	hasReconcileInterval bool
}

// UnmarshalYAML tracks explicitly provided debounce_ms and reconcile_interval_minutes so 0 is preserved.
func (d *DefaultsConfig) UnmarshalYAML(value *yaml.Node) error {
	type defaultsAlias struct {
		DebounceMS               *int     `yaml:"debounce_ms"`
		MaxConcurrency           int      `yaml:"max_concurrency"`
		MultipartChunkSizeMB     int      `yaml:"multipart_chunk_size_mb"`
		MaxFileSize              int64    `yaml:"max_file_size"`
		ReconcileIntervalMinutes *int     `yaml:"reconcile_interval_minutes"`
		BandwidthLimitMbps       float64  `yaml:"bandwidth_limit_mbps"`
		DeleteRemote             *bool    `yaml:"delete_remote"`
		RespectGitignore         *bool    `yaml:"respect_gitignore"`
		StorageClass             string   `yaml:"storage_class"`
		IncludeFiles             []string `yaml:"include_files"`
		ExcludeFiles             []string `yaml:"exclude_files"`
		ExcludeFileTypes         []string `yaml:"exclude_files_types"`
	}
	var raw defaultsAlias
	if err := value.Decode(&raw); err != nil {
		return err
	}
	if raw.DebounceMS != nil {
		d.DebounceMS = *raw.DebounceMS
		d.hasDebounceMS = true
	}
	if raw.ReconcileIntervalMinutes != nil {
		d.ReconcileIntervalMinutes = *raw.ReconcileIntervalMinutes
		d.hasReconcileInterval = true
	}
	d.MaxConcurrency = raw.MaxConcurrency
	d.MultipartChunkSizeMB = raw.MultipartChunkSizeMB
	d.MaxFileSize = raw.MaxFileSize
	d.BandwidthLimitMbps = raw.BandwidthLimitMbps
	d.DeleteRemote = raw.DeleteRemote
	d.RespectGitignore = raw.RespectGitignore
	d.StorageClass = raw.StorageClass
	d.IncludeFiles = raw.IncludeFiles
	d.ExcludeFiles = raw.ExcludeFiles
	d.ExcludeFileTypes = raw.ExcludeFileTypes
	return nil
}

// EncryptionConfig configures optional client-side age encryption.
type EncryptionConfig struct {
	Enabled bool   `yaml:"enabled"`
	KeyFile string `yaml:"key_file"`
}

// TargetConfig defines a single local-to-remote sync target.
type TargetConfig struct {
	Name                 string           `yaml:"name"`
	LocalPath            string           `yaml:"local_path"`
	Bucket               string           `yaml:"bucket"`
	Prefix               string           `yaml:"prefix"`
	Region               string           `yaml:"region"`
	Endpoint             string           `yaml:"endpoint"`
	R2AccountID          string           `yaml:"r2_account_id"`
	ForcePathStyle       bool             `yaml:"force_path_style"`
	AWSProfile           string           `yaml:"aws_profile"`
	Encryption           EncryptionConfig `yaml:"encryption"`
	DebounceMS           int              `yaml:"debounce_ms"`
	MaxConcurrency       int              `yaml:"max_concurrency"`
	MultipartChunkSizeMB int              `yaml:"multipart_chunk_size_mb"`
	MaxFileSize          int64            `yaml:"max_file_size"`
	BandwidthLimitMbps   float64          `yaml:"bandwidth_limit_mbps"`
	DeleteRemote         *bool            `yaml:"delete_remote"`
	RespectGitignore     *bool            `yaml:"respect_gitignore"`
	StorageClass         string           `yaml:"storage_class"`
	IncludeFiles         []string         `yaml:"include_files"`
	ExcludeFiles         []string         `yaml:"exclude_files"`
	ExcludeFileTypes     []string         `yaml:"exclude_files_types"`

	hasDebounceMS           bool
	hasMaxConcurrency       bool
	hasMultipartChunkSizeMB bool
	hasMaxFileSize          bool
	hasBandwidthLimitMbps   bool
}

// UnmarshalYAML tracks explicitly provided numeric overrides on a target.
func (t *TargetConfig) UnmarshalYAML(value *yaml.Node) error {
	type targetAlias struct {
		Name                 string           `yaml:"name"`
		LocalPath            string           `yaml:"local_path"`
		Bucket               string           `yaml:"bucket"`
		Prefix               string           `yaml:"prefix"`
		Region               string           `yaml:"region"`
		Endpoint             string           `yaml:"endpoint"`
		R2AccountID          string           `yaml:"r2_account_id"`
		ForcePathStyle       bool             `yaml:"force_path_style"`
		AWSProfile           string           `yaml:"aws_profile"`
		Encryption           EncryptionConfig `yaml:"encryption"`
		DebounceMS           *int             `yaml:"debounce_ms"`
		MaxConcurrency       *int             `yaml:"max_concurrency"`
		MultipartChunkSizeMB *int             `yaml:"multipart_chunk_size_mb"`
		MaxFileSize          *int64           `yaml:"max_file_size"`
		BandwidthLimitMbps   *float64         `yaml:"bandwidth_limit_mbps"`
		DeleteRemote         *bool            `yaml:"delete_remote"`
		RespectGitignore     *bool            `yaml:"respect_gitignore"`
		StorageClass         string           `yaml:"storage_class"`
		IncludeFiles         []string         `yaml:"include_files"`
		ExcludeFiles         []string         `yaml:"exclude_files"`
		ExcludeFileTypes     []string         `yaml:"exclude_files_types"`
	}
	var raw targetAlias
	if err := value.Decode(&raw); err != nil {
		return err
	}
	t.Name = raw.Name
	t.LocalPath = raw.LocalPath
	t.Bucket = raw.Bucket
	t.Prefix = raw.Prefix
	t.Region = raw.Region
	t.Endpoint = raw.Endpoint
	t.R2AccountID = raw.R2AccountID
	t.ForcePathStyle = raw.ForcePathStyle
	t.AWSProfile = raw.AWSProfile
	t.Encryption = raw.Encryption
	if raw.DebounceMS != nil {
		t.DebounceMS = *raw.DebounceMS
		t.hasDebounceMS = true
	}
	if raw.MaxConcurrency != nil {
		t.MaxConcurrency = *raw.MaxConcurrency
		t.hasMaxConcurrency = true
	}
	if raw.MultipartChunkSizeMB != nil {
		t.MultipartChunkSizeMB = *raw.MultipartChunkSizeMB
		t.hasMultipartChunkSizeMB = true
	}
	if raw.MaxFileSize != nil {
		t.MaxFileSize = *raw.MaxFileSize
		t.hasMaxFileSize = true
	}
	if raw.BandwidthLimitMbps != nil {
		t.BandwidthLimitMbps = *raw.BandwidthLimitMbps
		t.hasBandwidthLimitMbps = true
	}
	t.DeleteRemote = raw.DeleteRemote
	t.RespectGitignore = raw.RespectGitignore
	t.StorageClass = raw.StorageClass
	t.IncludeFiles = raw.IncludeFiles
	t.ExcludeFiles = raw.ExcludeFiles
	t.ExcludeFileTypes = raw.ExcludeFileTypes
	return nil
}

// EffectiveDeleteRemote returns whether remote deletions are enabled for the target.
func (t *TargetConfig) EffectiveDeleteRemote() bool {
	return t.DeleteRemote != nil && *t.DeleteRemote
}

// EffectiveRespectGitignore returns whether .gitignore rules apply to the target.
func (t *TargetConfig) EffectiveRespectGitignore() bool {
	return t.RespectGitignore != nil && *t.RespectGitignore
}

// IsR2 reports whether the target points to Cloudflare R2.
func (t *TargetConfig) IsR2() bool {
	return t.R2AccountID != "" || strings.Contains(t.Endpoint, r2EndpointSuffix)
}

// EffectiveEndpoint returns the explicit endpoint or derives the Cloudflare R2 endpoint.
func (t *TargetConfig) EffectiveEndpoint() string {
	if t.Endpoint != "" {
		return t.Endpoint
	}
	if t.R2AccountID != "" {
		return fmt.Sprintf("https://%s%s", t.R2AccountID, r2EndpointSuffix)
	}
	return ""
}

// EffectiveRegion returns the configured region, "auto" for R2, or "us-east-1" otherwise.
func (t *TargetConfig) EffectiveRegion() string {
	if t.Region != "" {
		return t.Region
	}
	if t.IsR2() {
		return "auto"
	}
	return "us-east-1"
}

// Load reads a YAML configuration file, applies defaults, expands paths, and validates it.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config %q: %w", path, err)
	}

	cfg := &Config{
		API: APIConfig{
			ListenAddr: defaultListenAddr,
			UnixSocket: defaultUnixSocket(),
		},
	}
	if err := yaml.Unmarshal(data, cfg); err != nil {
		return nil, fmt.Errorf("parse config %q: %w", path, err)
	}

	applyDefaults(cfg)

	if cfg.StateDB == "" {
		cfg.StateDB = defaultStateDB
	}
	cfg.StateDB = ExpandPath(cfg.StateDB)

	for i := range cfg.Targets {
		if err := mergeTargetDefaults(&cfg.Targets[i], &cfg.Defaults); err != nil {
			return nil, err
		}
	}

	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

func defaultUnixSocket() string {
	return fmt.Sprintf("/run/user/%d/kura.sock", os.Getuid())
}

func applyDefaults(cfg *Config) {
	if cfg.API.ListenAddr == "" {
		cfg.API.ListenAddr = defaultListenAddr
	}
	if !cfg.Defaults.hasDebounceMS {
		cfg.Defaults.DebounceMS = defaultDebounceMS
	}
	if !cfg.Defaults.hasReconcileInterval {
		cfg.Defaults.ReconcileIntervalMinutes = defaultReconcileIntervalMinutes
	}
	if cfg.Defaults.MaxConcurrency == 0 {
		cfg.Defaults.MaxConcurrency = defaultMaxConcurrency
	}
	if cfg.Defaults.MultipartChunkSizeMB == 0 {
		cfg.Defaults.MultipartChunkSizeMB = defaultMultipartChunkSizeMB
	}
	if cfg.Defaults.DeleteRemote == nil {
		v := false
		cfg.Defaults.DeleteRemote = &v
	}
	if cfg.Defaults.RespectGitignore == nil {
		v := false
		cfg.Defaults.RespectGitignore = &v
	}
	if cfg.Defaults.StorageClass == "" {
		cfg.Defaults.StorageClass = defaultStorageClass
	}
}

func mergeTargetDefaults(t *TargetConfig, d *DefaultsConfig) error {
	t.LocalPath = ExpandPath(t.LocalPath)
	if t.LocalPath != "" {
		abs, err := filepath.Abs(t.LocalPath)
		if err != nil {
			return fmt.Errorf("target %q: resolve local_path %q: %w", t.Name, t.LocalPath, err)
		}
		t.LocalPath = filepath.Clean(abs)
	}
	t.Encryption.KeyFile = ExpandPath(t.Encryption.KeyFile)

	if !t.hasDebounceMS {
		t.DebounceMS = d.DebounceMS
	}
	if !t.hasMaxConcurrency {
		t.MaxConcurrency = d.MaxConcurrency
	}
	if !t.hasMultipartChunkSizeMB {
		t.MultipartChunkSizeMB = d.MultipartChunkSizeMB
	}
	if !t.hasMaxFileSize {
		t.MaxFileSize = d.MaxFileSize
	}
	if !t.hasBandwidthLimitMbps {
		t.BandwidthLimitMbps = d.BandwidthLimitMbps
	}
	if t.DeleteRemote == nil {
		v := *d.DeleteRemote
		t.DeleteRemote = &v
	}
	if t.RespectGitignore == nil {
		v := *d.RespectGitignore
		t.RespectGitignore = &v
	}
	if t.StorageClass == "" {
		t.StorageClass = d.StorageClass
	}
	if t.IncludeFiles == nil && d.IncludeFiles != nil {
		t.IncludeFiles = slices.Clone(d.IncludeFiles)
	}
	t.ExcludeFiles = mergeSlices(d.ExcludeFiles, t.ExcludeFiles)
	t.ExcludeFileTypes = mergeSlices(d.ExcludeFileTypes, t.ExcludeFileTypes)
	return nil
}

func mergeSlices(base, extra []string) []string {
	if len(base) == 0 && len(extra) == 0 {
		return nil
	}
	out := make([]string, 0, len(base)+len(extra))
	out = append(out, base...)
	out = append(out, extra...)
	return out
}

// ExpandPath expands a leading ~ or ~/ to the current user's home directory.
func ExpandPath(path string) string {
	if path == "~" {
		if home, err := os.UserHomeDir(); err == nil {
			return home
		}
		return path
	}
	if strings.HasPrefix(path, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, path[2:])
		}
	}
	return path
}

// Validate checks that the configuration satisfies all invariants.
func (c *Config) Validate() error {
	if c.Defaults.ReconcileIntervalMinutes < 0 {
		return fmt.Errorf("defaults.reconcile_interval_minutes must be >= 0, got %d", c.Defaults.ReconcileIntervalMinutes)
	}
	if c.Defaults.BandwidthLimitMbps < 0 {
		return fmt.Errorf("defaults.bandwidth_limit_mbps must be >= 0, got %v", c.Defaults.BandwidthLimitMbps)
	}
	if len(c.Targets) == 0 {
		return errors.New("config must define at least one target")
	}

	seenNames := make(map[string]struct{}, len(c.Targets))
	for i, t := range c.Targets {
		if t.Name == "" {
			return fmt.Errorf("target[%d]: name must not be empty", i)
		}
		if _, dup := seenNames[t.Name]; dup {
			return fmt.Errorf("target %q: duplicate target name", t.Name)
		}
		seenNames[t.Name] = struct{}{}

		if t.LocalPath == "" {
			return fmt.Errorf("target %q: local_path must not be empty", t.Name)
		}
		if t.Bucket == "" {
			return fmt.Errorf("target %q: bucket must not be empty", t.Name)
		}
		if t.MultipartChunkSizeMB < 5 {
			return fmt.Errorf("target %q: multipart_chunk_size_mb must be >= 5, got %d", t.Name, t.MultipartChunkSizeMB)
		}
		if t.DebounceMS < 0 {
			return fmt.Errorf("target %q: debounce_ms must be >= 0, got %d", t.Name, t.DebounceMS)
		}
		if t.MaxConcurrency < 1 {
			return fmt.Errorf("target %q: max_concurrency must be >= 1, got %d", t.Name, t.MaxConcurrency)
		}
		if t.BandwidthLimitMbps < 0 {
			return fmt.Errorf("target %q: bandwidth_limit_mbps must be >= 0, got %v", t.Name, t.BandwidthLimitMbps)
		}
		if t.IsR2() && t.StorageClass != "STANDARD" && t.StorageClass != "STANDARD_IA" {
			return fmt.Errorf("target %q: R2 only supports STANDARD or STANDARD_IA storage_class, got %q", t.Name, t.StorageClass)
		}
		if t.Encryption.Enabled {
			if t.Encryption.KeyFile == "" && os.Getenv("KURA_AGE_KEY") == "" && os.Getenv("KURA_AGE_KEY_FILE") == "" {
				return fmt.Errorf("target %q: encryption enabled but key_file, KURA_AGE_KEY, and KURA_AGE_KEY_FILE are all unset", t.Name)
			}
		}
	}
	return nil
}

// DefaultConfigPath returns ~/.config/kura/config.yaml, respecting XDG_CONFIG_HOME.
func DefaultConfigPath() string {
	if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" {
		return filepath.Join(xdg, "kura", "config.yaml")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(".config", "kura", "config.yaml")
	}
	return filepath.Join(home, ".config", "kura", "config.yaml")
}

// DefaultConfigYAML returns a commented starter configuration template for Cloudflare R2.
func DefaultConfigYAML() string {
	return `# Kura configuration file
# Credentials are read from AWS_ACCESS_KEY_ID / AWS_SECRET_ACCESS_KEY (or ~/.aws/credentials).

api:
  listen_addr: "127.0.0.1:4731"
  # Set unix_socket to "" to disable the local Unix domain socket.
  # unix_socket: "/run/user/1000/kura.sock"

state_db: "~/.local/share/kura/state.db"

defaults:
  debounce_ms: 500
  max_concurrency: 4
  multipart_chunk_size_mb: 32
  max_file_size: 0 # 0 = unlimited
  reconcile_interval_minutes: 30 # 0 = disabled
  bandwidth_limit_mbps: 0 # 0 = unlimited
  delete_remote: false
  respect_gitignore: false
  storage_class: "STANDARD" # R2 supports STANDARD or STANDARD_IA
  exclude_files:
    - ".DS_Store"
    - "Thumbs.db"
    - "**/*.part"
    - "**/*.part-Frag*"
    - "**/*.ytdl"
    - "**/*.crdownload"
    - "**/*.download"
    - "**/*.partial"
    - "**/*.filepart"

targets:
  - name: "backup"
    local_path: "~/Documents"
    bucket: "my-r2-bucket"
    prefix: "documents/"
    r2_account_id: "your-cloudflare-account-id"
    # encryption:
    #   enabled: true
    #   key_file: "~/.config/kura/age.key"
`
}
