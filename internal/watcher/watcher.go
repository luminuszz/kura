package watcher

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"
)

// Op represents the type of filesystem change observed by the watcher.
type Op string

const (
	OpUpsert Op = "upsert"
	OpRemove Op = "remove"
)

// Event represents a debounced filesystem event scoped to a target.
type Event struct {
	Target  string
	AbsPath string
	Op      Op
}

type timerKey struct {
	target  string
	absPath string
}

// Manager watches directory trees via fsnotify, resolves owning targets,
// and emits debounced Events.
type Manager struct {
	watcher         *fsnotify.Watcher
	defaultDebounce time.Duration
	onEvent         func(Event)

	mu              sync.Mutex
	onError         func(error)
	dirTargets      map[string]map[string]struct{}
	targetDirs      map[string]map[string]struct{}
	targetDebounces map[string]time.Duration
	timers          map[timerKey]*time.Timer
	closed          bool

	wg        sync.WaitGroup
	closeOnce sync.Once
	closeErr  error
}

// New creates a new Manager with the given default debounce duration and event callback.
func New(defaultDebounce time.Duration, onEvent func(Event)) (*Manager, error) {
	w, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, err
	}
	return &Manager{
		watcher:         w,
		defaultDebounce: defaultDebounce,
		onEvent:         onEvent,
		dirTargets:      make(map[string]map[string]struct{}),
		targetDirs:      make(map[string]map[string]struct{}),
		targetDebounces: make(map[string]time.Duration),
		timers:          make(map[timerKey]*time.Timer),
	}, nil
}

// SetErrorHandler registers an optional callback invoked when the underlying
// watcher emits an error.
func (m *Manager) SetErrorHandler(fn func(error)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.onError = fn
}

// AddRoot recursively walks root and adds all non-symlink directories to the
// watcher, associating them with target and configuring the target's debounce
// duration (falling back to the manager's default debounce if debounce <= 0).
func (m *Manager) AddRoot(target, root string, debounce time.Duration) error {
	if debounce <= 0 {
		debounce = m.defaultDebounce
	}

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	m.targetDebounces[target] = debounce
	m.mu.Unlock()

	absRoot, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	absRoot = filepath.Clean(absRoot)

	return filepath.WalkDir(absRoot, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		if d.IsDir() {
			return m.addDir(target, path)
		}
		return nil
	})
}

// RemoveTarget stops watching directories owned exclusively by target and
// cancels any pending debounce timers for target.
func (m *Manager) RemoveTarget(target string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if dirs, ok := m.targetDirs[target]; ok {
		for dir := range dirs {
			if targets, exists := m.dirTargets[dir]; exists {
				delete(targets, target)
				if len(targets) == 0 {
					delete(m.dirTargets, dir)
					_ = m.watcher.Remove(dir)
				}
			}
		}
		delete(m.targetDirs, target)
	}
	delete(m.targetDebounces, target)

	for k, t := range m.timers {
		if k.target == target {
			if t.Stop() {
				m.wg.Done()
			}
			delete(m.timers, k)
		}
	}
	return nil
}

// Start runs the watcher event loop until ctx is cancelled or the underlying
// watcher closes, then cleanly shuts down the watcher and pending timers.
func (m *Manager) Start(ctx context.Context) error {
	for {
		select {
		case <-ctx.Done():
			return m.shutdown()
		case ev, ok := <-m.watcher.Events:
			if !ok {
				return m.shutdown()
			}
			m.handleEvent(ev)
		case err, ok := <-m.watcher.Errors:
			if !ok {
				return m.shutdown()
			}
			m.mu.Lock()
			onErr := m.onError
			m.mu.Unlock()
			if onErr != nil && err != nil {
				onErr(err)
			}
		}
	}
}

func (m *Manager) addDir(target, dir string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.closed {
		return nil
	}

	targets, exists := m.dirTargets[dir]
	if !exists || len(targets) == 0 {
		if err := m.watcher.Add(dir); err != nil {
			return err
		}
		targets = make(map[string]struct{})
		m.dirTargets[dir] = targets
	}
	targets[target] = struct{}{}

	dirs, ok := m.targetDirs[target]
	if !ok {
		dirs = make(map[string]struct{})
		m.targetDirs[target] = dirs
	}
	dirs[dir] = struct{}{}
	return nil
}

