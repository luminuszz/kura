package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"filippo.io/age"
	"github.com/daviribeiro/kura/internal/api"
	"github.com/daviribeiro/kura/internal/config"
	"github.com/daviribeiro/kura/internal/crypto"
	"github.com/daviribeiro/kura/internal/events"
	"github.com/daviribeiro/kura/internal/filter"
	"github.com/daviribeiro/kura/internal/s3client"
	"github.com/daviribeiro/kura/internal/service"
	"github.com/daviribeiro/kura/internal/state"
	"github.com/daviribeiro/kura/internal/syncer"
	"github.com/daviribeiro/kura/internal/tui"
	"github.com/spf13/cobra"
)

// StatusOutput represents the structured status payload returned by `kura status --json`.
type StatusOutput struct {
	Online  bool                `json:"online"`
	Status  api.StatusResponse  `json:"status"`
	Targets []api.TargetStatus  `json:"targets"`
	Retries []state.RetryRecord `json:"retries"`
}

func newInitCmd(opts *rootOptions) *cobra.Command {
	var force bool
	cmd := &cobra.Command{
		Use:   "init",
		Short: "Write starter configuration file",
		RunE: func(cmd *cobra.Command, args []string) error {
			cfgPath := opts.configPath
			if !force {
				if _, err := os.Stat(cfgPath); err == nil {
					return fmt.Errorf("config file %s already exists (use --force to overwrite)", cfgPath)
				} else if !errors.Is(err, os.ErrNotExist) {
					return fmt.Errorf("check config file: %w", err)
				}
			}

			if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
				return fmt.Errorf("create config directory: %w", err)
			}
			if err := os.WriteFile(cfgPath, []byte(config.DefaultConfigYAML()), 0o644); err != nil {
				return fmt.Errorf("write config file: %w", err)
			}

			fmt.Fprintf(cmd.OutOrStdout(), "Created starter config at %s\n", cfgPath)
			return nil
		},
	}
	cmd.Flags().BoolVar(&force, "force", false, "overwrite existing config file")
	return cmd
}

func newKeygenCmd() *cobra.Command {
	var outPath string
	cmd := &cobra.Command{
		Use:   "keygen",
		Short: "Generate a new age X25519 encryption key file",
		RunE: func(cmd *cobra.Command, args []string) error {
			path := outPath
			if path == "" {
				home, err := os.UserHomeDir()
				if err != nil {
					return fmt.Errorf("resolve home directory: %w", err)
				}
				path = filepath.Join(home, ".config", "kura", "age.key")
			} else {
				path = config.ExpandPath(path)
			}

			pub, err := crypto.GenerateKeyFile(path)
			if err != nil {
				return err
			}

			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "Generated age key file: %s\n", path)
			fmt.Fprintf(out, "Public key: %s\n", pub)
			fmt.Fprintln(out, "IMPORTANT: Keep this private key file safe and NEVER paste the private key into config.yaml.")
			return nil
		},
	}
	cmd.Flags().StringVar(&outPath, "out", "", "output path for key file (default ~/.config/kura/age.key)")
	return cmd
}

func newValidateCmd(opts *rootOptions) *cobra.Command {
	var offline bool
	cmd := &cobra.Command{
		Use:   "validate",
		Short: "Validate configuration, age keys, filters, and S3 connectivity",
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.Load(opts.configPath)
			if err != nil {
				return err
			}

			ctx := cmd.Context()
			for _, t := range cfg.Targets {
				info, err := os.Stat(t.LocalPath)
				if err != nil {
					return fmt.Errorf("target %q local_path %q: %w", t.Name, t.LocalPath, err)
				}
				if !info.IsDir() {
					return fmt.Errorf("target %q local_path %q is not a directory", t.Name, t.LocalPath)
				}
				if t.Encryption.Enabled {
					if _, err := crypto.LoadIdentity(t.Encryption.KeyFile); err != nil {
						return fmt.Errorf("target %q encryption key: %w", t.Name, err)
					}
				}
				if _, err := compileFilter(t); err != nil {
					return fmt.Errorf("target %q filter: %w", t.Name, err)
				}
				if !offline {
					store, err := s3client.NewS3Store(ctx, t)
					if err != nil {
						return fmt.Errorf("target %q s3 client: %w", t.Name, err)
					}
					if err := store.HeadBucket(ctx); err != nil {
						return fmt.Errorf("target %q head bucket %q: %w", t.Name, t.Bucket, err)
					}
				}
			}

			mode := "online"
			if offline {
				mode = "offline"
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Configuration %s is valid (%d target(s), %s check passed)\n", opts.configPath, len(cfg.Targets), mode)
			return nil
		},
	}
	cmd.Flags().BoolVar(&offline, "offline", false, "skip remote S3 HeadBucket checks")
	return cmd
}

