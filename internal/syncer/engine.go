package syncer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"filippo.io/age"
	"github.com/daviribeiro/kura/internal/config"
	"github.com/daviribeiro/kura/internal/crypto"
	"github.com/daviribeiro/kura/internal/events"
	"github.com/daviribeiro/kura/internal/filter"
	"github.com/daviribeiro/kura/internal/s3client"
	"github.com/daviribeiro/kura/internal/state"
)

const (
	baseRetryBackoff = 15 * time.Second
	maxRetryBackoff  = 15 * time.Minute
)

// TargetRuntime holds runtime dependencies for a single configured sync target.
type TargetRuntime struct {
	Config   config.TargetConfig
	Store    s3client.ObjectStore
	Matcher  *filter.Matcher
	Identity *age.X25519Identity
}

// ActiveTransfer represents an in-flight upload.
type ActiveTransfer struct {
	Target           string
	RelPath          string
	BytesTransferred int64
	TotalBytes       int64
	SpeedBps         int64
	StartedAt        time.Time
}

// TargetStatus summarizes the current state of a sync target.
type TargetStatus struct {
	Name      string
	LocalPath string
	Bucket    string
	State     string // "idle", "syncing", "paused", "error"
	Paused    bool
	LastError string
}

// Engine coordinates directory scans, real-time file events, retries, and pause/resume state.
type Engine struct {
	state       state.Store
	bus         *events.Bus
	targets     map[string]*TargetRuntime
	targetOrder []string

	mu           sync.RWMutex
	globalPaused bool
	targetPaused map[string]bool
	statuses     map[string]TargetStatus
	active       map[string]ActiveTransfer

	fileMu     sync.Mutex
	inFlight   map[string]chan struct{}
	uploadSems map[string]chan struct{}
}

// New constructs an Engine for the given configuration, state store, event bus, and target runtimes.
func New(cfg *config.Config, st state.Store, bus *events.Bus, targets map[string]*TargetRuntime) *Engine {
	statuses := make(map[string]TargetStatus, len(targets))
	var order []string
	seen := make(map[string]struct{}, len(targets))

	if cfg != nil {
		for _, tc := range cfg.Targets {
			if _, ok := targets[tc.Name]; ok {
				order = append(order, tc.Name)
				seen[tc.Name] = struct{}{}
			}
		}
	}
	var extra []string
	for name := range targets {
		if _, ok := seen[name]; !ok {
			extra = append(extra, name)
		}
	}
	sort.Strings(extra)
	order = append(order, extra...)

	uploadSems := make(map[string]chan struct{}, len(targets))
	for _, name := range order {
		rt := targets[name]
		statuses[name] = TargetStatus{
			Name:      name,
			LocalPath: rt.Config.LocalPath,
			Bucket:    rt.Config.Bucket,
			State:     "idle",
		}
		conc := rt.Config.MaxConcurrency
		if conc < 1 {
			conc = 4
		}
		uploadSems[name] = make(chan struct{}, conc)
	}

	return &Engine{
		state:        st,
		bus:          bus,
		targets:      targets,
		targetOrder:  order,
		targetPaused: make(map[string]bool),
		statuses:     statuses,
		active:       make(map[string]ActiveTransfer),
		inFlight:     make(map[string]chan struct{}),
		uploadSems:   uploadSems,
	}
}

