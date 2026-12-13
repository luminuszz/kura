package watcher

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

type eventRecorder struct {
	mu     sync.Mutex
	events []Event
	ch     chan Event
}

func newEventRecorder() *eventRecorder {
	return &eventRecorder{
		ch: make(chan Event, 64),
	}
}

func (r *eventRecorder) record(ev Event) {
	r.mu.Lock()
	r.events = append(r.events, ev)
	r.mu.Unlock()
	select {
	case r.ch <- ev:
	default:
	}
}

func (r *eventRecorder) waitFor(t *testing.T, timeout time.Duration, pred func(Event) bool) Event {
	t.Helper()
	deadline := time.After(timeout)
	for {
		r.mu.Lock()
		for _, ev := range r.events {
			if pred(ev) {
				r.mu.Unlock()
				return ev
			}
		}
		r.mu.Unlock()

		select {
		case <-r.ch:
		case <-deadline:
			r.mu.Lock()
			got := append([]Event(nil), r.events...)
			r.mu.Unlock()
			t.Fatalf("timed out waiting for matching event; got %+v", got)
			return Event{}
		}
	}
}

func (r *eventRecorder) snapshot() []Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Event(nil), r.events...)
}

func startTestManager(t *testing.T, m *Manager) context.CancelFunc {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		errCh <- m.Start(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-errCh:
			if err != nil {
				t.Errorf("Manager.Start returned unexpected error: %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Errorf("Manager.Start did not exit after cancel")
		}
	})
	return cancel
}

func TestRecursiveWatching(t *testing.T) {
	root := t.TempDir()
	nested := filepath.Join(root, "sub1", "sub2")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}

	rec := newEventRecorder()
	m, err := New(20*time.Millisecond, rec.record)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := m.AddRoot("notes", root); err != nil {
		t.Fatalf("AddRoot: %v", err)
	}
	startTestManager(t, m)

	f1 := filepath.Join(root, "top.txt")
	f2 := filepath.Join(nested, "deep.txt")
	if err := os.WriteFile(f1, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f2, []byte("world"), 0o644); err != nil {
		t.Fatal(err)
	}

	rec.waitFor(t, 2*time.Second, func(ev Event) bool {
		return ev.Target == "notes" && ev.AbsPath == f1 && ev.Op == OpUpsert
	})
	rec.waitFor(t, 2*time.Second, func(ev Event) bool {
		return ev.Target == "notes" && ev.AbsPath == f2 && ev.Op == OpUpsert
	})
}

func TestDebounceCoalescing(t *testing.T) {
	root := t.TempDir()
	rec := newEventRecorder()
	m, err := New(80*time.Millisecond, rec.record)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := m.AddRoot("docs", root); err != nil {
		t.Fatalf("AddRoot: %v", err)
	}
	startTestManager(t, m)

	targetFile := filepath.Join(root, "rapid.txt")
	for i := 0; i < 5; i++ {
		if err := os.WriteFile(targetFile, []byte{byte('a' + i)}, 0o644); err != nil {
			t.Fatal(err)
		}
		time.Sleep(15 * time.Millisecond)
	}

	rec.waitFor(t, 2*time.Second, func(ev Event) bool {
		return ev.Target == "docs" && ev.AbsPath == targetFile && ev.Op == OpUpsert
	})

	// Wait past another debounce window to ensure no duplicate events arrive.
	time.Sleep(150 * time.Millisecond)

	var count int
	for _, ev := range rec.snapshot() {
		if ev.AbsPath == targetFile && ev.Op == OpUpsert {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("expected 1 coalesced OpUpsert event, got %d (%+v)", count, rec.snapshot())
	}
}

func TestNewSubdirectoryCreation(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()

	rec := newEventRecorder()
	m, err := New(20*time.Millisecond, rec.record)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := m.AddRoot("proj", root); err != nil {
		t.Fatalf("AddRoot: %v", err)
	}
	startTestManager(t, m)

	// Case 1: Create a new directory, then create a file inside it.
	newDir := filepath.Join(root, "created_dir")
	if err := os.Mkdir(newDir, 0o755); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)

	insideFile := filepath.Join(newDir, "inside.txt")
	if err := os.WriteFile(insideFile, []byte("inside"), 0o644); err != nil {
		t.Fatal(err)
	}
	rec.waitFor(t, 2*time.Second, func(ev Event) bool {
		return ev.Target == "proj" && ev.AbsPath == insideFile && ev.Op == OpUpsert
	})

	// Case 2: Move a pre-populated directory into the watched root.
	prePop := filepath.Join(outside, "moved_dir")
	if err := os.MkdirAll(filepath.Join(prePop, "nested"), 0o755); err != nil {
		t.Fatal(err)
	}
	preFile := filepath.Join(prePop, "nested", "pre.txt")
	if err := os.WriteFile(preFile, []byte("preexisting"), 0o644); err != nil {
		t.Fatal(err)
	}

	destDir := filepath.Join(root, "moved_dir")
	if err := os.Rename(prePop, destDir); err != nil {
		t.Fatal(err)
	}
	expectedFile := filepath.Join(destDir, "nested", "pre.txt")
	rec.waitFor(t, 2*time.Second, func(ev Event) bool {
		return ev.Target == "proj" && ev.AbsPath == expectedFile && ev.Op == OpUpsert
	})
}