func newSyncCmd(opts *rootOptions) *cobra.Command {
	var (
		targetName string
		dryRun     bool
	)
	cmd := &cobra.Command{
		Use:   "sync",
		Short: "Run a one-shot sync for all targets or a specific target",
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.Load(opts.configPath)
			if err != nil {
				return err
			}

			st, err := state.Open(cfg.StateDB)
			if err != nil {
				return fmt.Errorf("open state db: %w", err)
			}
			defer st.Close()

			ctx := cmd.Context()
			var runtimes map[string]*syncer.TargetRuntime
			if targetName != "" {
				tc, err := resolveTargetConfig(cfg, targetName)
				if err != nil {
					return err
				}
				rt, err := buildTargetRuntime(ctx, tc)
				if err != nil {
					return err
				}
				runtimes = map[string]*syncer.TargetRuntime{tc.Name: rt}
			} else {
				runtimes, err = buildTargetRuntimes(ctx, cfg)
				if err != nil {
					return err
				}
			}

			engine := syncer.New(cfg, st, events.NewBus(), runtimes)
			if targetName != "" {
				if err := engine.SyncTarget(ctx, targetName, dryRun); err != nil {
					return err
				}
				fmt.Fprintf(cmd.OutOrStdout(), "Sync completed for target %q (dry-run=%v)\n", targetName, dryRun)
				return nil
			}

			if err := engine.SyncAll(ctx, dryRun); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Sync completed for %d target(s) (dry-run=%v)\n", len(cfg.Targets), dryRun)
			return nil
		},
	}
	cmd.Flags().StringVar(&targetName, "target", "", "sync only the named target")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "plan sync without uploading or modifying state")
	return cmd
}

func newRestoreCmd(opts *rootOptions) *cobra.Command {
	var (
		targetName string
		prefix     string
		outputDir  string
		force      bool
		dryRun     bool
	)
	cmd := &cobra.Command{
		Use:   "restore",
		Short: "Restore files from remote S3/R2 storage to local disk",
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.Load(opts.configPath)
			if err != nil {
				return err
			}

			tc, err := resolveTargetConfig(cfg, targetName)
			if err != nil {
				return err
			}

			ctx := cmd.Context()
			store, err := s3client.NewS3Store(ctx, tc)
			if err != nil {
				return fmt.Errorf("create s3 client: %w", err)
			}

			var id *age.X25519Identity
			if tc.Encryption.Enabled {
				id, err = crypto.LoadIdentity(tc.Encryption.KeyFile)
				if err != nil {
					return fmt.Errorf("load age identity: %w", err)
				}
			}

			if outputDir != "" {
				outputDir = config.ExpandPath(outputDir)
			}

			res, err := syncer.Restore(ctx, syncer.RestoreOptions{
				Target:    tc,
				Store:     store,
				Identity:  id,
				Prefix:    prefix,
				OutputDir: outputDir,
				Force:     force,
				DryRun:    dryRun,
			})
			if err != nil {
				return err
			}

			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "Restore summary (target=%s, dry-run=%v):\n", tc.Name, dryRun)
			fmt.Fprintf(out, "  Downloaded:        %d\n", res.Downloaded)
			fmt.Fprintf(out, "  SkippedIdentical:  %d\n", res.SkippedIdentical)
			fmt.Fprintf(out, "  SkippedConflict:   %d\n", res.SkippedConflict)
			fmt.Fprintf(out, "  Errors:            %d\n", res.Errors)
			for _, msg := range res.ErrorMessages {
				fmt.Fprintln(cmd.ErrOrStderr(), msg)
			}
			if res.Errors > 0 {
				return fmt.Errorf("restore completed with %d error(s)", res.Errors)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&targetName, "target", "", "target name (optional if only one target is configured)")
	cmd.Flags().StringVar(&prefix, "prefix", "", "remote sub-prefix to restore")
	cmd.Flags().StringVar(&outputDir, "output", "", "destination directory (defaults to target local_path)")
	cmd.Flags().BoolVar(&force, "force", false, "overwrite conflicting local files")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "preview restore without writing files")
	return cmd
}

