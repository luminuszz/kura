package cli

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/daviribeiro/kura/internal/api"
	"github.com/daviribeiro/kura/internal/config"
	"github.com/daviribeiro/kura/internal/events"
	"github.com/daviribeiro/kura/internal/state"
	"github.com/daviribeiro/kura/internal/syncer"
	"github.com/daviribeiro/kura/internal/watcher"
	"github.com/fsnotify/fsnotify"
	"github.com/spf13/cobra"
)

const retryPollInterval = 15 * time.Second

func newDaemonCmd(opts *rootOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "daemon",
		Short: "Run the Kura background sync daemon",
		RunE: func(cmd *cobra.Command, args []string) error {
			logger := slog.New(slog.NewTextHandler(cmd.ErrOrStderr(), &slog.HandlerOptions{
				Level: slog.LevelInfo,
			}))
			return runDaemon(cmd.Context(), opts.configPath, logger)
		},
	}
}

func runDaemon(parentCtx context.Context, cfgPath string, logger *slog.Logger) error {
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return err
	}

	st, err := state.Open(cfg.StateDB)
	if err != nil {
		return fmt.Errorf("open state db: %w", err)
	}
	defer st.Close()

	daemonCtx, cancel := context.WithCancel(parentCtx)
	defer cancel()

	bus := events.NewBus()
	runtimes, err := buildTargetRuntimes(daemonCtx, cfg)
	if err != nil {
		return err
	}
	engine := syncer.New(cfg, st, bus, runtimes)

	ctrl := &daemonController{
		baseCtx: daemonCtx,
		cfg:     cfg,
		store:   st,
		bus:     bus,
		engine:  engine,
		logger:  logger,
	}

	if err := ctrl.startWatcher(cfg, engine); err != nil {
		return fmt.Errorf("start watcher: %w", err)
	}
	defer ctrl.stopWatcher()

	srv := api.NewServer(cfg.API.ListenAddr, cfg.API.UnixSocket, Version, ctrl, bus)

	var wg sync.WaitGroup
	errCh := make(chan error, 1)

	wg.Add(1)
	go func() {
		defer wg.Done()
		logger.Info("starting api server", "listen_addr", cfg.API.ListenAddr, "unix_socket", cfg.API.UnixSocket)
		if err := srv.Start(daemonCtx); err != nil && !errors.Is(err, context.Canceled) {
			errCh <- err
		}
	}()

	ctrl.goBackground(func(ctx context.Context) {
		logger.Info("starting initial sync")
		if err := ctrl.currentEngine().SyncAll(ctx, false); err != nil && !errors.Is(err, context.Canceled) {
			logger.Error("initial sync completed with errors", "error", err)
		}
	})

	wg.Add(1)
	go func() {
		defer wg.Done()
		ticker := time.NewTicker(retryPollInterval)
		defer ticker.Stop()
		for {
			select {
			case <-daemonCtx.Done():
				return
			case <-ticker.C:
				if err := ctrl.currentEngine().ProcessRetries(daemonCtx); err != nil && !errors.Is(err, context.Canceled) {
					logger.Warn("process retries failed", "error", err)
				}
			}
		}
	}()

	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			ctrl.mu.RLock()
			mins := ctrl.cfg.Defaults.ReconcileIntervalMinutes
			ctrl.mu.RUnlock()

			wait := time.Minute
			if mins > 0 {
				wait = time.Duration(mins) * time.Minute
			}
			timer := time.NewTimer(wait)
			select {
			case <-daemonCtx.Done():
				timer.Stop()
				return
			case <-timer.C:
				if mins <= 0 {
					continue
				}
				eng := ctrl.currentEngine()
				if eng.IsGlobalPaused() {
					continue
				}
				logger.Info("starting periodic reconciliation")
				if err := eng.SyncAll(daemonCtx, false); err != nil && !errors.Is(err, context.Canceled) {
					logger.Warn("periodic reconciliation completed with errors", "error", err)
				}
			}
		}
	}()

	wg.Add(1)
	go func() {
		defer wg.Done()
		watchConfigAndSignals(daemonCtx, cfgPath, ctrl, logger)
	}()

	sigTermCh := make(chan os.Signal, 1)
	signal.Notify(sigTermCh, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(sigTermCh)

	var runErr error
	select {
	case <-daemonCtx.Done():
	case sig := <-sigTermCh:
		logger.Info("received shutdown signal", "signal", sig.String())
		cancel()
	case err := <-errCh:
		runErr = err
		cancel()
	}

	cancel()
	ctrl.stopWatcher()
	wg.Wait()
	ctrl.Wait()
	logger.Info("daemon stopped")
	return runErr
}

