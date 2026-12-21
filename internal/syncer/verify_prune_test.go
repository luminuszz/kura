package syncer

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/daviribeiro/kura/internal/filter"
	"github.com/daviribeiro/kura/internal/s3client"
	"github.com/daviribeiro/kura/internal/state"
)

func TestVerify(t *testing.T) {
	ctx := context.Background()
	localDir, st, _, store, tc := setupTestEnv(t, false)

	// 1. Synced OK: local + state + remote
	writeTestFile(t, filepath.Join(localDir, "ok.txt"), "ok")
	store.setRaw("docs/ok.txt", []byte("ok"), s3client.ObjectMeta{})
	if err := st.UpsertFile(ctx, state.FileRecord{
		Target:    tc.Name,
		RelPath:   "ok.txt",
		Size:      2,
		RemoteKey: "docs/ok.txt",
		SyncedAt:  time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}

	// 2. Missing remote: local + state, absent in remote
	writeTestFile(t, filepath.Join(localDir, "missing_remote.txt"), "local only")
	if err := st.UpsertFile(ctx, state.FileRecord{
		Target:    tc.Name,
		RelPath:   "missing_remote.txt",
		Size:      10,
		RemoteKey: "docs/missing_remote.txt",
		SyncedAt:  time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}

	// 3. Missing local: state + remote, absent on local disk
	store.setRaw("docs/missing_local.txt", []byte("remote only"), s3client.ObjectMeta{})
	if err := st.UpsertFile(ctx, state.FileRecord{
		Target:    tc.Name,
		RelPath:   "missing_local.txt",
		Size:      11,
		RemoteKey: "docs/missing_local.txt",
		SyncedAt:  time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}

	// 4. Orphan remote: present in remote under Target.Prefix, absent in state
	store.setRaw("docs/orphan.txt", []byte("untracked"), s3client.ObjectMeta{})

	// 5. Directory markers and unrelated prefix should be skipped
	store.setRaw("docs/", []byte{}, s3client.ObjectMeta{})
	store.setRaw("docs/sub/", []byte{}, s3client.ObjectMeta{})
	store.setRaw("other/outside.txt", []byte("other"), s3client.ObjectMeta{})

	res, err := Verify(ctx, VerifyOptions{
		Target: tc,
		Store:  store,
		State:  st,
	})
	if err != nil {
		t.Fatalf("Verify failed: %v", err)
	}

	if res.SyncedOK != 1 {
		t.Fatalf("expected SyncedOK=1, got %d", res.SyncedOK)
	}
	if want := []string{"docs/missing_remote.txt"}; !reflect.DeepEqual(res.MissingRemote, want) {
		t.Fatalf("MissingRemote = %v, want %v", res.MissingRemote, want)
	}
	if want := []string{"docs/orphan.txt"}; !reflect.DeepEqual(res.OrphanRemote, want) {
		t.Fatalf("OrphanRemote = %v, want %v", res.OrphanRemote, want)
	}
	if want := []string{"missing_local.txt"}; !reflect.DeepEqual(res.MissingLocal, want) {
		t.Fatalf("MissingLocal = %v, want %v", res.MissingLocal, want)
	}
}

func TestVerify_EmptyPrefix(t *testing.T) {
	ctx := context.Background()
	localDir, st, _, store, tc := setupTestEnv(t, false)
	tc.Prefix = ""

	writeTestFile(t, filepath.Join(localDir, "root.txt"), "root")
	store.setRaw("root.txt", []byte("root"), s3client.ObjectMeta{})
	store.setRaw("extra.txt", []byte("extra"), s3client.ObjectMeta{})
	if err := st.UpsertFile(ctx, state.FileRecord{
		Target:    tc.Name,
		RelPath:   "root.txt",
		Size:      4,
		RemoteKey: "root.txt",
		SyncedAt:  time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}

	res, err := Verify(ctx, VerifyOptions{
		Target: tc,
		Store:  store,
		State:  st,
	})
	if err != nil {
		t.Fatalf("Verify failed: %v", err)
	}
	if res.SyncedOK != 1 {
		t.Fatalf("expected SyncedOK=1, got %d", res.SyncedOK)
	}
	if want := []string{"extra.txt"}; !reflect.DeepEqual(res.OrphanRemote, want) {
		t.Fatalf("OrphanRemote = %v, want %v", res.OrphanRemote, want)
	}
}

func TestPrune_DryRunAndDelete(t *testing.T) {
	ctx := context.Background()
	localDir, st, _, store, tc := setupTestEnv(t, false)

	matcher, err := filter.New(localDir, filter.Rules{
		ExcludeFiles: []string{"*.tmp"},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Active file: exists locally and matches filter -> must be preserved
	writeTestFile(t, filepath.Join(localDir, "keep.txt"), "keep me")
	store.setRaw("docs/keep.txt", []byte("keep me"), s3client.ObjectMeta{})
	if err := st.UpsertFile(ctx, state.FileRecord{
		Target:    tc.Name,
		RelPath:   "keep.txt",
		Size:      7,
		RemoteKey: "docs/keep.txt",
		SyncedAt:  time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}

	// Missing locally: orphan -> should be pruned
	store.setRaw("docs/orphan.txt", []byte("twelve bytes"), s3client.ObjectMeta{})
	if err := st.UpsertFile(ctx, state.FileRecord{
		Target:    tc.Name,
		RelPath:   "orphan.txt",
		Size:      12,
		RemoteKey: "docs/orphan.txt",
		SyncedAt:  time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.EnqueueRetry(ctx, tc.Name, "orphan.txt", "upload", "prev err", time.Minute); err != nil {
		t.Fatal(err)
	}

	// Exists locally, but excluded by current filter -> should be pruned
	writeTestFile(t, filepath.Join(localDir, "ignored.tmp"), "tmpdata")
	store.setRaw("docs/ignored.tmp", []byte("tmpdata"), s3client.ObjectMeta{})
	if err := st.UpsertFile(ctx, state.FileRecord{
		Target:    tc.Name,
		RelPath:   "ignored.tmp",
		Size:      7,
		RemoteKey: "docs/ignored.tmp",
		SyncedAt:  time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}

	// Directory markers and unsafe traversal paths -> must be skipped
	store.setRaw("docs/", []byte{}, s3client.ObjectMeta{})
	store.setRaw("docs/sub/", []byte{}, s3client.ObjectMeta{})
	store.setRaw("docs/../evil.txt", []byte("evil"), s3client.ObjectMeta{})

	// 1. DryRun: true -> detects orphans without modifying remote or state
	dryRes, err := Prune(ctx, PruneOptions{
		Target:  tc,
		Store:   store,
		State:   st,
		Matcher: matcher,
		DryRun:  true,
	})
	if err != nil {
		t.Fatalf("Prune dry run failed: %v", err)
	}
	if dryRes.Deleted != 0 {
		t.Fatalf("expected Deleted=0 on dry run, got %d", dryRes.Deleted)
	}
	if dryRes.TotalBytes != 19 {
		t.Fatalf("expected TotalBytes=19 on dry run, got %d", dryRes.TotalBytes)
	}
	if len(dryRes.Orphans) != 2 {
		t.Fatalf("expected 2 orphans on dry run, got %+v", dryRes.Orphans)
	}
	if store.deleteCalls != 0 {
		t.Fatalf("expected 0 DeleteObject calls on dry run, got %d", store.deleteCalls)
	}
	if _, ok := store.get("docs/orphan.txt"); !ok {
		t.Fatal("expected docs/orphan.txt to remain in remote after dry run")
	}
	if rec, _ := st.GetFile(ctx, tc.Name, "orphan.txt"); rec == nil {
		t.Fatal("expected orphan.txt to remain in state after dry run")
	}

	// 2. DryRun: false -> deletes orphans from remote and cleans state + retries
	res, err := Prune(ctx, PruneOptions{
		Target:  tc,
		Store:   store,
		State:   st,
		Matcher: matcher,
		DryRun:  false,
	})
	if err != nil {
		t.Fatalf("Prune failed: %v", err)
	}
	if res.Deleted != 2 || res.Errors != 0 || res.TotalBytes != 19 {
		t.Fatalf("unexpected Prune result: %+v", res)
	}
	if len(res.Orphans) != 2 {
		t.Fatalf("expected 2 orphans, got %+v", res.Orphans)
	}

	if _, ok := store.get("docs/orphan.txt"); ok {
		t.Fatal("expected docs/orphan.txt deleted from remote")
	}
	if _, ok := store.get("docs/ignored.tmp"); ok {
		t.Fatal("expected docs/ignored.tmp deleted from remote")
	}
	if _, ok := store.get("docs/keep.txt"); !ok {
		t.Fatal("expected docs/keep.txt preserved in remote")
	}
	if _, ok := store.get("docs/../evil.txt"); !ok {
		t.Fatal("expected unsafe key docs/../evil.txt skipped")
	}

	if rec, _ := st.GetFile(ctx, tc.Name, "orphan.txt"); rec != nil {
		t.Fatal("expected orphan.txt deleted from state")
	}
	if rec, _ := st.GetFile(ctx, tc.Name, "ignored.tmp"); rec != nil {
		t.Fatal("expected ignored.tmp deleted from state")
	}
	if rec, _ := st.GetFile(ctx, tc.Name, "keep.txt"); rec == nil {
		t.Fatal("expected keep.txt preserved in state")
	}
	retries, err := st.ListRetries(ctx)
	if err != nil || len(retries) != 0 {
		t.Fatalf("expected retries cleaned up, got %d (err=%v)", len(retries), err)
	}
}

func TestPrune_DeleteErrorRecorded(t *testing.T) {
	ctx := context.Background()
	_, st, _, store, tc := setupTestEnv(t, false)

	store.setRaw("docs/stale.txt", []byte("stale"), s3client.ObjectMeta{})
	if err := st.UpsertFile(ctx, state.FileRecord{
		Target:    tc.Name,
		RelPath:   "stale.txt",
		Size:      5,
		RemoteKey: "docs/stale.txt",
		SyncedAt:  time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}

	store.deleteErr = errors.New("s3 delete denied")

	res, err := Prune(ctx, PruneOptions{
		Target: tc,
		Store:  store,
		State:  st,
		DryRun: false,
	})
	if err != nil {
		t.Fatalf("Prune returned unexpected top-level error: %v", err)
	}
	if res.Deleted != 0 || res.Errors != 1 || len(res.ErrorMessages) != 1 {
		t.Fatalf("unexpected Prune error result: %+v", res)
	}
	if len(res.Orphans) != 1 || res.TotalBytes != 5 {
		t.Fatalf("expected 1 orphan of 5 bytes, got %+v", res)
	}
	if rec, _ := st.GetFile(ctx, tc.Name, "stale.txt"); rec == nil {
		t.Fatal("expected state record preserved when remote delete fails")
	}
}