// SyncAll runs SyncTarget for all configured targets concurrently.
func (e *Engine) SyncAll(ctx context.Context, dryRun bool) error {
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		errs []error
	)
	for _, name := range e.targetOrder {
		name := name
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := e.SyncTarget(ctx, name, dryRun); err != nil {
				mu.Lock()
				errs = append(errs, fmt.Errorf("target %s: %w", name, err))
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	return errors.Join(errs...)
}

type localFile struct {
	absPath string
	relPath string
	size    int64
	mtimeNS int64
	sha256  string
}

// SyncTarget scans LocalPath, skips unchanged files, uploads new/changed files up to max_concurrency,
// and optionally deletes remote objects removed locally when EffectiveDeleteRemote() is true.
func (e *Engine) SyncTarget(ctx context.Context, name string, dryRun bool) error {
	rt, ok := e.targets[name]
	if !ok {
		return fmt.Errorf("unknown target %q", name)
	}
	if e.IsPaused(name) {
		return nil
	}

	e.setTargetState(name, "syncing", "")

	localFiles := make(map[string]localFile)
	walkErr := filepath.WalkDir(rt.Config.LocalPath, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if d.Type()&os.ModeSymlink != 0 {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}

		rel, err := filepath.Rel(rt.Config.LocalPath, path)
		if err != nil {
			return err
		}
		relSlash := filepath.ToSlash(rel)
		if relSlash == "." {
			return nil
		}

		if rt.Matcher != nil && !rt.Matcher.Match(relSlash, d.IsDir()) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}

		info, err := d.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		if rt.Config.MaxFileSize > 0 && info.Size() > rt.Config.MaxFileSize {
			return nil
		}

		localFiles[relSlash] = localFile{
			absPath: path,
			relPath: relSlash,
			size:    info.Size(),
			mtimeNS: info.ModTime().UnixNano(),
		}
		return nil
	})
	if walkErr != nil {
		e.setTargetState(name, "error", walkErr.Error())
		return walkErr
	}

	var toUpload []localFile
	for _, f := range localFiles {
		unchanged, err := e.isUnchanged(ctx, name, rt, &f, dryRun)
		if err != nil {
			e.setTargetState(name, "error", err.Error())
			return err
		}
		if unchanged {
			continue
		}
		toUpload = append(toUpload, f)
	}

	if dryRun {
		e.finishTargetState(name, nil)
		return nil
	}

	concurrency := rt.Config.MaxConcurrency
	if concurrency < 1 {
		concurrency = 1
	}

	var errs []error
	if len(toUpload) > 0 {
		if err := runBounded(ctx, concurrency, toUpload, func(f localFile) error {
			return e.uploadFile(ctx, name, rt, f, 0)
		}); err != nil {
			errs = append(errs, err)
		}
	}

	if rt.Config.EffectiveDeleteRemote() {
		recs, err := e.state.ListFilesByTarget(ctx, name)
		if err != nil {
			errs = append(errs, err)
		} else {
			var toDelete []state.FileRecord
			for _, rec := range recs {
				if _, exists := localFiles[rec.RelPath]; !exists {
					toDelete = append(toDelete, rec)
				}
			}
			if len(toDelete) > 0 {
				if err := runBounded(ctx, concurrency, toDelete, func(rec state.FileRecord) error {
					return e.deleteRemoteFile(ctx, name, rt, rec.RelPath, rec.RemoteKey, 0)
				}); err != nil {
					errs = append(errs, err)
				}
			}
		}
	}

	joined := errors.Join(errs...)
	e.finishTargetState(name, joined)
	return joined
}