func newUICmd(opts *rootOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "ui",
		Short: "Launch the interactive terminal dashboard",
		RunE: func(cmd *cobra.Command, args []string) error {
			client := buildAPIClient(opts.configPath)
			return tui.Run(client)
		},
	}
}

func newStatusCmd(opts *rootOptions) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "status",
		Short: "Show daemon and sync target status",
		RunE: func(cmd *cobra.Command, args []string) error {
			outPayload := collectStatus(cmd.Context(), opts.configPath)
			if asJSON {
				enc := json.NewEncoder(cmd.OutOrStdout())
				enc.SetIndent("", "  ")
				return enc.Encode(outPayload)
			}
			printHumanStatus(cmd.OutOrStdout(), outPayload)
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "output status as JSON")
	return cmd
}

func newServiceCmd(opts *rootOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "service",
		Short: "Manage the systemd user service for kura daemon",
	}

	cmd.AddCommand(
		&cobra.Command{
			Use:   "install",
			Short: "Install and enable the kura systemd user service",
			RunE: func(cmd *cobra.Command, args []string) error {
				binPath, err := os.Executable()
				if err != nil {
					return fmt.Errorf("resolve executable path: %w", err)
				}
				if err := service.Install(binPath, opts.configPath); err != nil {
					return err
				}
				fmt.Fprintln(cmd.OutOrStdout(), "Installed and enabled kura.service")
				return nil
			},
		},
		&cobra.Command{
			Use:   "uninstall",
			Short: "Disable and remove the kura systemd user service",
			RunE: func(cmd *cobra.Command, args []string) error {
				if err := service.Uninstall(); err != nil {
					return err
				}
				fmt.Fprintln(cmd.OutOrStdout(), "Uninstalled kura.service")
				return nil
			},
		},
		&cobra.Command{
			Use:   "start",
			Short: "Start kura.service",
			RunE: func(cmd *cobra.Command, args []string) error {
				if err := service.Start(); err != nil {
					return err
				}
				fmt.Fprintln(cmd.OutOrStdout(), "Started kura.service")
				return nil
			},
		},
		&cobra.Command{
			Use:   "stop",
			Short: "Stop kura.service",
			RunE: func(cmd *cobra.Command, args []string) error {
				if err := service.Stop(); err != nil {
					return err
				}
				fmt.Fprintln(cmd.OutOrStdout(), "Stopped kura.service")
				return nil
			},
		},
		&cobra.Command{
			Use:   "status",
			Short: "Show systemctl status for kura.service",
			RunE: func(cmd *cobra.Command, args []string) error {
				out, err := service.Status()
				fmt.Fprint(cmd.OutOrStdout(), out)
				return err
			},
		},
	)

	return cmd
}

func collectStatus(ctx context.Context, cfgPath string) StatusOutput {
	client := buildAPIClient(cfgPath)
	reqCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()

	st, err := client.Status(reqCtx)
	if err == nil {
		targets, tErr := client.Targets(reqCtx)
		retries, rErr := client.Retries(reqCtx)
		if tErr == nil && rErr == nil {
			if targets == nil {
				targets = []api.TargetStatus{}
			}
			if retries == nil {
				retries = []state.RetryRecord{}
			}
			return StatusOutput{
				Online:  true,
				Status:  st,
				Targets: targets,
				Retries: retries,
			}
		}
	}

	return collectOfflineStatus(ctx, cfgPath)
}

