package syncer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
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

func (m *mockStore) ListMultipartUploads(ctx context.Context, prefix string) ([]s3client.MultipartUpload, error) {
	return nil, nil
}

func (m *mockStore) AbortMultipartUpload(ctx context.Context, key, uploadID string) error {
	return nil
}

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

func TestSyncTarget_TogglingEncryptionTriggersReupload(t *testing.T) {
	localDir, st, bus, store, tc := setupTestEnv(t, false)
	writeTestFile(t, filepath.Join(localDir, "doc.txt"), "same content")

	id, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}

	rt := &TargetRuntime{Config: tc, Store: store, Identity: nil}
	cfg := &config.Config{Targets: []config.TargetConfig{tc}}
	eng := New(cfg, st, bus, map[string]*TargetRuntime{"docs": rt})

	// Initial plaintext upload.
	if err := eng.SyncTarget(context.Background(), "docs", false); err != nil {
		t.Fatal(err)
	}
	if store.putCalls != 1 {
		t.Fatalf("expected 1 put, got %d", store.putCalls)
	}
	if obj, ok := store.get("docs/doc.txt"); !ok || obj.meta.Encrypted {
		t.Fatalf("expected unencrypted object, got ok=%v encrypted=%v", ok, obj.meta.Encrypted)
	}

	// Enable encryption without touching local file -> must re-upload encrypted.
	rt.Identity = id
	if err := eng.SyncTarget(context.Background(), "docs", false); err != nil {
		t.Fatal(err)
	}
	if store.putCalls != 2 {
		t.Fatalf("expected re-upload when encryption enabled, got puts=%d", store.putCalls)
	}
	obj, ok := store.get("docs/doc.txt")
	if !ok || !obj.meta.Encrypted {
		t.Fatalf("expected encrypted object, got ok=%v encrypted=%v", ok, obj.meta.Encrypted)
	}
	var plain bytes.Buffer
	if err := crypto.DecryptStream(&plain, bytes.NewReader(obj.data), id); err != nil || plain.String() != "same content" {
		t.Fatalf("decrypt failed: err=%v plain=%q", err, plain.String())
	}

	// Disable encryption -> must re-upload plaintext via HandleFileEvent as well.
	rt.Identity = nil
	if err := eng.HandleFileEvent(context.Background(), "docs", filepath.Join(localDir, "doc.txt"), false); err != nil {
		t.Fatal(err)
	}
	if store.putCalls != 3 {
		t.Fatalf("expected re-upload when encryption disabled, got puts=%d", store.putCalls)
	}
	if obj, ok := store.get("docs/doc.txt"); !ok || obj.meta.Encrypted || string(obj.data) != "same content" {
		t.Fatalf("expected plaintext object, got ok=%v encrypted=%v data=%q", ok, obj.meta.Encrypted, string(obj.data))
	}
}

func TestHandleFileEvent_DirectoryRemovalCleansUpTrackedChildren(t *testing.T) {
	localDir, st, bus, store, tc := setupTestEnv(t, true)
	matcher, err := filter.New(localDir, filter.Rules{
		IncludeFiles: []string{"**/*.txt"},
	})
	if err != nil {
		t.Fatal(err)
	}

	writeTestFile(t, filepath.Join(localDir, "folder", "a.txt"), "aaa")
	writeTestFile(t, filepath.Join(localDir, "folder", "sub", "b.txt"), "bbb")
	writeTestFile(t, filepath.Join(localDir, "folder_other", "keep.txt"), "keep")

	cfg := &config.Config{Targets: []config.TargetConfig{tc}}
	eng := New(cfg, st, bus, map[string]*TargetRuntime{
		"docs": {Config: tc, Store: store, Matcher: matcher},
	})

	if err := eng.SyncTarget(context.Background(), "docs", false); err != nil {
		t.Fatal(err)
	}
	if _, ok := store.get("docs/folder/a.txt"); !ok {
		t.Fatal("expected docs/folder/a.txt uploaded")
	}

	// Simulate directory removal (e.g. mv folder /tmp/elsewhere).
	// Note that Matcher.Match("folder", false) would return false because IncludeFiles is ["*.txt"].
	if err := os.RemoveAll(filepath.Join(localDir, "folder")); err != nil {
		t.Fatal(err)
	}
	if err := eng.HandleFileEvent(context.Background(), "docs", filepath.Join(localDir, "folder"), true); err != nil {
		t.Fatal(err)
	}

	if _, ok := store.get("docs/folder/a.txt"); ok {
		t.Fatal("expected docs/folder/a.txt deleted from remote")
	}
	if _, ok := store.get("docs/folder/sub/b.txt"); ok {
		t.Fatal("expected docs/folder/sub/b.txt deleted from remote")
	}
	if rec, _ := st.GetFile(context.Background(), "docs", "folder/a.txt"); rec != nil {
		t.Fatal("expected folder/a.txt removed from state")
	}
	if rec, _ := st.GetFile(context.Background(), "docs", "folder/sub/b.txt"); rec != nil {
		t.Fatal("expected folder/sub/b.txt removed from state")
	}
	// Sibling prefix "folder_other/" must NOT be touched.
	if _, ok := store.get("docs/folder_other/keep.txt"); !ok {
		t.Fatal("expected docs/folder_other/keep.txt to remain")
	}
}

