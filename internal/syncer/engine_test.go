package syncer

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"testing"
	"time"

	"filippo.io/age"
	"github.com/daviribeiro/kura/internal/config"
	"github.com/daviribeiro/kura/internal/crypto"
	"github.com/daviribeiro/kura/internal/events"
	"github.com/daviribeiro/kura/internal/filter"
	"github.com/daviribeiro/kura/internal/s3client"
	"github.com/daviribeiro/kura/internal/state"
)

type storedObject struct {
	data []byte
	meta s3client.ObjectMeta
}

type mockStore struct {
	mu          sync.Mutex
	objects     map[string]storedObject
	putErr      error
	deleteErr   error
	getErr      error
	listErr     error
	putHook     func(in s3client.PutInput)
	putCalls    int
	deleteCalls int
}

func newMockStore() *mockStore {
	return &mockStore{
		objects: make(map[string]storedObject),
	}
}

func (m *mockStore) HeadBucket(ctx context.Context) error { return nil }

func (m *mockStore) PutObject(ctx context.Context, in s3client.PutInput) error {
	if m.putHook != nil {
		m.putHook(in)
	}
	m.mu.Lock()
	m.putCalls++
	err := m.putErr
	m.mu.Unlock()
	if err != nil {
		return err
	}

	pr := s3client.NewProgressReader(in.Body, in.OnProgress)
	data, readErr := io.ReadAll(pr)
	if readErr != nil {
		return readErr
	}

	m.mu.Lock()
	m.objects[in.Key] = storedObject{
		data: data,
		meta: s3client.ObjectMeta{
			Key:             in.Key,
			Size:            int64(len(data)),
			Encrypted:       in.Encrypted,
			PlaintextSHA256: in.PlaintextSHA256,
			LastModified:    time.Now().UTC(),
		},
	}
	m.mu.Unlock()
	return nil
}

func (m *mockStore) GetObject(ctx context.Context, key string) (io.ReadCloser, s3client.ObjectMeta, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.getErr != nil {
		return nil, s3client.ObjectMeta{}, m.getErr
	}
	obj, ok := m.objects[key]
	if !ok {
		return nil, s3client.ObjectMeta{}, errors.New("not found")
	}
	cp := append([]byte(nil), obj.data...)
	return io.NopCloser(bytes.NewReader(cp)), obj.meta, nil
}

func (m *mockStore) HeadObject(ctx context.Context, key string) (*s3client.ObjectMeta, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	obj, ok := m.objects[key]
	if !ok {
		return nil, nil
	}
	meta := obj.meta
	return &meta, nil
}

func (m *mockStore) DeleteObject(ctx context.Context, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.deleteCalls++
	if m.deleteErr != nil {
		return m.deleteErr
	}
	delete(m.objects, key)
	return nil
}