func collectOfflineStatus(ctx context.Context, cfgPath string) StatusOutput {
	out := StatusOutput{
		Online:  false,
		Status:  api.StatusResponse{State: "offline"},
		Targets: []api.TargetStatus{},
		Retries: []state.RetryRecord{},
	}

	cfg, err := config.Load(cfgPath)
	if err != nil {
		return out
	}

	if _, err := os.Stat(cfg.StateDB); err != nil {
		for _, t := range cfg.Targets {
			out.Targets = append(out.Targets, api.TargetStatus{
				Name:      t.Name,
				LocalPath: t.LocalPath,
				Bucket:    t.Bucket,
				State:     "offline",
			})
		}
		return out
	}

	st, err := state.Open(cfg.StateDB)
	if err != nil {
		return out
	}
	defer st.Close()

	for _, t := range cfg.Targets {
		stats, err := st.GetTargetStats(ctx, t.Name)
		ts := api.TargetStatus{
			Name:      t.Name,
			LocalPath: t.LocalPath,
			Bucket:    t.Bucket,
			State:     "offline",
		}
		if err == nil {
			ts.FileCount = stats.FileCount
			ts.TotalBytes = stats.TotalBytes
			ts.LastSyncAt = stats.LastSyncAt
			out.Status.TotalFiles += stats.FileCount
			out.Status.TotalBytes += stats.TotalBytes
		}
		out.Targets = append(out.Targets, ts)
	}

	if retries, err := st.ListRetries(ctx); err == nil && retries != nil {
		out.Retries = retries
		out.Status.QueuedRetries = len(retries)
	}

	return out
}

func printHumanStatus(w io.Writer, s StatusOutput) {
	daemonState := "offline"
	if s.Online {
		daemonState = "online"
	}
	fmt.Fprintf(w, "Daemon: %s (state=%s, paused=%v)\n", daemonState, s.Status.State, s.Status.Paused)
	fmt.Fprintf(w, "Totals: %d files, %d bytes, %d active uploads, %d queued retries, %d errors\n",
		s.Status.TotalFiles, s.Status.TotalBytes, s.Status.ActiveUploads, s.Status.QueuedRetries, s.Status.ErrorCount)

	if len(s.Targets) > 0 {
		fmt.Fprintln(w, "Targets:")
		for _, t := range s.Targets {
			fmt.Fprintf(w, "  - %-16s state=%-8s files=%-6d bytes=%d\n", t.Name, t.State, t.FileCount, t.TotalBytes)
		}
	}
	if len(s.Retries) > 0 {
		fmt.Fprintf(w, "Queued retries: %d\n", len(s.Retries))
	}
}

func buildAPIClient(cfgPath string) *api.Client {
	listenAddr := "127.0.0.1:4731"
	unixSock := fmt.Sprintf("/run/user/%d/kura.sock", os.Getuid())

	if cfg, err := config.Load(cfgPath); err == nil {
		if cfg.API.ListenAddr != "" {
			listenAddr = cfg.API.ListenAddr
		}
		unixSock = cfg.API.UnixSocket
	}

	baseURL := ""
	if listenAddr != "" {
		baseURL = "http://" + listenAddr
	}
	return api.NewClient(baseURL, unixSock)
}

func buildTargetRuntimes(ctx context.Context, cfg *config.Config) (map[string]*syncer.TargetRuntime, error) {
	runtimes := make(map[string]*syncer.TargetRuntime, len(cfg.Targets))
	for _, t := range cfg.Targets {
		rt, err := buildTargetRuntime(ctx, t)
		if err != nil {
			return nil, err
		}
		runtimes[t.Name] = rt
	}
	return runtimes, nil
}

func buildTargetRuntime(ctx context.Context, t config.TargetConfig) (*syncer.TargetRuntime, error) {
	store, err := s3client.NewS3Store(ctx, t)
	if err != nil {
		return nil, fmt.Errorf("target %q s3 store: %w", t.Name, err)
	}
	matcher, err := compileFilter(t)
	if err != nil {
		return nil, fmt.Errorf("target %q filter: %w", t.Name, err)
	}

	var id *age.X25519Identity
	if t.Encryption.Enabled {
		id, err = crypto.LoadIdentity(t.Encryption.KeyFile)
		if err != nil {
			return nil, fmt.Errorf("target %q age identity: %w", t.Name, err)
		}
	}

	return &syncer.TargetRuntime{
		Config:   t,
		Store:    store,
		Matcher:  matcher,
		Identity: id,
	}, nil
}