func watchConfigAndSignals(ctx context.Context, cfgPath string, ctrl *daemonController, logger *slog.Logger) {
	sigHupCh := make(chan os.Signal, 1)
	signal.Notify(sigHupCh, syscall.SIGHUP)
	defer signal.Stop(sigHupCh)

	absCfg, err := filepath.Abs(cfgPath)
	if err != nil {
		absCfg = cfgPath
	}
	cfgDir := filepath.Dir(absCfg)
	cfgBase := filepath.Base(absCfg)

	fw, err := fsnotify.NewWatcher()
	if err != nil {
		logger.Warn("config fsnotify watcher unavailable; using SIGHUP only", "error", err)
	} else {
		defer fw.Close()
		if err := fw.Add(cfgDir); err != nil {
			logger.Warn("failed to watch config directory; using SIGHUP only", "dir", cfgDir, "error", err)
		}
	}

	var fwEvents <-chan fsnotify.Event
	var fwErrors <-chan error
	if fw != nil {
		fwEvents = fw.Events
		fwErrors = fw.Errors
	}

	var debounceTimer *time.Timer
	var debounceC <-chan time.Time

	for {
		select {
		case <-ctx.Done():
			if debounceTimer != nil {
				debounceTimer.Stop()
			}
			return
		case <-sigHupCh:
			logger.Info("reloading configuration on SIGHUP")
			ctrl.reload(cfgPath)
		case ev, ok := <-fwEvents:
			if !ok {
				fwEvents = nil
				continue
			}
			if filepath.Base(ev.Name) != cfgBase {
				continue
			}
			if !ev.Has(fsnotify.Write) && !ev.Has(fsnotify.Create) && !ev.Has(fsnotify.Rename) {
				continue
			}
			if debounceTimer == nil {
				debounceTimer = time.NewTimer(200 * time.Millisecond)
				debounceC = debounceTimer.C
			} else {
				debounceTimer.Reset(200 * time.Millisecond)
			}
		case <-debounceC:
			debounceC = nil
			debounceTimer = nil
			logger.Info("reloading configuration on file change", "path", cfgPath)
			ctrl.reload(cfgPath)
		case err, ok := <-fwErrors:
			if !ok {
				fwErrors = nil
				continue
			}
			logger.Warn("config watcher error", "error", err)
		}
	}
}

type daemonController struct {
	mu            sync.RWMutex
	baseCtx       context.Context
	cfg           *config.Config
	store         state.Store
	bus           *events.Bus
	engine        *syncer.Engine
	watcherCancel context.CancelFunc
	watcherDone   chan struct{}
	logger        *slog.Logger
	bgWG          sync.WaitGroup
	shuttingDown  atomic.Bool
}

func (c *daemonController) goBackground(fn func(ctx context.Context)) bool {
	c.mu.RLock()
	if c.shuttingDown.Load() {
		c.mu.RUnlock()
		return false
	}
	c.bgWG.Add(1)
	c.mu.RUnlock()

	go func() {
		defer c.bgWG.Done()
		if c.shuttingDown.Load() {
			return
		}
		fn(c.baseCtx)
	}()
	return true
}

func (c *daemonController) Wait() {
	c.mu.Lock()
	c.shuttingDown.Store(true)
	c.mu.Unlock()
	c.bgWG.Wait()
}

func (c *daemonController) currentEngine() *syncer.Engine {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.engine
}

