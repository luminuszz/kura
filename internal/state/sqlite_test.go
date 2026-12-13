package state

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

var _ Store = (*SQLiteStore)(nil)

func openTestStore(t *testing.T) *SQLiteStore {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "nested", "dir", "kura.db")
	store, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open(%q) failed: %v", dbPath, err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("Close() failed: %v", err)
		}
	})
	return store
}

func TestOpenCreatesDirsAndWAL(t *testing.T) {
	store := openTestStore(t)

	var mode string
	if err := store.db.QueryRow("PRAGMA journal_mode;").Scan(&mode); err != nil {
		t.Fatalf("PRAGMA journal_mode failed: %v", err)
	}
	if mode != "wal" {
		t.Fatalf("expected journal_mode=wal, got %q", mode)
	}

	var timeout int
	if err := store.db.QueryRow("PRAGMA busy_timeout;").Scan(&timeout); err != nil {
		t.Fatalf("PRAGMA busy_timeout failed: %v", err)
	}
	if timeout != 5000 {
		t.Fatalf("expected busy_timeout=5000, got %d", timeout)
	}
}

func TestFileCRUDAndList(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()

	got, err := store.GetFile(ctx, "docs", "notes.txt")
	if err != nil {
		t.Fatalf("GetFile missing failed: %v", err)
	}
	if got != nil {
		t.Fatalf("expected nil for missing file, got %+v", got)
	}

	t1 := time.Date(2026, 12, 1, 10, 0, 0, 123456000, time.UTC)
	rec1 := FileRecord{
		Target:    "docs",
		RelPath:   "notes.txt",
		Size:      1024,
		MtimeNS:   1700000000000000000,
		SHA256:    "abc123",
		RemoteKey: "docs/notes.txt.age",
		Encrypted: true,
		SyncedAt:  t1,
	}
	if err := store.UpsertFile(ctx, rec1); err != nil {
		t.Fatalf("UpsertFile insert failed: %v", err)
	}

	got, err = store.GetFile(ctx, "docs", "notes.txt")
	if err != nil {
		t.Fatalf("GetFile failed: %v", err)
	}
	if got == nil {
		t.Fatal("expected file record, got nil")
	}
	if got.Target != rec1.Target || got.RelPath != rec1.RelPath ||
		got.Size != rec1.Size || got.MtimeNS != rec1.MtimeNS ||
		got.SHA256 != rec1.SHA256 || got.RemoteKey != rec1.RemoteKey ||
		got.Encrypted != rec1.Encrypted || !got.SyncedAt.Equal(rec1.SyncedAt) {
		t.Fatalf("GetFile mismatch: got %+v, want %+v", *got, rec1)
	}

	// Update existing file via UpsertFile.
	t2 := t1.Add(time.Hour)
	rec1Updated := FileRecord{
		Target:    "docs",
		RelPath:   "notes.txt",
		Size:      2048,
		MtimeNS:   1700000005000000000,
		SHA256:    "def456",
		RemoteKey: "docs/notes.txt",
		Encrypted: false,
		SyncedAt:  t2,
	}
	if err := store.UpsertFile(ctx, rec1Updated); err != nil {
		t.Fatalf("UpsertFile update failed: %v", err)
	}

	got, err = store.GetFile(ctx, "docs", "notes.txt")
	if err != nil {
		t.Fatalf("GetFile after update failed: %v", err)
	}
	if got == nil || got.Size != 2048 || got.SHA256 != "def456" || got.Encrypted != false || !got.SyncedAt.Equal(t2) {
		t.Fatalf("unexpected updated record: %+v", got)
	}

	// Add second file in same target and one in another target.
	rec2 := FileRecord{
		Target:    "docs",
		RelPath:   "a.md",
		Size:      512,
		MtimeNS:   1700000001000000000,
		SHA256:    "111",
		RemoteKey: "docs/a.md",
		Encrypted: false,
		SyncedAt:  t1,
	}
	other := FileRecord{
		Target:    "photos",
		RelPath:   "img.png",
		Size:      4096,
		MtimeNS:   1700000002000000000,
		SHA256:    "222",
		RemoteKey: "photos/img.png",
		Encrypted: true,
		SyncedAt:  t1,
	}
	if err := store.UpsertFile(ctx, rec2); err != nil {
		t.Fatalf("UpsertFile rec2 failed: %v", err)
	}
	if err := store.UpsertFile(ctx, other); err != nil {
		t.Fatalf("UpsertFile other failed: %v", err)
	}

	list, err := store.ListFilesByTarget(ctx, "docs")
	if err != nil {
		t.Fatalf("ListFilesByTarget failed: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("expected 2 files for docs, got %d", len(list))
	}
	if list[0].RelPath != "a.md" || list[1].RelPath != "notes.txt" {
		t.Fatalf("unexpected list order: %+v", list)
	}

	if err := store.DeleteFile(ctx, "docs", "notes.txt"); err != nil {
		t.Fatalf("DeleteFile failed: %v", err)
	}
	got, err = store.GetFile(ctx, "docs", "notes.txt")
	if err != nil {
		t.Fatalf("GetFile after delete failed: %v", err)
	}
	if got != nil {
		t.Fatalf("expected nil after delete, got %+v", got)
	}
	// Deleting non-existent file should not error.
	if err := store.DeleteFile(ctx, "docs", "missing.txt"); err != nil {
		t.Fatalf("DeleteFile missing failed: %v", err)
	}
}

func TestGetTargetStats(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()

	empty, err := store.GetTargetStats(ctx, "docs")
	if err != nil {
		t.Fatalf("GetTargetStats empty failed: %v", err)
	}
	if empty.Target != "docs" || empty.FileCount != 0 || empty.TotalBytes != 0 || empty.LastSyncAt != nil {
		t.Fatalf("unexpected empty stats: %+v", empty)
	}

	t1 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	t2 := t1.Add(30 * time.Minute)

	for _, rec := range []FileRecord{
		{Target: "docs", RelPath: "a.txt", Size: 100, SyncedAt: t1},
		{Target: "docs", RelPath: "b.txt", Size: 250, SyncedAt: t2},
		{Target: "other", RelPath: "c.txt", Size: 999, SyncedAt: t2.Add(time.Hour)},
	} {
		if err := store.UpsertFile(ctx, rec); err != nil {
			t.Fatalf("UpsertFile failed: %v", err)
		}
	}

	stats, err := store.GetTargetStats(ctx, "docs")
	if err != nil {
		t.Fatalf("GetTargetStats failed: %v", err)
	}
	if stats.Target != "docs" || stats.FileCount != 2 || stats.TotalBytes != 350 {
		t.Fatalf("unexpected stats: %+v", stats)
	}
	if stats.LastSyncAt == nil || !stats.LastSyncAt.Equal(t2) {
		t.Fatalf("expected LastSyncAt=%v, got %v", t2, stats.LastSyncAt)
	}
}

func TestRetriesLifecycle(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()

	// Enqueue first retry with 10s backoff (not due immediately).
	if err := store.EnqueueRetry(ctx, "docs", "a.txt", "upsert", "network timeout", 10*time.Second); err != nil {
		t.Fatalf("EnqueueRetry 1 failed: %v", err)
	}
	// Enqueue second item that is already due.
	if err := store.EnqueueRetry(ctx, "docs", "b.txt", "delete", "s3 503", -1*time.Second); err != nil {
		t.Fatalf("EnqueueRetry 2 failed: %v", err)
	}

	all, err := store.ListRetries(ctx)
	if err != nil {
		t.Fatalf("ListRetries failed: %v", err)
	}
	if len(all) != 2 {
		t.Fatalf("expected 2 retries, got %d", len(all))
	}

	// Upsert same (target, rel_path) increments attempts and updates fields.
	if err := store.EnqueueRetry(ctx, "docs", "a.txt", "delete", "still failing", 20*time.Second); err != nil {
		t.Fatalf("EnqueueRetry upsert failed: %v", err)
	}

	all, err = store.ListRetries(ctx)
	if err != nil {
		t.Fatalf("ListRetries after upsert failed: %v", err)
	}
	if len(all) != 2 {
		t.Fatalf("expected 2 retries after upsert, got %d", len(all))
	}
	var aRetry RetryRecord
	for _, r := range all {
		if r.RelPath == "a.txt" {
			aRetry = r
		}
	}
	if aRetry.Attempts != 2 || aRetry.Op != "delete" || aRetry.LastError != "still failing" {
		t.Fatalf("unexpected upserted retry: %+v", aRetry)
	}

	// DueRetries at current time should only return b.txt.
	due, err := store.DueRetries(ctx, time.Now().UTC(), 10)
	if err != nil {
		t.Fatalf("DueRetries failed: %v", err)
	}
	if len(due) != 1 || due[0].RelPath != "b.txt" {
		t.Fatalf("expected only b.txt due, got %+v", due)
	}

	// FlushRetries makes all retries due immediately.
	if err := store.FlushRetries(ctx); err != nil {
		t.Fatalf("FlushRetries failed: %v", err)
	}
	due, err = store.DueRetries(ctx, time.Now().UTC().Add(time.Millisecond), 10)
	if err != nil {
		t.Fatalf("DueRetries after flush failed: %v", err)
	}
	if len(due) != 2 {
		t.Fatalf("expected 2 due retries after flush, got %d", len(due))
	}

	// Limit is respected.
	dueLimited, err := store.DueRetries(ctx, time.Now().UTC().Add(time.Millisecond), 1)
	if err != nil {
		t.Fatalf("DueRetries limited failed: %v", err)
	}
	if len(dueLimited) != 1 {
		t.Fatalf("expected 1 due retry with limit=1, got %d", len(dueLimited))
	}

	// DeleteRetry removes the entry.
	if err := store.DeleteRetry(ctx, "docs", "a.txt"); err != nil {
		t.Fatalf("DeleteRetry failed: %v", err)
	}
	all, err = store.ListRetries(ctx)
	if err != nil {
		t.Fatalf("ListRetries after delete failed: %v", err)
	}
	if len(all) != 1 || all[0].RelPath != "b.txt" {
		t.Fatalf("expected only b.txt remaining, got %+v", all)
	}
}

func TestActivityRecordAndPrune(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()

	base := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	for i := 0; i < 210; i++ {
		rec := ActivityRecord{
			Target:    "docs",
			RelPath:   fmt.Sprintf("file-%03d.txt", i),
			Op:        "upsert",
			Status:    "completed",
			Size:      int64(i * 10),
			CreatedAt: base.Add(time.Duration(i) * time.Second),
		}
		if err := store.RecordActivity(ctx, rec); err != nil {
			t.Fatalf("RecordActivity %d failed: %v", i, err)
		}
	}

	// Request more than 200 to verify pruning kept at most 200.
	recent, err := store.RecentActivity(ctx, 250)
	if err != nil {
		t.Fatalf("RecentActivity failed: %v", err)
	}
	if len(recent) != 200 {
		t.Fatalf("expected 200 pruned activities, got %d", len(recent))
	}
	// Most recent first (file-209.txt) and oldest kept is file-010.txt.
	if recent[0].RelPath != "file-209.txt" {
		t.Fatalf("expected newest activity file-209.txt, got %q", recent[0].RelPath)
	}
	if recent[len(recent)-1].RelPath != "file-010.txt" {
		t.Fatalf("expected oldest kept activity file-010.txt, got %q", recent[len(recent)-1].RelPath)
	}

	// Verify limit works.
	top5, err := store.RecentActivity(ctx, 5)
	if err != nil {
		t.Fatalf("RecentActivity(5) failed: %v", err)
	}
	if len(top5) != 5 {
		t.Fatalf("expected 5 activities, got %d", len(top5))
	}
}