func compileFilter(t config.TargetConfig) (*filter.Matcher, error) {
	return filter.New(t.LocalPath, filter.Rules{
		IncludeFiles:     t.IncludeFiles,
		ExcludeFiles:     t.ExcludeFiles,
		ExcludeFileTypes: t.ExcludeFileTypes,
		RespectGitignore: t.EffectiveRespectGitignore(),
	})
}

func resolveTargetConfig(cfg *config.Config, name string) (config.TargetConfig, error) {
	if name == "" {
		if len(cfg.Targets) == 1 {
			return cfg.Targets[0], nil
		}
		return config.TargetConfig{}, errors.New("--target is required when multiple targets are configured")
	}
	for _, t := range cfg.Targets {
		if t.Name == name {
			return t, nil
		}
	}
	return config.TargetConfig{}, fmt.Errorf("target %q not found in config", name)
}

func newLsCmd(opts *rootOptions) *cobra.Command {
	var (
		targetName string
		prefix     string
	)
	cmd := &cobra.Command{
		Use:   "ls",
		Short: "List remote objects stored in S3/R2 for a target",
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.Load(opts.configPath)
			if err != nil {
				return err
			}
			tc, err := resolveTargetConfig(cfg, targetName)
			if err != nil {
				return err
			}
			store, err := s3client.NewS3Store(cmd.Context(), tc)
			if err != nil {
				return err
			}
			fullPrefix := strings.TrimPrefix(strings.TrimSuffix(tc.Prefix, "/")+"/"+strings.TrimPrefix(prefix, "/"), "/")
			if tc.Prefix == "" && prefix == "" {
				fullPrefix = ""
			}
			objs, err := store.ListObjects(cmd.Context(), fullPrefix)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			var total int64
			for _, obj := range objs {
				total += obj.Size
				fmt.Fprintf(out, "%10d  %s  %s\n", obj.Size, obj.LastModified.UTC().Format("2006-01-02 15:04"), obj.Key)
			}
			fmt.Fprintf(out, "Total: %d object(s), %d bytes\n", len(objs), total)
			return nil
		},
	}
	cmd.Flags().StringVar(&targetName, "target", "", "target name (defaults to sole target if only 1 configured)")
	cmd.Flags().StringVar(&prefix, "prefix", "", "optional relative prefix filter")
	return cmd
}

func newVerifyCmd(opts *rootOptions) *cobra.Command {
	var targetName string
	cmd := &cobra.Command{
		Use:   "verify",
		Short: "Audit local state.db against remote S3/R2 objects and local disk",
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.Load(opts.configPath)
			if err != nil {
				return err
			}
			tc, err := resolveTargetConfig(cfg, targetName)
			if err != nil {
				return err
			}
			st, err := state.Open(cfg.StateDB)
			if err != nil {
				return err
			}
			defer st.Close()

			store, err := s3client.NewS3Store(cmd.Context(), tc)
			if err != nil {
				return err
			}
			res, err := syncer.Verify(cmd.Context(), syncer.VerifyOptions{
				Target: tc,
				Store:  store,
				State:  st,
			})
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "Verify summary (target=%s):\n", tc.Name)
			fmt.Fprintf(out, "  Synced OK:      %d\n", res.SyncedOK)
			fmt.Fprintf(out, "  Missing remote: %d\n", len(res.MissingRemote))
			fmt.Fprintf(out, "  Orphan remote:  %d\n", len(res.OrphanRemote))
			fmt.Fprintf(out, "  Missing local:  %d\n", len(res.MissingLocal))
			for _, p := range res.MissingRemote {
				fmt.Fprintf(out, "  [missing-remote] %s\n", p)
			}
			for _, p := range res.OrphanRemote {
				fmt.Fprintf(out, "  [orphan-remote]  %s\n", p)
			}
			for _, p := range res.MissingLocal {
				fmt.Fprintf(out, "  [missing-local]  %s\n", p)
			}
			if len(res.MissingRemote) > 0 {
				return fmt.Errorf("verify found %d file(s) missing on remote storage", len(res.MissingRemote))
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&targetName, "target", "", "target name (defaults to sole target if only 1 configured)")
	return cmd
}