func (m *Manager) removeWatchedDir(dir string) {
	m.mu.Lock()
	defer m.mu.Unlock()

	prefix := dir + string(filepath.Separator)
	var toRemove []string
	for d := range m.dirTargets {
		if d == dir || strings.HasPrefix(d, prefix) {
			toRemove = append(toRemove, d)
		}
	}

	for _, d := range toRemove {
		targets := m.dirTargets[d]
		for target := range targets {
			if dirs, exists := m.targetDirs[target]; exists {
				delete(dirs, d)
				if len(dirs) == 0 {
					delete(m.targetDirs, target)
				}
			}
		}
		delete(m.dirTargets, d)
		_ = m.watcher.Remove(d)
	}
}

func (m *Manager) resolveTargets(absPath string) []string {
	m.mu.Lock()
	defer m.mu.Unlock()

	seen := make(map[string]struct{})
	for _, dir := range []string{filepath.Dir(absPath), absPath} {
		for target := range m.dirTargets[dir] {
			seen[target] = struct{}{}
		}
	}
	if len(seen) == 0 {
		return nil
	}
	out := make([]string, 0, len(seen))
	for target := range seen {
		out = append(out, target)
	}
	return out
}

func (m *Manager) handleEvent(ev fsnotify.Event) {
	absPath := filepath.Clean(ev.Name)
	targets := m.resolveTargets(absPath)
	if len(targets) == 0 {
		return
	}

	if ev.Has(fsnotify.Remove) || ev.Has(fsnotify.Rename) {
		m.removeWatchedDir(absPath)
		for _, target := range targets {
			m.schedule(target, absPath, OpRemove)
		}
		return
	}

	if !ev.Has(fsnotify.Create) && !ev.Has(fsnotify.Write) {
		return
	}

	info, err := os.Lstat(absPath)
	if err != nil || info.Mode()&os.ModeSymlink != 0 {
		return
	}

	if info.IsDir() {
		if ev.Has(fsnotify.Create) {
			m.handleNewDir(targets, absPath)
		}
		return
	}

	for _, target := range targets {
		m.schedule(target, absPath, OpUpsert)
	}
}

func (m *Manager) handleNewDir(targets []string, dir string) {
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		if d.IsDir() {
			for _, target := range targets {
				_ = m.addDir(target, path)
			}
			return nil
		}
		for _, target := range targets {
			m.schedule(target, path, OpUpsert)
		}
		return nil
	})
}

func (m *Manager) schedule(target, absPath string, op Op) {
	key := timerKey{target: target, absPath: absPath}

	m.mu.Lock()
	defer m.mu.Unlock()

	if m.closed {
		return
	}
	if existing, ok := m.timers[key]; ok {
		if existing.Stop() {
			m.wg.Done()
		}
	}

	debounce := m.defaultDebounce
	if d, ok := m.targetDebounces[target]; ok {
		debounce = d
	}

	m.wg.Add(1)
	var entry *time.Timer
	entry = time.AfterFunc(debounce, func() {
		defer m.wg.Done()

		m.mu.Lock()
		if m.closed || m.timers[key] != entry {
			m.mu.Unlock()
			return
		}
		delete(m.timers, key)
		cb := m.onEvent
		m.mu.Unlock()

		if cb != nil {
			cb(Event{Target: target, AbsPath: absPath, Op: op})
		}
	})
	m.timers[key] = entry
}

// Close stops the watcher, cancels all pending debounce timers, and waits for
// any in-flight event callbacks to finish. Close is safe to call multiple times
// and without calling Start.
func (m *Manager) Close() error {
	m.closeOnce.Do(func() {
		m.mu.Lock()
		m.closed = true
		for k, t := range m.timers {
			if t.Stop() {
				m.wg.Done()
			}
			delete(m.timers, k)
		}
		m.mu.Unlock()

		m.closeErr = m.watcher.Close()
		m.wg.Wait()
	})
	return m.closeErr
}

func (m *Manager) shutdown() error {
	return m.Close()
}