// HandleFileEvent processes a single filesystem create/modify/remove event for target.
func (e *Engine) HandleFileEvent(ctx context.Context, target, absPath string, isRemove bool) error {
	rt, ok := e.targets[target]
	if !ok {
		return fmt.Errorf("unknown target %q", target)
	}
	if e.IsPaused(target) {
		return nil
	}

	rel, err := filepath.Rel(rt.Config.LocalPath, absPath)
	if err != nil {
		return err
	}
	relSlash := filepath.ToSlash(rel)
	if relSlash == "." || relSlash == ".." || strings.HasPrefix(relSlash, "../") {
		return fmt.Errorf("path %q is outside target root %q", absPath, rt.Config.LocalPath)
	}

	if isRemove {
		return e.handleRemoveEvent(ctx, target, rt, relSlash)
	}

	info, err := os.Lstat(absPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || info.IsDir() || !info.Mode().IsRegular() {
		return nil
	}
	if rt.Matcher != nil && !rt.Matcher.Match(relSlash, false) {
		return nil
	}
	if rt.Config.MaxFileSize > 0 && info.Size() > rt.Config.MaxFileSize {
		return nil
	}

	f := localFile{
		absPath: absPath,
		relPath: relSlash,
		size:    info.Size(),
		mtimeNS: info.ModTime().UnixNano(),
	}

	unchanged, err := e.isUnchanged(ctx, target, rt, &f, false)
	if err != nil {
		return err
	}
	if unchanged {
		return nil
	}

	return e.uploadFile(ctx, target, rt, f, 0)
}

// ProcessRetries executes all due retry operations.
func (e *Engine) ProcessRetries(ctx context.Context) error {
	retries, err := e.state.DueRetries(ctx, time.Now().UTC(), 0)
	if err != nil {
		return err
	}

	var errs []error
	for _, r := range retries {
		if err := ctx.Err(); err != nil {
			errs = append(errs, err)
			break
		}
		rt, ok := e.targets[r.Target]
		if !ok || e.IsPaused(r.Target) {
			continue
		}

		switch r.Op {
		case "upload":
			absPath := filepath.Join(rt.Config.LocalPath, filepath.FromSlash(r.RelPath))
			info, statErr := os.Lstat(absPath)
			if os.IsNotExist(statErr) {
				_ = e.state.DeleteRetry(ctx, r.Target, r.RelPath)
				continue
			}
			if statErr != nil {
				errs = append(errs, statErr)
				continue
			}
			if !info.Mode().IsRegular() || (rt.Config.MaxFileSize > 0 && info.Size() > rt.Config.MaxFileSize) {
				_ = e.state.DeleteRetry(ctx, r.Target, r.RelPath)
				continue
			}
			f := localFile{
				absPath: absPath,
				relPath: r.RelPath,
				size:    info.Size(),
				mtimeNS: info.ModTime().UnixNano(),
			}
			if err := e.uploadFile(ctx, r.Target, rt, f, r.Attempts); err != nil {
				errs = append(errs, err)
			}
		case "delete":
			remoteKey := buildRemoteKey(rt.Config.Prefix, r.RelPath)
			if err := e.deleteRemoteFile(ctx, r.Target, rt, r.RelPath, remoteKey, r.Attempts); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

// FlushRetries resets all retry schedules to run immediately and processes them.
func (e *Engine) FlushRetries(ctx context.Context) error {
	if err := e.state.FlushRetries(ctx); err != nil {
		return err
	}
	return e.ProcessRetries(ctx)
}

// Pause pauses a specific target, or all targets globally when target is empty.
func (e *Engine) Pause(target string) {
	e.mu.Lock()
	if target == "" {
		e.globalPaused = true
	} else {
		e.targetPaused[target] = true
		if st, ok := e.statuses[target]; ok {
			st.Paused = true
			st.State = "paused"
			e.statuses[target] = st
		}
	}
	e.mu.Unlock()

	if target == "" {
		e.publish(events.Event{Type: events.EventDaemonState, State: "paused"})
	} else {
		e.publish(events.Event{Type: events.EventTargetState, Target: target, State: "paused"})
	}
}

// Resume resumes a specific target, or global syncing when target is empty.
func (e *Engine) Resume(target string) {
	e.mu.Lock()
	if target == "" {
		e.globalPaused = false
	} else {
		e.targetPaused[target] = false
		if st, ok := e.statuses[target]; ok {
			st.Paused = false
			if st.State == "paused" {
				st.State = "idle"
			}
			e.statuses[target] = st
		}
	}
	e.mu.Unlock()

	if target == "" {
		e.publish(events.Event{Type: events.EventDaemonState, State: "running"})
	} else {
		e.publish(events.Event{Type: events.EventTargetState, Target: target, State: "idle"})
	}
}

// IsPaused reports whether target is paused directly or via global pause.
func (e *Engine) IsPaused(target string) bool {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.globalPaused || e.targetPaused[target]
}

// IsGlobalPaused reports whether global pause is active.
func (e *Engine) IsGlobalPaused() bool {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.globalPaused
}

// TargetStatuses returns a snapshot of all target statuses.
func (e *Engine) TargetStatuses() []TargetStatus {
	e.mu.RLock()
	defer e.mu.RUnlock()

	out := make([]TargetStatus, 0, len(e.targetOrder))
	for _, name := range e.targetOrder {
		st := e.statuses[name]
		if e.globalPaused || e.targetPaused[name] {
			st.Paused = true
			if st.State != "syncing" {
				st.State = "paused"
			}
		}
		out = append(out, st)
	}
	return out
}

// ActiveTransfers returns a snapshot of currently active transfers.
func (e *Engine) ActiveTransfers() []ActiveTransfer {
	e.mu.RLock()
	defer e.mu.RUnlock()

	out := make([]ActiveTransfer, 0, len(e.active))
	for _, tr := range e.active {
		out = append(out, tr)
	}
	return out
}

func (e *Engine) acquireUploadSlot(ctx context.Context, target string) (func(), error) {
	sem, ok := e.uploadSems[target]
	if !ok {
		return func() {}, nil
	}
	select {
	case sem <- struct{}{}:
		return func() { <-sem }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (e *Engine) uploadFile(ctx context.Context, target string, rt *TargetRuntime, f localFile, priorAttempts int) error {
	releaseSlot, err := e.acquireUploadSlot(ctx, target)
	if err != nil {
		return err
	}
	defer releaseSlot()

	unlock, err := e.lockFile(ctx, target, f.relPath)
	if err != nil {
		return err
	}
	defer unlock()

	preInfo, statErr := os.Lstat(f.absPath)
	if statErr != nil {
		if errors.Is(statErr, os.ErrNotExist) {
			_ = e.state.DeleteRetry(ctx, target, f.relPath)
			return nil
		}
		return e.recordUploadFailure(ctx, target, f.relPath, f.size, priorAttempts, statErr)
	}
	if !preInfo.Mode().IsRegular() {
		_ = e.state.DeleteRetry(ctx, target, f.relPath)
		return nil
	}
	if preInfo.Size() != f.size || preInfo.ModTime().UnixNano() != f.mtimeNS {
		f.size = preInfo.Size()
		f.mtimeNS = preInfo.ModTime().UnixNano()
		f.sha256 = ""
	}

	sha := f.sha256
	if sha == "" {
		var err error
		sha, _, err = crypto.HashFileSHA256(f.absPath)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				_ = e.state.DeleteRetry(ctx, target, f.relPath)
				return nil
			}
			return e.recordUploadFailure(ctx, target, f.relPath, f.size, priorAttempts, err)
		}
	}

	// Stability check: if the file disappeared or is still being actively written,
	// skip uploading a partial/corrupt snapshot; subsequent watcher events will sync it once settled.
	postHashInfo, statErr := os.Lstat(f.absPath)
	if statErr != nil {
		if errors.Is(statErr, os.ErrNotExist) {
			_ = e.state.DeleteRetry(ctx, target, f.relPath)
			return nil
		}
		return e.recordUploadFailure(ctx, target, f.relPath, f.size, priorAttempts, statErr)
	}
	if postHashInfo.Size() != f.size || postHashInfo.ModTime().UnixNano() != f.mtimeNS {
		return nil
	}

	remoteKey := buildRemoteKey(rt.Config.Prefix, f.relPath)
	startedAt := time.Now().UTC()
	activeKey := target + "\x00" + f.relPath

	e.mu.Lock()
	e.active[activeKey] = ActiveTransfer{
		Target:     target,
		RelPath:    f.relPath,
		TotalBytes: f.size,
		StartedAt:  startedAt,
	}
	e.mu.Unlock()
	defer func() {
		e.mu.Lock()
		delete(e.active, activeKey)
		e.mu.Unlock()
	}()

	e.publish(events.Event{
		Type:       events.EventTransferStarted,
		Target:     target,
		RelPath:    f.relPath,
		TotalBytes: f.size,
	})

	var (
		progMu   sync.Mutex
		lastEmit time.Time
	)
	onProgress := func(bytesTransferred int64) {
		elapsed := time.Since(startedAt).Seconds()
		var speed int64
		if elapsed > 0 {
			speed = int64(float64(bytesTransferred) / elapsed)
		}

		e.mu.Lock()
		if tr, ok := e.active[activeKey]; ok {
			tr.BytesTransferred = bytesTransferred
			tr.SpeedBps = speed
			e.active[activeKey] = tr
		}
		e.mu.Unlock()

		progMu.Lock()
		shouldEmit := lastEmit.IsZero() || time.Since(lastEmit) >= 100*time.Millisecond
		if shouldEmit {
			lastEmit = time.Now()
		}
		progMu.Unlock()

		if shouldEmit {
			e.publish(events.Event{
				Type:             events.EventTransferProgress,
				Target:           target,
				RelPath:          f.relPath,
				BytesTransferred: bytesTransferred,
				TotalBytes:       f.size,
				SpeedBps:         speed,
			})
		}
	}

	var putErr error
	if rt.Identity != nil {
		pr, pw := io.Pipe()
		encErrCh := make(chan error, 1)
		go func() {
			src, openErr := os.Open(f.absPath)
			if openErr != nil {
				_ = pw.CloseWithError(openErr)
				encErrCh <- openErr
				return
			}
			defer src.Close()
			err := crypto.EncryptStream(pw, src, rt.Identity.Recipient())
			_ = pw.CloseWithError(err)
			encErrCh <- err
		}()

		bwBytes := int64(rt.Config.BandwidthLimitMbps * 1000 * 1000 / 8)
		putErr = rt.Store.PutObject(ctx, s3client.PutInput{
			Key:                       remoteKey,
			Body:                      pr,
			Size:                      -1,
			StorageClass:              rt.Config.StorageClass,
			Encrypted:                 true,
			PlaintextSHA256:           sha,
			OnProgress:                onProgress,
			BandwidthLimitBytesPerSec: bwBytes,
		})
		_ = pr.CloseWithError(putErr)
		if encErr := <-encErrCh; putErr == nil && encErr != nil {
			putErr = encErr
		}
	} else {
		src, openErr := os.Open(f.absPath)
		if openErr != nil {
			if errors.Is(openErr, os.ErrNotExist) {
				_ = e.state.DeleteRetry(ctx, target, f.relPath)
				return nil
			}
			return e.recordUploadFailure(ctx, target, f.relPath, f.size, priorAttempts, openErr)
		}
		bwBytes := int64(rt.Config.BandwidthLimitMbps * 1000 * 1000 / 8)
		putErr = rt.Store.PutObject(ctx, s3client.PutInput{
			Key:                       remoteKey,
			Body:                      src,
			Size:                      f.size,
			StorageClass:              rt.Config.StorageClass,
			Encrypted:                 false,
			PlaintextSHA256:           sha,
			OnProgress:                onProgress,
			BandwidthLimitBytesPerSec: bwBytes,
		})
		_ = src.Close()
	}

	if putErr != nil {
		if errors.Is(putErr, os.ErrNotExist) {
			_ = e.state.DeleteRetry(ctx, target, f.relPath)
			return nil
		}
		return e.recordUploadFailure(ctx, target, f.relPath, f.size, priorAttempts, putErr)
	}

	// Post-upload stability check: if the file changed while uploading, do not record
	// the stale snapshot as synced so the final complete file will be uploaded next.
	if postUploadInfo, err := os.Lstat(f.absPath); err == nil {
		if postUploadInfo.Size() != f.size || postUploadInfo.ModTime().UnixNano() != f.mtimeNS {
			return nil
		}
	}

	if err := e.state.UpsertFile(ctx, state.FileRecord{
		Target:    target,
		RelPath:   f.relPath,
		Size:      f.size,
		MtimeNS:   f.mtimeNS,
		SHA256:    sha,
		RemoteKey: remoteKey,
		Encrypted: rt.Identity != nil,
		SyncedAt:  time.Now().UTC(),
	}); err != nil {
		return err
	}
	_ = e.state.DeleteRetry(ctx, target, f.relPath)
	_ = e.state.RecordActivity(ctx, state.ActivityRecord{
		Target:  target,
		RelPath: f.relPath,
		Op:      "upload",
		Status:  "completed",
		Size:    f.size,
	})
	e.publish(events.Event{
		Type:             events.EventTransferCompleted,
		Target:           target,
		RelPath:          f.relPath,
		BytesTransferred: f.size,
		TotalBytes:       f.size,
	})
	return nil
}

func (e *Engine) recordUploadFailure(ctx context.Context, target, relPath string, size int64, priorAttempts int, err error) error {
	_ = e.state.EnqueueRetry(ctx, target, relPath, "upload", err.Error(), retryBackoff(priorAttempts))
	_ = e.state.RecordActivity(ctx, state.ActivityRecord{
		Target:  target,
		RelPath: relPath,
		Op:      "upload",
		Status:  "failed",
		Size:    size,
		Error:   err.Error(),
	})
	e.publish(events.Event{
		Type:       events.EventTransferFailed,
		Target:     target,
		RelPath:    relPath,
		TotalBytes: size,
		Error:      err.Error(),
	})
	return err
}

func (e *Engine) deleteRemoteFile(ctx context.Context, target string, rt *TargetRuntime, relPath, remoteKey string, priorAttempts int) error {
	unlock, err := e.lockFile(ctx, target, relPath)
	if err != nil {
		return err
	}
	defer unlock()

	if err := rt.Store.DeleteObject(ctx, remoteKey); err != nil {
		_ = e.state.EnqueueRetry(ctx, target, relPath, "delete", err.Error(), retryBackoff(priorAttempts))
		_ = e.state.RecordActivity(ctx, state.ActivityRecord{
			Target:  target,
			RelPath: relPath,
			Op:      "delete",
			Status:  "failed",
			Error:   err.Error(),
		})
		return err
	}
	if err := e.state.DeleteFile(ctx, target, relPath); err != nil {
		return err
	}
	_ = e.state.DeleteRetry(ctx, target, relPath)
	_ = e.state.RecordActivity(ctx, state.ActivityRecord{
		Target:  target,
		RelPath: relPath,
		Op:      "delete",
		Status:  "completed",
	})
	return nil
}

func (e *Engine) lockFile(ctx context.Context, target, relPath string) (func(), error) {
	key := target + "\x00" + relPath
	for {
		e.fileMu.Lock()
		ch, busy := e.inFlight[key]
		if !busy {
			ch = make(chan struct{})
			e.inFlight[key] = ch
			e.fileMu.Unlock()
			return func() {
				e.fileMu.Lock()
				delete(e.inFlight, key)
				close(ch)
				e.fileMu.Unlock()
			}, nil
		}
		e.fileMu.Unlock()

		select {
		case <-ch:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

func (e *Engine) isUnchanged(ctx context.Context, target string, rt *TargetRuntime, f *localFile, dryRun bool) (bool, error) {
	rec, err := e.state.GetFile(ctx, target, f.relPath)
	if err != nil {
		return false, err
	}
	wantEncrypted := rt.Identity != nil
	if rec == nil || rec.Size != f.size || rec.Encrypted != wantEncrypted {
		return false, nil
	}
	if rec.MtimeNS == f.mtimeNS {
		return true, nil
	}
	sha, _, err := crypto.HashFileSHA256(f.absPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return true, nil
		}
		return false, err
	}
	if sha == rec.SHA256 {
		if !dryRun {
			rec.MtimeNS = f.mtimeNS
			if err := e.state.UpsertFile(ctx, *rec); err != nil {
				return false, err
			}
		}
		return true, nil
	}
	f.sha256 = sha
	return false, nil
}

func (e *Engine) handleRemoveEvent(ctx context.Context, target string, rt *TargetRuntime, relSlash string) error {
	recs, err := e.state.ListFilesByTarget(ctx, target)
	if err != nil {
		return err
	}

	prefix := relSlash + "/"
	var matched []state.FileRecord
	for _, rec := range recs {
		if rec.RelPath == relSlash || strings.HasPrefix(rec.RelPath, prefix) {
			matched = append(matched, rec)
		}
	}

	if len(matched) > 0 {
		var errs []error
		for _, rec := range matched {
			if rt.Config.EffectiveDeleteRemote() {
				remoteKey := rec.RemoteKey
				if remoteKey == "" {
					remoteKey = buildRemoteKey(rt.Config.Prefix, rec.RelPath)
				}
				if err := e.deleteRemoteFile(ctx, target, rt, rec.RelPath, remoteKey, 0); err != nil {
					errs = append(errs, err)
				}
			} else {
				if err := e.deleteLocalState(ctx, target, rec.RelPath); err != nil {
					errs = append(errs, err)
				}
			}
		}
		return errors.Join(errs...)
	}

	if rt.Matcher != nil && !rt.Matcher.Match(relSlash, false) {
		return nil
	}
	if rt.Config.EffectiveDeleteRemote() {
		remoteKey := buildRemoteKey(rt.Config.Prefix, relSlash)
		return e.deleteRemoteFile(ctx, target, rt, relSlash, remoteKey, 0)
	}
	return e.deleteLocalState(ctx, target, relSlash)
}

func (e *Engine) deleteLocalState(ctx context.Context, target, relPath string) error {
	unlock, err := e.lockFile(ctx, target, relPath)
	if err != nil {
		return err
	}
	defer unlock()

	if err := e.state.DeleteFile(ctx, target, relPath); err != nil {
		return err
	}
	return e.state.DeleteRetry(ctx, target, relPath)
}

func (e *Engine) setTargetState(name, st, lastErr string) {
	e.mu.Lock()
	cur := e.statuses[name]
	cur.State = st
	cur.LastError = lastErr
	e.statuses[name] = cur
	e.mu.Unlock()

	e.publish(events.Event{
		Type:   events.EventTargetState,
		Target: name,
		State:  st,
		Error:  lastErr,
	})
}

func (e *Engine) finishTargetState(name string, err error) {
	if err != nil {
		e.setTargetState(name, "error", err.Error())
		return
	}
	if e.IsPaused(name) {
		e.setTargetState(name, "paused", "")
		return
	}
	e.setTargetState(name, "idle", "")
}

func (e *Engine) publish(ev events.Event) {
	if e.bus != nil {
		e.bus.Publish(ev)
	}
}

func buildRemoteKey(prefix, relPath string) string {
	p := strings.Trim(prefix, "/")
	r := strings.TrimLeft(filepath.ToSlash(relPath), "/")
	if p == "" {
		return r
	}
	if r == "" {
		return p + "/"
	}
	return p + "/" + r
}

func retryBackoff(attempts int) time.Duration {
	if attempts < 0 {
		attempts = 0
	}
	if attempts > 10 {
		attempts = 10
	}
	d := baseRetryBackoff << attempts
	if d > maxRetryBackoff {
		return maxRetryBackoff
	}
	return d
}

func runBounded[T any](ctx context.Context, concurrency int, items []T, fn func(T) error) error {
	ch := make(chan T, len(items))
	for _, it := range items {
		ch <- it
	}
	close(ch)

	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		errs []error
	)
	workers := min(concurrency, len(items))
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for it := range ch {
				if ctx.Err() != nil {
					return
				}
				if err := fn(it); err != nil {
					mu.Lock()
					errs = append(errs, err)
					mu.Unlock()
				}
			}
		}()
	}
	wg.Wait()
	return errors.Join(errs...)
}