func newPruneCmd(opts *rootOptions) *cobra.Command {
	var (
		targetName string
		dryRun     bool
	)
	cmd := &cobra.Command{
		Use:   "prune",
		Short: "Find or delete remote orphan objects no longer present locally",
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.Load(opts.configPath)
			if err != nil {
				return err
			}
			tc, err := resolveTargetConfig(cfg, targetName)
			if err != nil {
				return err
			}
			st, err := state.Open(cfg.StateDB)
			if err != nil {
				return err
			}
			defer st.Close()

			store, err := s3client.NewS3Store(cmd.Context(), tc)
			if err != nil {
				return err
			}
			matcher, err := compileFilter(tc)
			if err != nil {
				return err
			}
			res, err := syncer.Prune(cmd.Context(), syncer.PruneOptions{
				Target:  tc,
				Store:   store,
				State:   st,
				Matcher: matcher,
				DryRun:  dryRun,
			})
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			for _, item := range res.Orphans {
				action := "deleted"
				if dryRun {
					action = "would-delete"
				}
				fmt.Fprintf(out, "  [%s] %s (%d bytes)\n", action, item.Key, item.Size)
			}
			fmt.Fprintf(out, "Prune summary (target=%s, dry-run=%v):\n", tc.Name, dryRun)
			fmt.Fprintf(out, "  Orphans:    %d (%d bytes)\n", len(res.Orphans), res.TotalBytes)
			fmt.Fprintf(out, "  Deleted:    %d\n", res.Deleted)
			fmt.Fprintf(out, "  Errors:     %d\n", res.Errors)
			for _, msg := range res.ErrorMessages {
				fmt.Fprintf(cmd.ErrOrStderr(), "  error: %s\n", msg)
			}
			if res.Errors > 0 {
				return fmt.Errorf("prune completed with %d error(s)", res.Errors)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&targetName, "target", "", "target name (defaults to sole target if only 1 configured)")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "list orphan remote objects without deleting them")
	return cmd
}

func newGCCmd(opts *rootOptions) *cobra.Command {
	var (
		targetName string
		olderThan  time.Duration
		dryRun     bool
	)
	cmd := &cobra.Command{
		Use:   "gc",
		Short: "List or abort incomplete multipart uploads in S3/R2",
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.Load(opts.configPath)
			if err != nil {
				return err
			}
			tc, err := resolveTargetConfig(cfg, targetName)
			if err != nil {
				return err
			}
			store, err := s3client.NewS3Store(cmd.Context(), tc)
			if err != nil {
				return err
			}
			uploads, err := store.ListMultipartUploads(cmd.Context(), tc.Prefix)
			if err != nil {
				return err
			}

			out := cmd.OutOrStdout()
			now := time.Now().UTC()
			var matched, aborted, errCount int
			for _, u := range uploads {
				age := now.Sub(u.Initiated)
				if olderThan > 0 && age < olderThan {
					continue
				}
				matched++
				if dryRun {
					fmt.Fprintf(out, "  [would-abort] %s (upload=%s, age=%s)\n", u.Key, u.UploadID, age.Round(time.Second))
					continue
				}
				if err := store.AbortMultipartUpload(cmd.Context(), u.Key, u.UploadID); err != nil {
					errCount++
					fmt.Fprintf(cmd.ErrOrStderr(), "  error aborting %s (%s): %v\n", u.Key, u.UploadID, err)
					continue
				}
				aborted++
				fmt.Fprintf(out, "  [aborted] %s (upload=%s, age=%s)\n", u.Key, u.UploadID, age.Round(time.Second))
			}

			fmt.Fprintf(out, "GC summary (target=%s, older-than=%s, dry-run=%v):\n", tc.Name, olderThan, dryRun)
			fmt.Fprintf(out, "  Total incomplete: %d\n", len(uploads))
			fmt.Fprintf(out, "  Eligible:         %d\n", matched)
			fmt.Fprintf(out, "  Aborted:          %d\n", aborted)
			fmt.Fprintf(out, "  Errors:           %d\n", errCount)
			if errCount > 0 {
				return fmt.Errorf("gc completed with %d error(s)", errCount)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&targetName, "target", "", "target name (defaults to sole target if only 1 configured)")
	cmd.Flags().DurationVar(&olderThan, "older-than", 24*time.Hour, "only abort uploads older than this duration (0 = all)")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "list incomplete multipart uploads without aborting them")
	return cmd
}