func TestRestore_DoubleDotFilename_DirectoryMarkers_AndErrorMessages(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	outDir := filepath.Join(tmp, "out")
	store := newMockStore()

	// Valid filename containing ".."
	store.setRaw("docs/report..v2.pdf", []byte("pdf-bytes"), s3client.ObjectMeta{})
	// S3 directory marker keys should be skipped silently
	store.setRaw("docs/", []byte{}, s3client.ObjectMeta{})
	store.setRaw("docs/sub/", []byte{}, s3client.ObjectMeta{})
	// Traversal key should fail and record an error message
	store.setRaw("docs/../evil.txt", []byte("nope"), s3client.ObjectMeta{})
	// Encrypted object without identity should fail and record an error message
	store.setRaw("docs/locked.txt", []byte("ciphertext"), s3client.ObjectMeta{Encrypted: true})

	tc := config.TargetConfig{
		Name:      "docs",
		LocalPath: outDir,
		Bucket:    "b",
		Prefix:    "docs/",
	}

	res, err := Restore(ctx, RestoreOptions{
		Target: tc,
		Store:  store,
	})
	if err != nil {
		t.Fatalf("Restore failed: %v", err)
	}
	if res.Downloaded != 1 {
		t.Fatalf("expected 1 downloaded (report..v2.pdf), got %+v", res)
	}
	if res.Errors != 2 {
		t.Fatalf("expected 2 errors (traversal + missing identity), got %+v", res)
	}
	if len(res.ErrorMessages) != 2 {
		t.Fatalf("expected 2 ErrorMessages, got %v", res.ErrorMessages)
	}

	got, err := os.ReadFile(filepath.Join(outDir, "report..v2.pdf"))
	if err != nil || string(got) != "pdf-bytes" {
		t.Fatalf("unexpected report..v2.pdf: %q err=%v", string(got), err)
	}
}

func TestPerFileSerialization_AndActivityStatus(t *testing.T) {
	localDir, st, bus, store, tc := setupTestEnv(t, false)
	fPath := filepath.Join(localDir, "race.txt")
	writeTestFile(t, fPath, "v1")

	var inPut sync.Mutex
	concurrent := 0
	maxConcurrent := 0
	store.putHook = func(in s3client.PutInput) {
		inPut.Lock()
		concurrent++
		if concurrent > maxConcurrent {
			maxConcurrent = concurrent
		}
		inPut.Unlock()
		time.Sleep(20 * time.Millisecond)
		inPut.Lock()
		concurrent--
		inPut.Unlock()
	}

	cfg := &config.Config{Targets: []config.TargetConfig{tc}}
	eng := New(cfg, st, bus, map[string]*TargetRuntime{
		"docs": {Config: tc, Store: store},
	})

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_ = eng.SyncTarget(context.Background(), "docs", false)
	}()
	go func() {
		defer wg.Done()
		_ = eng.HandleFileEvent(context.Background(), "docs", fPath, false)
	}()
	wg.Wait()

	if maxConcurrent != 1 {
		t.Fatalf("expected per-file serialization (maxConcurrent=1), got %d", maxConcurrent)
	}
	if active := eng.ActiveTransfers(); len(active) != 0 {
		t.Fatalf("expected no active transfers remaining, got %+v", active)
	}

	acts, err := st.RecentActivity(context.Background(), 10)
	if err != nil || len(acts) == 0 {
		t.Fatalf("expected activity records, got %v err=%v", acts, err)
	}
	if acts[0].Status != "completed" {
		t.Fatalf("expected activity status 'completed', got %q", acts[0].Status)
	}
}