func (m *mockStore) ListObjects(ctx context.Context, prefix string) ([]s3client.ObjectMeta, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.listErr != nil {
		return nil, m.listErr
	}
	var out []s3client.ObjectMeta
	for k, v := range m.objects {
		if len(k) >= len(prefix) && k[:len(prefix)] == prefix {
			out = append(out, v.meta)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, nil
}

func (m *mockStore) get(key string) (storedObject, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.objects[key]
	return v, ok
}

func (m *mockStore) setRaw(key string, data []byte, meta s3client.ObjectMeta) {
	m.mu.Lock()
	defer m.mu.Unlock()
	meta.Key = key
	meta.Size = int64(len(data))
	m.objects[key] = storedObject{data: data, meta: meta}
}

func boolPtr(b bool) *bool { return &b }

func setupTestEnv(t *testing.T, deleteRemote bool) (string, *state.SQLiteStore, *events.Bus, *mockStore, config.TargetConfig) {
	t.Helper()
	tmp := t.TempDir()
	localDir := filepath.Join(tmp, "local")
	if err := os.MkdirAll(localDir, 0o755); err != nil {
		t.Fatal(err)
	}
	st, err := state.Open(filepath.Join(tmp, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	bus := events.NewBus()
	store := newMockStore()
	tc := config.TargetConfig{
		Name:           "docs",
		LocalPath:      localDir,
		Bucket:         "test-bucket",
		Prefix:         "docs/",
		MaxConcurrency: 2,
		DeleteRemote:   boolPtr(deleteRemote),
	}
	return localDir, st, bus, store, tc
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestSyncTarget_WalkFilterSizeAndUnchangedSkip(t *testing.T) {
	localDir, st, bus, store, tc := setupTestEnv(t, false)
	tc.MaxFileSize = 100

	matcher, err := filter.New(localDir, filter.Rules{
		ExcludeFiles: []string{"*.tmp", "ignored/**"},
	})
	if err != nil {
		t.Fatal(err)
	}

	writeTestFile(t, filepath.Join(localDir, "a.txt"), "hello world")
	writeTestFile(t, filepath.Join(localDir, "sub", "b.txt"), "sub content")
	writeTestFile(t, filepath.Join(localDir, "skip.tmp"), "ignored ext")
	writeTestFile(t, filepath.Join(localDir, "ignored", "x.txt"), "ignored dir")
	writeTestFile(t, filepath.Join(localDir, "too_big.bin"), string(bytes.Repeat([]byte("x"), 150)))
	if err := os.MkdirAll(filepath.Join(localDir, "empty_dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(localDir, "a.txt"), filepath.Join(localDir, "link.txt")); err != nil {
		t.Fatal(err)
	}

	cfg := &config.Config{Targets: []config.TargetConfig{tc}}
	eng := New(cfg, st, bus, map[string]*TargetRuntime{
		"docs": {Config: tc, Store: store, Matcher: matcher},
	})

	// Dry run should not upload anything or write state.
	if err := eng.SyncTarget(context.Background(), "docs", true); err != nil {
		t.Fatalf("dry run failed: %v", err)
	}
	if store.putCalls != 0 {
		t.Fatalf("expected 0 puts on dry run, got %d", store.putCalls)
	}

	// Real sync.
	if err := eng.SyncTarget(context.Background(), "docs", false); err != nil {
		t.Fatalf("sync failed: %v", err)
	}
	if store.putCalls != 2 {
		t.Fatalf("expected 2 puts, got %d", store.putCalls)
	}
	if obj, ok := store.get("docs/a.txt"); !ok || string(obj.data) != "hello world" {
		t.Fatalf("unexpected docs/a.txt: ok=%v data=%q", ok, string(obj.data))
	}
	if _, ok := store.get("docs/sub/b.txt"); !ok {
		t.Fatalf("expected docs/sub/b.txt to be uploaded")
	}

	// Second sync with no changes -> 0 puts.
	if err := eng.SyncTarget(context.Background(), "docs", false); err != nil {
		t.Fatalf("second sync failed: %v", err)
	}
	if store.putCalls != 2 {
		t.Fatalf("expected unchanged files to be skipped, puts=%d", store.putCalls)
	}

	// Touch mtime without changing content -> SHA-256 matches, should skip upload and update mtime.
	future := time.Now().Add(10 * time.Second)
	if err := os.Chtimes(filepath.Join(localDir, "a.txt"), future, future); err != nil {
		t.Fatal(err)
	}
	if err := eng.SyncTarget(context.Background(), "docs", false); err != nil {
		t.Fatalf("third sync failed: %v", err)
	}
	if store.putCalls != 2 {
		t.Fatalf("expected same-sha256 file to skip upload, puts=%d", store.putCalls)
	}
	rec, err := st.GetFile(context.Background(), "docs", "a.txt")
	if err != nil || rec == nil {
		t.Fatalf("GetFile failed: %v", err)
	}
	if rec.MtimeNS != future.UnixNano() {
		t.Fatalf("expected mtime updated to %d, got %d", future.UnixNano(), rec.MtimeNS)
	}
}

func TestSyncTarget_EncryptedUploadAndEvents(t *testing.T) {
	localDir, st, bus, store, tc := setupTestEnv(t, false)
	id, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}

	writeTestFile(t, filepath.Join(localDir, "secret.txt"), "top secret data")
	expectedSHA, _, err := crypto.HashFileSHA256(filepath.Join(localDir, "secret.txt"))
	if err != nil {
		t.Fatal(err)
	}

	ch, unsub := bus.Subscribe()
	defer unsub()

	var capturedIn s3client.PutInput
	store.putHook = func(in s3client.PutInput) {
		capturedIn = in
	}

	cfg := &config.Config{Targets: []config.TargetConfig{tc}}
	eng := New(cfg, st, bus, map[string]*TargetRuntime{
		"docs": {Config: tc, Store: store, Identity: id},
	})

	if err := eng.SyncTarget(context.Background(), "docs", false); err != nil {
		t.Fatalf("sync failed: %v", err)
	}

	if capturedIn.Size != -1 || !capturedIn.Encrypted || capturedIn.PlaintextSHA256 != expectedSHA {
		t.Fatalf("unexpected PutInput: %+v", capturedIn)
	}

	obj, ok := store.get("docs/secret.txt")
	if !ok {
		t.Fatal("missing encrypted object")
	}
	var plain bytes.Buffer
	if err := crypto.DecryptStream(&plain, bytes.NewReader(obj.data), id); err != nil {
		t.Fatalf("decrypt failed: %v", err)
	}
	if plain.String() != "top secret data" {
		t.Fatalf("unexpected decrypted plaintext: %q", plain.String())
	}

	// Verify events emitted.
	var types []events.EventType
	for len(ch) > 0 {
		ev := <-ch
		types = append(types, ev.Type)
	}
	hasType := func(want events.EventType) bool {
		for _, got := range types {
			if got == want {
				return true
			}
		}
		return false
	}
	for _, want := range []events.EventType{
		events.EventTargetState,
		events.EventTransferStarted,
		events.EventTransferProgress,
		events.EventTransferCompleted,
	} {
		if !hasType(want) {
			t.Fatalf("expected event %s in %v", want, types)
		}
	}
}

func TestSyncTarget_DeleteRemoteReconciliation(t *testing.T) {
	localDir, st, bus, store, tc := setupTestEnv(t, true)
	writeTestFile(t, filepath.Join(localDir, "keep.txt"), "keep")
	writeTestFile(t, filepath.Join(localDir, "gone.txt"), "gone")

	cfg := &config.Config{Targets: []config.TargetConfig{tc}}
	eng := New(cfg, st, bus, map[string]*TargetRuntime{
		"docs": {Config: tc, Store: store},
	})

	if err := eng.SyncTarget(context.Background(), "docs", false); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(localDir, "gone.txt")); err != nil {
		t.Fatal(err)
	}
	if err := eng.SyncTarget(context.Background(), "docs", false); err != nil {
		t.Fatal(err)
	}

	if _, ok := store.get("docs/gone.txt"); ok {
		t.Fatal("expected docs/gone.txt to be deleted from remote")
	}
	if rec, err := st.GetFile(context.Background(), "docs", "gone.txt"); err != nil || rec != nil {
		t.Fatalf("expected gone.txt removed from state, got rec=%v err=%v", rec, err)
	}
	if _, ok := store.get("docs/keep.txt"); !ok {
		t.Fatal("expected docs/keep.txt to remain")
	}
}

func TestHandleFileEvent_AndPause(t *testing.T) {
	localDir, st, bus, store, tc := setupTestEnv(t, false)
	cfg := &config.Config{Targets: []config.TargetConfig{tc}}
	eng := New(cfg, st, bus, map[string]*TargetRuntime{
		"docs": {Config: tc, Store: store},
	})

	fPath := filepath.Join(localDir, "note.txt")
	writeTestFile(t, fPath, "v1")

	// Paused target should ignore events.
	eng.Pause("docs")
	if !eng.IsPaused("docs") {
		t.Fatal("expected docs to be paused")
	}
	if err := eng.HandleFileEvent(context.Background(), "docs", fPath, false); err != nil {
		t.Fatal(err)
	}
	if store.putCalls != 0 {
		t.Fatalf("expected 0 puts while paused, got %d", store.putCalls)
	}

	// Resume and handle create/modify.
	eng.Resume("docs")
	if err := eng.HandleFileEvent(context.Background(), "docs", fPath, false); err != nil {
		t.Fatal(err)
	}
	if _, ok := store.get("docs/note.txt"); !ok {
		t.Fatal("expected note.txt uploaded after resume")
	}

	// Remove with DeleteRemote=false should keep remote, remove local state.
	_ = os.Remove(fPath)
	if err := eng.HandleFileEvent(context.Background(), "docs", fPath, true); err != nil {
		t.Fatal(err)
	}
	if _, ok := store.get("docs/note.txt"); !ok {
		t.Fatal("expected remote object kept when DeleteRemote=false")
	}
	if rec, _ := st.GetFile(context.Background(), "docs", "note.txt"); rec != nil {
		t.Fatal("expected local state deleted")
	}
}

func TestRetries_ProcessAndFlush(t *testing.T) {
	localDir, st, bus, store, tc := setupTestEnv(t, true)
	writeTestFile(t, filepath.Join(localDir, "retry.txt"), "retry me")

	store.putErr = errors.New("temporary s3 outage")
	cfg := &config.Config{Targets: []config.TargetConfig{tc}}
	eng := New(cfg, st, bus, map[string]*TargetRuntime{
		"docs": {Config: tc, Store: store},
	})

	err := eng.SyncTarget(context.Background(), "docs", false)
	if err == nil {
		t.Fatal("expected sync error on put failure")
	}

	retries, err := st.ListRetries(context.Background())
	if err != nil || len(retries) != 1 {
		t.Fatalf("expected 1 retry queued, got %d (err=%v)", len(retries), err)
	}
	if retries[0].Attempts != 1 {
		t.Fatalf("expected 1 attempt, got %d", retries[0].Attempts)
	}

	// Clear error and flush retries.
	store.mu.Lock()
	store.putErr = nil
	store.mu.Unlock()

	if err := eng.FlushRetries(context.Background()); err != nil {
		t.Fatalf("FlushRetries failed: %v", err)
	}

	retries, err = st.ListRetries(context.Background())
	if err != nil || len(retries) != 0 {
		t.Fatalf("expected retries cleared after FlushRetries, got %d (err=%v)", len(retries), err)
	}
	if _, ok := store.get("docs/retry.txt"); !ok {
		t.Fatal("expected retry.txt uploaded after FlushRetries")
	}
}

func TestPauseGlobal_AndTargetStatuses_AndActiveTransfers(t *testing.T) {
	localDir, st, bus, store, tc := setupTestEnv(t, false)
	writeTestFile(t, filepath.Join(localDir, "big.txt"), "streaming bytes")

	startedCh := make(chan struct{})
	releaseCh := make(chan struct{})
	store.putHook = func(in s3client.PutInput) {
		close(startedCh)
		<-releaseCh
	}

	cfg := &config.Config{Targets: []config.TargetConfig{tc}}
	eng := New(cfg, st, bus, map[string]*TargetRuntime{
		"docs": {Config: tc, Store: store},
	})

	done := make(chan error, 1)
	go func() {
		done <- eng.SyncAll(context.Background(), false)
	}()

	<-startedCh
	active := eng.ActiveTransfers()
	if len(active) != 1 || active[0].RelPath != "big.txt" {
		t.Fatalf("expected active transfer for big.txt, got %+v", active)
	}
	statuses := eng.TargetStatuses()
	if len(statuses) != 1 || statuses[0].State != "syncing" {
		t.Fatalf("expected syncing status, got %+v", statuses)
	}

	close(releaseCh)
	if err := <-done; err != nil {
		t.Fatalf("SyncAll failed: %v", err)
	}

	eng.Pause("")
	if !eng.IsGlobalPaused() || !eng.IsPaused("docs") {
		t.Fatal("expected global pause to pause all targets")
	}
	eng.Resume("")
	if eng.IsGlobalPaused() || eng.IsPaused("docs") {
		t.Fatal("expected global resume to unpause")
	}
}

func TestRestore(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	outDir := filepath.Join(tmp, "out")
	store := newMockStore()

	id, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}

	// 1. Plaintext object
	plainData := []byte("plain hello")
	plainPath := filepath.Join(tmp, "src_plain.txt")
	writeTestFile(t, plainPath, string(plainData))
	plainSHA, _, _ := crypto.HashFileSHA256(plainPath)
	store.setRaw("docs/plain.txt", plainData, s3client.ObjectMeta{
		Encrypted:       false,
		PlaintextSHA256: plainSHA,
	})

	// 2. Encrypted object
	encPlain := []byte("encrypted hello")
	encSrc := filepath.Join(tmp, "src_enc.txt")
	writeTestFile(t, encSrc, string(encPlain))
	encSHA, _, _ := crypto.HashFileSHA256(encSrc)
	var encBuf bytes.Buffer
	if err := crypto.EncryptStream(&encBuf, bytes.NewReader(encPlain), id.Recipient()); err != nil {
		t.Fatal(err)
	}
	store.setRaw("docs/sub/enc.txt", encBuf.Bytes(), s3client.ObjectMeta{
		Encrypted:       true,
		PlaintextSHA256: encSHA,
	})

	// 3. Traversal key that must be rejected
	store.setRaw("docs/../evil.txt", []byte("nope"), s3client.ObjectMeta{})

	tc := config.TargetConfig{
		Name:      "docs",
		LocalPath: outDir,
		Bucket:    "b",
		Prefix:    "docs/",
	}

	// DryRun first
	res, err := Restore(ctx, RestoreOptions{
		Target:   tc,
		Store:    store,
		Identity: id,
		DryRun:   true,
	})
	if err != nil {
		t.Fatalf("dry run restore failed: %v", err)
	}
	if res.Downloaded != 2 || res.Errors != 1 {
		t.Fatalf("unexpected dry run result: %+v", res)
	}

	// Real restore
	res, err = Restore(ctx, RestoreOptions{
		Target:   tc,
		Store:    store,
		Identity: id,
	})
	if err != nil {
		t.Fatalf("restore failed: %v", err)
	}
	if res.Downloaded != 2 || res.Errors != 1 {
		t.Fatalf("unexpected restore result: %+v", res)
	}

	gotEnc, err := os.ReadFile(filepath.Join(outDir, "sub", "enc.txt"))
	if err != nil || string(gotEnc) != "encrypted hello" {
		t.Fatalf("unexpected decrypted file: %q err=%v", string(gotEnc), err)
	}

	// Re-run restore: both identical -> SkippedIdentical=2
	res, err = Restore(ctx, RestoreOptions{
		Target:   tc,
		Store:    store,
		Identity: id,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.SkippedIdentical != 2 {
		t.Fatalf("expected 2 identical skipped, got %+v", res)
	}

	// Modify local plain.txt -> conflict without Force, overwrite with Force
	writeTestFile(t, filepath.Join(outDir, "plain.txt"), "modified locally")
	res, err = Restore(ctx, RestoreOptions{
		Target:   tc,
		Store:    store,
		Identity: id,
		Force:    false,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.SkippedConflict != 1 || res.SkippedIdentical != 1 {
		t.Fatalf("expected 1 conflict + 1 identical, got %+v", res)
	}

	res, err = Restore(ctx, RestoreOptions{
		Target:   tc,
		Store:    store,
		Identity: id,
		Force:    true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Downloaded != 1 || res.SkippedIdentical != 1 {
		t.Fatalf("expected 1 downloaded + 1 identical with Force, got %+v", res)
	}
	gotPlain, _ := os.ReadFile(filepath.Join(outDir, "plain.txt"))
	if string(gotPlain) != "plain hello" {
		t.Fatalf("expected overwritten plain.txt, got %q", string(gotPlain))
	}
}