func (c *daemonController) startWatcher(cfg *config.Config, engine *syncer.Engine) error {
	debounce := time.Duration(cfg.Defaults.DebounceMS) * time.Millisecond
	wCtx, wCancel := context.WithCancel(c.baseCtx)

	mgr, err := watcher.New(debounce, func(ev watcher.Event) {
		if err := engine.HandleFileEvent(wCtx, ev.Target, ev.AbsPath, ev.Op == watcher.OpRemove); err != nil && !errors.Is(err, context.Canceled) {
			c.logger.Warn("handle file event failed", "target", ev.Target, "path", ev.AbsPath, "op", ev.Op, "error", err)
		}
	})
	if err != nil {
		wCancel()
		return err
	}
	mgr.SetErrorHandler(func(err error) {
		if c.logger != nil {
			c.logger.Error("watcher error", "err", err)
		} else {
			slog.Error("watcher error", "err", err)
		}
	})

	for _, t := range cfg.Targets {
		if err := mgr.AddRoot(t.Name, t.LocalPath, time.Duration(t.DebounceMS)*time.Millisecond); err != nil {
			wCancel()
			_ = mgr.Close()
			return fmt.Errorf("watch target %q (%s): %w", t.Name, t.LocalPath, err)
		}
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := mgr.Start(wCtx); err != nil && !errors.Is(err, context.Canceled) {
			c.logger.Warn("watcher exited with error", "error", err)
		}
	}()

	c.mu.Lock()
	c.watcherCancel = wCancel
	c.watcherDone = done
	c.mu.Unlock()
	return nil
}

func (c *daemonController) stopWatcher() {
	c.mu.Lock()
	cancel := c.watcherCancel
	done := c.watcherDone
	c.watcherCancel = nil
	c.watcherDone = nil
	c.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}

func (c *daemonController) reload(cfgPath string) {
	newCfg, err := config.Load(cfgPath)
	if err != nil {
		c.logger.Error("config reload failed; keeping previous config", "error", err)
		return
	}

	runtimes, err := buildTargetRuntimes(c.baseCtx, newCfg)
	if err != nil {
		c.logger.Error("rebuild target runtimes failed; keeping previous config", "error", err)
		return
	}

	oldEngine := c.currentEngine()
	newEngine := syncer.New(newCfg, c.store, c.bus, runtimes)
	if oldEngine != nil {
		if oldEngine.IsGlobalPaused() {
			newEngine.Pause("")
		} else {
			for _, t := range newCfg.Targets {
				if oldEngine.IsPaused(t.Name) {
					newEngine.Pause(t.Name)
				}
			}
		}
	}

	c.stopWatcher()
	if err := c.startWatcher(newCfg, newEngine); err != nil {
		c.logger.Error("restart watcher failed on reload; keeping previous engine", "error", err)
		if rbErr := c.startWatcher(c.cfg, oldEngine); rbErr != nil {
			c.logger.Error("rollback watcher failed on reload", "error", rbErr)
		}
		return
	}

	c.mu.Lock()
	c.cfg = newCfg
	c.engine = newEngine
	c.mu.Unlock()

	c.logger.Info("configuration reloaded", "targets", len(newCfg.Targets))
	c.goBackground(func(ctx context.Context) {
		if err := newEngine.SyncAll(ctx, false); err != nil && !errors.Is(err, context.Canceled) {
			c.logger.Error("post-reload sync failed", "error", err)
		}
	})
}

func (c *daemonController) Status(ctx context.Context) (api.StatusResponse, error) {
	eng := c.currentEngine()
	statuses := eng.TargetStatuses()
	active := eng.ActiveTransfers()
	paused := eng.IsGlobalPaused()

	retries, err := c.store.ListRetries(ctx)
	if err != nil {
		return api.StatusResponse{}, err
	}

	var totalFiles, totalBytes int64
	var errCount int
	stateStr := "idle"
	if paused {
		stateStr = "paused"
	} else if len(active) > 0 {
		stateStr = "syncing"
	}

	for _, ts := range statuses {
		if ts.State == "error" {
			errCount++
			if stateStr == "idle" {
				stateStr = "error"
			}
		} else if ts.State == "syncing" && !paused {
			stateStr = "syncing"
		}
		stats, err := c.store.GetTargetStats(ctx, ts.Name)
		if err == nil {
			totalFiles += stats.FileCount
			totalBytes += stats.TotalBytes
		}
	}

	return api.StatusResponse{
		State:         stateStr,
		ActiveUploads: len(active),
		QueuedRetries: len(retries),
		ErrorCount:    errCount,
		TotalFiles:    totalFiles,
		TotalBytes:    totalBytes,
		Paused:        paused,
	}, nil
}