func TestUploadFile_VanishingFileDoesNotEnqueueRetry(t *testing.T) {
	dir := t.TempDir()
	st, err := state.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	defer st.Close()

	store := newMockStore()
	tc := config.TargetConfig{
		Name:           "docs",
		LocalPath:      dir,
		Bucket:         "b",
		MaxConcurrency: 2,
	}
	eng := New(&config.Config{Targets: []config.TargetConfig{tc}}, st, events.NewBus(), map[string]*TargetRuntime{
		"docs": {Config: tc, Store: store},
	})

	// Pre-seed a stale retry row and call uploadFile on a missing file (simulating a vanished .part fragment).
	missingPath := filepath.Join(dir, "video.mp4.part-Frag1")
	_ = st.EnqueueRetry(context.Background(), "docs", "video.mp4.part-Frag1", "upload", "old", time.Second)

	err = eng.uploadFile(context.Background(), "docs", eng.targets["docs"], localFile{
		absPath: missingPath,
		relPath: "video.mp4.part-Frag1",
		size:    100,
	}, 0)
	if err != nil {
		t.Fatalf("expected nil error for vanished file, got %v", err)
	}
	retries, err := st.ListRetries(context.Background())
	if err != nil {
		t.Fatalf("ListRetries: %v", err)
	}
	if len(retries) != 0 {
		t.Fatalf("expected stale retry to be deleted, got %+v", retries)
	}
}

func TestHandleFileEvent_RespectsMaxConcurrencySemaphore(t *testing.T) {
	dir := t.TempDir()
	st, err := state.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	defer st.Close()

	var paths []string
	for i := 0; i < 6; i++ {
		p := filepath.Join(dir, fmt.Sprintf("f%d.txt", i))
		if err := os.WriteFile(p, []byte("hello"), 0o644); err != nil {
			t.Fatalf("write: %v", err)
		}
		paths = append(paths, p)
	}

	store := newMockStore()
	var mu sync.Mutex
	cur, maxCur := 0, 0
	store.putHook = func(in s3client.PutInput) {
		mu.Lock()
		cur++
		if cur > maxCur {
			maxCur = cur
		}
		mu.Unlock()
		time.Sleep(25 * time.Millisecond)
		mu.Lock()
		cur--
		mu.Unlock()
	}

	tc := config.TargetConfig{
		Name:           "docs",
		LocalPath:      dir,
		Bucket:         "b",
		MaxConcurrency: 2,
	}
	eng := New(&config.Config{Targets: []config.TargetConfig{tc}}, st, events.NewBus(), map[string]*TargetRuntime{
		"docs": {Config: tc, Store: store},
	})

	var wg sync.WaitGroup
	for _, p := range paths {
		p := p
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := eng.HandleFileEvent(context.Background(), "docs", p, false); err != nil {
				t.Errorf("HandleFileEvent(%s): %v", p, err)
			}
		}()
	}
	wg.Wait()

	if maxCur > 2 {
		t.Fatalf("expected max concurrent HandleFileEvent uploads <= 2, got %d", maxCur)
	}
}

func TestUploadFile_ModifiedMidUploadDoesNotRecordStaleState(t *testing.T) {
	dir := t.TempDir()
	fPath := filepath.Join(dir, "video.mp4")
	if err := os.WriteFile(fPath, []byte("chunk1"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	st, err := state.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	defer st.Close()

	store := newMockStore()
	store.putHook = func(in s3client.PutInput) {
		// Simulate downloader appending more bytes while upload is in progress.
		_ = os.WriteFile(fPath, []byte("chunk1+chunk2-complete"), 0o644)
	}

	tc := config.TargetConfig{
		Name:           "docs",
		LocalPath:      dir,
		Bucket:         "b",
		MaxConcurrency: 2,
	}
	eng := New(&config.Config{Targets: []config.TargetConfig{tc}}, st, events.NewBus(), map[string]*TargetRuntime{
		"docs": {Config: tc, Store: store},
	})

	if err := eng.HandleFileEvent(context.Background(), "docs", fPath, false); err != nil {
		t.Fatalf("HandleFileEvent: %v", err)
	}
	rec, err := st.GetFile(context.Background(), "docs", "video.mp4")
	if err != nil {
		t.Fatalf("GetFile: %v", err)
	}
	if rec != nil {
		t.Fatalf("expected stale mid-write upload NOT to be recorded in state.db, got %+v", rec)
	}
}
