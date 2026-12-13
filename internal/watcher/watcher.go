package watcher

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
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
	watcher  *fsnotify.Watcher
	debounce time.Duration
	onEvent  func(Event)

	mu         sync.Mutex
	dirTargets map[string]map[string]struct{}
	targetDirs map[string]map[string]struct{}
	timers     map[timerKey]*time.Timer
	closed     bool
}

// New creates a new Manager with the given debounce duration and event callback.
func New(debounce time.Duration, onEvent func(Event)) (*Manager, error) {
	w, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, err
	}
	return &Manager{
		watcher:    w,
		debounce:   debounce,
		onEvent:    onEvent,
		dirTargets: make(map[string]map[string]struct{}),
		targetDirs: make(map[string]map[string]struct{}),
		timers:     make(map[timerKey]*time.Timer),
	}, nil
}

// AddRoot recursively walks root and adds all non-symlink directories to the
// watcher, associating them with target.
func (m *Manager) AddRoot(target, root string) error {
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

	for k, t := range m.timers {
		if k.target == target {
			t.Stop()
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
		case _, ok := <-m.watcher.Errors:
			if !ok {
				return m.shutdown()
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

	targets, ok := m.dirTargets[dir]
	if !ok {
		return
	}
	for target := range targets {
		if dirs, exists := m.targetDirs[target]; exists {
			delete(dirs, dir)
			if len(dirs) == 0 {
				delete(m.targetDirs, target)
			}
		}
	}
	delete(m.dirTargets, dir)
	_ = m.watcher.Remove(dir)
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
		existing.Stop()
	}

	var entry *time.Timer
	entry = time.AfterFunc(m.debounce, func() {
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

func (m *Manager) shutdown() error {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	m.closed = true
	for k, t := range m.timers {
		t.Stop()
		delete(m.timers, k)
	}
	m.mu.Unlock()
	return m.watcher.Close()
}