func (c *daemonController) Targets(ctx context.Context) ([]api.TargetStatus, error) {
	statuses := c.currentEngine().TargetStatuses()
	out := make([]api.TargetStatus, 0, len(statuses))
	for _, ts := range statuses {
		item := api.TargetStatus{
			Name:      ts.Name,
			LocalPath: ts.LocalPath,
			Bucket:    ts.Bucket,
			State:     ts.State,
			Paused:    ts.Paused,
			LastError: ts.LastError,
		}
		if stats, err := c.store.GetTargetStats(ctx, ts.Name); err == nil {
			item.FileCount = stats.FileCount
			item.TotalBytes = stats.TotalBytes
			item.LastSyncAt = stats.LastSyncAt
		}
		out = append(out, item)
	}
	return out, nil
}

func (c *daemonController) Transfers(ctx context.Context) (api.TransfersResponse, error) {
	active := c.currentEngine().ActiveTransfers()
	items := make([]api.TransferItem, 0, len(active))
	for _, tr := range active {
		pct := 0.0
		if tr.TotalBytes > 0 {
			pct = float64(tr.BytesTransferred) * 100 / float64(tr.TotalBytes)
			if pct > 100 {
				pct = 100
			}
		}
		items = append(items, api.TransferItem{
			Target:           tr.Target,
			RelPath:          tr.RelPath,
			BytesTransferred: tr.BytesTransferred,
			TotalBytes:       tr.TotalBytes,
			SpeedBps:         tr.SpeedBps,
			Percent:          pct,
			StartedAt:        tr.StartedAt,
		})
	}

	recent, err := c.store.RecentActivity(ctx, 50)
	if err != nil {
		return api.TransfersResponse{}, err
	}
	if recent == nil {
		recent = []state.ActivityRecord{}
	}

	return api.TransfersResponse{
		Active: items,
		Recent: recent,
	}, nil
}

func (c *daemonController) Retries(ctx context.Context) ([]state.RetryRecord, error) {
	return c.store.ListRetries(ctx)
}

func (c *daemonController) Pause(target string) {
	c.currentEngine().Pause(target)
}

func (c *daemonController) Resume(target string) {
	c.currentEngine().Resume(target)
}

func (c *daemonController) TriggerSync(_ context.Context, target string) error {
	if c.shuttingDown.Load() {
		return errors.New("daemon is shutting down")
	}
	eng := c.currentEngine()
	if target != "" {
		found := false
		for _, ts := range eng.TargetStatuses() {
			if ts.Name == target {
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("unknown target %q", target)
		}
		if !c.goBackground(func(ctx context.Context) {
			if err := eng.SyncTarget(ctx, target, false); err != nil && !errors.Is(err, context.Canceled) {
				c.logger.Error("triggered sync failed", "target", target, "error", err)
			}
		}) {
			return errors.New("daemon is shutting down")
		}
		return nil
	}

	if !c.goBackground(func(ctx context.Context) {
		if err := eng.SyncAll(ctx, false); err != nil && !errors.Is(err, context.Canceled) {
			c.logger.Error("triggered sync all failed", "error", err)
		}
	}) {
		return errors.New("daemon is shutting down")
	}
	return nil
}

func (c *daemonController) FlushRetries(ctx context.Context) error {
	if c.shuttingDown.Load() {
		return errors.New("daemon is shutting down")
	}
	if err := c.store.FlushRetries(ctx); err != nil {
		return err
	}
	eng := c.currentEngine()
	if !c.goBackground(func(bgCtx context.Context) {
		if err := eng.ProcessRetries(bgCtx); err != nil && !errors.Is(err, context.Canceled) {
			c.logger.Error("flush retries failed", "error", err)
		}
	}) {
		return errors.New("daemon is shutting down")
	}
	return nil
}