func TestFileRemovalAndRename(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()

	f1 := filepath.Join(root, "delete_me.txt")
	f2 := filepath.Join(root, "rename_me.txt")
	if err := os.WriteFile(f1, []byte("1"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f2, []byte("2"), 0o644); err != nil {
		t.Fatal(err)
	}

	rec := newEventRecorder()
	m, err := New(20*time.Millisecond, rec.record)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := m.AddRoot("files", root); err != nil {
		t.Fatalf("AddRoot: %v", err)
	}
	startTestManager(t, m)

	if err := os.Remove(f1); err != nil {
		t.Fatal(err)
	}
	rec.waitFor(t, 2*time.Second, func(ev Event) bool {
		return ev.Target == "files" && ev.AbsPath == f1 && ev.Op == OpRemove
	})

	if err := os.Rename(f2, filepath.Join(outside, "moved.txt")); err != nil {
		t.Fatal(err)
	}
	rec.waitFor(t, 2*time.Second, func(ev Event) bool {
		return ev.Target == "files" && ev.AbsPath == f2 && ev.Op == OpRemove
	})
}

func TestSymlinksIgnored(t *testing.T) {
	root := t.TempDir()
	externalDir := t.TempDir()
	extFile := filepath.Join(externalDir, "ext.txt")
	if err := os.WriteFile(extFile, []byte("ext"), 0o644); err != nil {
		t.Fatal(err)
	}

	symDir := filepath.Join(root, "symdir")
	if err := os.Symlink(externalDir, symDir); err != nil {
		t.Skipf("symlinks not supported: %v", err)
	}

	rec := newEventRecorder()
	m, err := New(20*time.Millisecond, rec.record)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := m.AddRoot("sym", root); err != nil {
		t.Fatalf("AddRoot: %v", err)
	}
	startTestManager(t, m)

	// Write inside externalDir; should not trigger anything via symdir.
	if err := os.WriteFile(filepath.Join(externalDir, "new.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Create a symlink to a file inside root; should be ignored.
	symFile := filepath.Join(root, "symfile.txt")
	if err := os.Symlink(extFile, symFile); err != nil {
		t.Fatal(err)
	}

	time.Sleep(100 * time.Millisecond)
	if evs := rec.snapshot(); len(evs) != 0 {
		t.Fatalf("expected symlinks to be ignored, got events: %+v", evs)
	}
}

func TestRemoveTargetAndSharedDirs(t *testing.T) {
	parent := t.TempDir()
	shared := filepath.Join(parent, "shared")
	only1 := filepath.Join(parent, "only1")
	if err := os.MkdirAll(shared, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(only1, 0o755); err != nil {
		t.Fatal(err)
	}

	rec := newEventRecorder()
	m, err := New(60*time.Millisecond, rec.record)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := m.AddRoot("t1", shared); err != nil {
		t.Fatal(err)
	}
	if err := m.AddRoot("t1", only1); err != nil {
		t.Fatal(err)
	}
	if err := m.AddRoot("t2", shared); err != nil {
		t.Fatal(err)
	}
	startTestManager(t, m)

	// Schedule a write in only1, then immediately remove t1 before debounce fires.
	pendingFile := filepath.Join(only1, "pending.txt")
	if err := os.WriteFile(pendingFile, []byte("pending"), 0o644); err != nil {
		t.Fatal(err)
	}
	time.Sleep(10 * time.Millisecond)
	if err := m.RemoveTarget("t1"); err != nil {
		t.Fatalf("RemoveTarget: %v", err)
	}

	// Write to shared; only t2 should receive an event.
	sharedFile := filepath.Join(shared, "data.txt")
	if err := os.WriteFile(sharedFile, []byte("shared"), 0o644); err != nil {
		t.Fatal(err)
	}

	rec.waitFor(t, 2*time.Second, func(ev Event) bool {
		return ev.Target == "t2" && ev.AbsPath == sharedFile && ev.Op == OpUpsert
	})
	time.Sleep(120 * time.Millisecond)

	for _, ev := range rec.snapshot() {
		if ev.Target == "t1" {
			t.Fatalf("expected no events for removed target t1, got %+v", ev)
		}
	}
}

func TestCleanShutdown(t *testing.T) {
	root := t.TempDir()
	rec := newEventRecorder()
	m, err := New(150*time.Millisecond, rec.record)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := m.AddRoot("shutdown", root); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- m.Start(ctx)
	}()

	// Trigger a debounced write, then cancel before debounce expires.
	if err := os.WriteFile(filepath.Join(root, "f.txt"), []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)
	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Start returned error on shutdown: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Start did not return promptly on ctx.Done()")
	}

	// Wait past the debounce interval to verify pending timer was cancelled.
	time.Sleep(200 * time.Millisecond)
	if evs := rec.snapshot(); len(evs) != 0 {
		t.Fatalf("expected pending timers to be cancelled on shutdown, got %+v", evs)
	}
}
