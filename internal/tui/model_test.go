package tui

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/daviribeiro/kura/internal/api"
	"github.com/daviribeiro/kura/internal/events"
	"github.com/daviribeiro/kura/internal/state"
)

func keyRunes(r string) tea.KeyMsg {
	return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(r)}
}

func TestTabSwitching(t *testing.T) {
	m := NewModel(nil)
	if m.ActiveTab() != TabUploads {
		t.Fatalf("initial tab = %v, want TabUploads", m.ActiveTab())
	}

	// Cycle forward with tab
	wantForward := []Tab{TabTargets, TabRetries, TabActivity, TabUploads}
	for _, want := range wantForward {
		updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyTab})
		m = updated.(Model)
		if m.ActiveTab() != want {
			t.Fatalf("after tab: got %v, want %v", m.ActiveTab(), want)
		}
	}

	// Cycle backward with shift+tab
	wantBackward := []Tab{TabActivity, TabRetries, TabTargets, TabUploads}
	for _, want := range wantBackward {
		updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyShiftTab})
		m = updated.(Model)
		if m.ActiveTab() != want {
			t.Fatalf("after shift+tab: got %v, want %v", m.ActiveTab(), want)
		}
	}

	// Direct number keys 1-4
	cases := []struct {
		key  string
		want Tab
	}{
		{"2", TabTargets},
		{"3", TabRetries},
		{"4", TabActivity},
		{"1", TabUploads},
	}
	for _, tc := range cases {
		updated, _ := m.Update(keyRunes(tc.key))
		m = updated.(Model)
		if m.ActiveTab() != tc.want {
			t.Fatalf("after key %q: got %v, want %v", tc.key, m.ActiveTab(), tc.want)
		}
	}
}

func TestSnapshotMsg(t *testing.T) {
	m := NewModel(nil)

	now := time.Now().UTC()
	snap := SnapshotMsg{
		Status: api.StatusResponse{
			State:         "syncing",
			ActiveUploads: 1,
			QueuedRetries: 2,
			TotalFiles:    42,
			TotalBytes:    1024 * 1024 * 10,
		},
		Targets: []api.TargetStatus{
			{
				Name:       "docs",
				LocalPath:  "/home/user/docs",
				Bucket:     "my-bucket",
				State:      "idle",
				FileCount:  42,
				TotalBytes: 1024 * 1024 * 10,
				LastSyncAt: &now,
			},
		},
		Transfers: api.TransfersResponse{
			Active: []api.TransferItem{
				{
					Target:           "docs",
					RelPath:          "report.pdf",
					BytesTransferred: 512,
					TotalBytes:       1024,
					SpeedBps:         2048,
					Percent:          50,
				},
			},
			Recent: []state.ActivityRecord{
				{
					Target:    "docs",
					RelPath:   "old.txt",
					Op:        "upload",
					Status:    "completed",
					Size:      256,
					CreatedAt: now,
				},
			},
		},
		Retries: []state.RetryRecord{
			{
				Target:      "docs",
				RelPath:     "bad.bin",
				Op:          "upload",
				Attempts:    3,
				NextRetryAt: now.Add(time.Minute),
				LastError:   "timeout",
			},
		},
	}

	updated, _ := m.Update(snap)
	m = updated.(Model)

	if !m.connected {
		t.Fatal("expected model to be connected after successful SnapshotMsg")
	}
	if m.status.State != "syncing" || m.status.TotalFiles != 42 {
		t.Fatalf("unexpected status: %+v", m.status)
	}
	if len(m.targets) != 1 || m.targets[0].Name != "docs" {
		t.Fatalf("unexpected targets: %+v", m.targets)
	}
	if len(m.active) != 1 || m.active[0].RelPath != "report.pdf" {
		t.Fatalf("unexpected active uploads: %+v", m.active)
	}
	if len(m.retries) != 1 || m.retries[0].RelPath != "bad.bin" {
		t.Fatalf("unexpected retries: %+v", m.retries)
	}
	if len(m.recent) != 1 || m.recent[0].RelPath != "old.txt" {
		t.Fatalf("unexpected recent activity: %+v", m.recent)
	}
}

func TestSSEEventTransitions(t *testing.T) {
	m := NewModel(nil)

	// 1. transfer.started
	updated, _ := m.Update(EventMsg{Event: events.Event{
		Type:       events.EventTransferStarted,
		Target:     "photos",
		RelPath:    "2026/img.jpg",
		TotalBytes: 2000,
	}})
	m = updated.(Model)
	if len(m.active) != 1 {
		t.Fatalf("expected 1 active transfer, got %d", len(m.active))
	}
	if m.active[0].RelPath != "2026/img.jpg" || m.active[0].TotalBytes != 2000 {
		t.Fatalf("unexpected active transfer: %+v", m.active[0])
	}

	// 2. transfer.progress
	updated, _ = m.Update(EventMsg{Event: events.Event{
		Type:             events.EventTransferProgress,
		Target:           "photos",
		RelPath:          "2026/img.jpg",
		BytesTransferred: 1000,
		TotalBytes:       2000,
		SpeedBps:         500 * 1024,
	}})
	m = updated.(Model)
	if m.active[0].BytesTransferred != 1000 || m.active[0].Percent != 50 {
		t.Fatalf("unexpected progress update: %+v", m.active[0])
	}

	// 3. transfer.completed
	updated, _ = m.Update(EventMsg{Event: events.Event{
		Type:       events.EventTransferCompleted,
		Target:     "photos",
		RelPath:    "2026/img.jpg",
		TotalBytes: 2000,
	}})
	m = updated.(Model)
	if len(m.active) != 0 {
		t.Fatalf("expected 0 active transfers after completion, got %d", len(m.active))
	}
	if len(m.recent) != 1 || m.recent[0].Status != "completed" || m.recent[0].RelPath != "2026/img.jpg" {
		t.Fatalf("unexpected recent activity after completion: %+v", m.recent)
	}

	// 4. transfer.failed
	updated, _ = m.Update(EventMsg{Event: events.Event{
		Type:    events.EventTransferStarted,
		Target:  "photos",
		RelPath: "2026/fail.jpg",
	}})
	m = updated.(Model)
	updated, _ = m.Update(EventMsg{Event: events.Event{
		Type:    events.EventTransferFailed,
		Target:  "photos",
		RelPath: "2026/fail.jpg",
		Error:   "s3 503",
	}})
	m = updated.(Model)
	if len(m.active) != 0 {
		t.Fatalf("expected 0 active transfers after failure, got %d", len(m.active))
	}
	if len(m.recent) != 2 || m.recent[0].Status != "failed" || m.recent[0].Error != "s3 503" {
		t.Fatalf("unexpected recent activity after failure: %+v", m.recent)
	}

	// 5. daemon.state
	updated, _ = m.Update(EventMsg{Event: events.Event{
		Type:  events.EventDaemonState,
		State: "paused",
	}})
	m = updated.(Model)
	if m.status.State != "paused" || !m.status.Paused {
		t.Fatalf("expected paused state, got state=%q paused=%v", m.status.State, m.status.Paused)
	}

	updated, _ = m.Update(EventMsg{Event: events.Event{
		Type:  events.EventDaemonState,
		State: "syncing",
	}})
	m = updated.(Model)
	if m.status.State != "syncing" || m.status.Paused {
		t.Fatalf("expected syncing state, got state=%q paused=%v", m.status.State, m.status.Paused)
	}
}

func TestKeybindings(t *testing.T) {
	var pauseCalled, resumeCalled, syncCalled, flushCalled atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/pause":
			pauseCalled.Add(1)
		case "/v1/resume":
			resumeCalled.Add(1)
		case "/v1/sync":
			syncCalled.Add(1)
		case "/v1/retries/flush":
			flushCalled.Add(1)
		default:
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	client := api.NewClient(srv.URL, "")
	m := NewModel(client)

	// 'p' when not paused -> calls Pause
	_, cmd := m.Update(keyRunes("p"))
	if cmd == nil {
		t.Fatal("expected cmd for 'p'")
	}
	msg := cmd()
	if res, ok := msg.(ActionResultMsg); !ok || res.Err != nil {
		t.Fatalf("unexpected pause result: %#v", msg)
	}
	if pauseCalled.Load() != 1 {
		t.Fatalf("expected /v1/pause to be called once, got %d", pauseCalled.Load())
	}

	// 'p' when paused -> calls Resume
	m.status.Paused = true
	_, cmd = m.Update(keyRunes("p"))
	if cmd == nil {
		t.Fatal("expected cmd for 'p' when paused")
	}
	msg = cmd()
	if res, ok := msg.(ActionResultMsg); !ok || res.Err != nil {
		t.Fatalf("unexpected resume result: %#v", msg)
	}
	if resumeCalled.Load() != 1 {
		t.Fatalf("expected /v1/resume to be called once, got %d", resumeCalled.Load())
	}

	// 's' -> calls TriggerSync
	_, cmd = m.Update(keyRunes("s"))
	if cmd == nil {
		t.Fatal("expected cmd for 's'")
	}
	msg = cmd()
	if res, ok := msg.(ActionResultMsg); !ok || res.Err != nil {
		t.Fatalf("unexpected sync result: %#v", msg)
	}
	if syncCalled.Load() != 1 {
		t.Fatalf("expected /v1/sync to be called once, got %d", syncCalled.Load())
	}

	// 'r' -> calls FlushRetries
	_, cmd = m.Update(keyRunes("r"))
	if cmd == nil {
		t.Fatal("expected cmd for 'r'")
	}
	msg = cmd()
	if res, ok := msg.(ActionResultMsg); !ok || res.Err != nil {
		t.Fatalf("unexpected flush result: %#v", msg)
	}
	if flushCalled.Load() != 1 {
		t.Fatalf("expected /v1/retries/flush to be called once, got %d", flushCalled.Load())
	}

	// 'q' -> returns tea.Quit
	_, cmd = m.Update(keyRunes("q"))
	if cmd == nil {
		t.Fatal("expected quit cmd for 'q'")
	}
	if _, ok := cmd().(tea.QuitMsg); !ok {
		t.Fatalf("expected tea.QuitMsg from 'q' cmd")
	}

	// ctrl+c -> returns tea.Quit
	_, cmd = m.Update(tea.KeyMsg{Type: tea.KeyCtrlC})
	if cmd == nil {
		t.Fatal("expected quit cmd for ctrl+c")
	}
	if _, ok := cmd().(tea.QuitMsg); !ok {
		t.Fatalf("expected tea.QuitMsg from ctrl+c cmd")
	}
}

func TestViewAllTabs(t *testing.T) {
	m := NewModel(nil)
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
	m = updated.(Model)

	now := time.Now().UTC()
	updated, _ = m.Update(SnapshotMsg{
		Status: api.StatusResponse{
			State:         "syncing",
			ActiveUploads: 1,
			QueuedRetries: 1,
			TotalFiles:    10,
			TotalBytes:    5 * 1024 * 1024,
		},
		Targets: []api.TargetStatus{
			{
				Name:       "vault",
				LocalPath:  "/data/vault",
				Bucket:     "kura-vault",
				State:      "syncing",
				FileCount:  10,
				TotalBytes: 5 * 1024 * 1024,
				LastSyncAt: &now,
			},
		},
		Transfers: api.TransfersResponse{
			Active: []api.TransferItem{
				{
					Target:           "vault",
					RelPath:          "archive.tar.zst",
					BytesTransferred: 2 * 1024 * 1024,
					TotalBytes:       4 * 1024 * 1024,
					SpeedBps:         1024 * 1024,
					Percent:          50,
				},
			},
			Recent: []state.ActivityRecord{
				{
					Target:    "vault",
					RelPath:   "done.txt",
					Op:        "upload",
					Status:    "completed",
					Size:      1024,
					CreatedAt: now,
				},
			},
		},
		Retries: []state.RetryRecord{
			{
				Target:      "vault",
				RelPath:     "retry.bin",
				Op:          "upload",
				Attempts:    2,
				NextRetryAt: now.Add(30 * time.Second),
				LastError:   "connection reset",
			},
		},
	})
	m = updated.(Model)

	tabs := []struct {
		tab      Tab
		contains string
	}{
		{TabUploads, "archive.tar.zst"},
		{TabTargets, "kura-vault"},
		{TabRetries, "connection reset"},
		{TabActivity, "done.txt"},
	}

	for _, tc := range tabs {
		m.activeTab = tc.tab
		out := m.View()
		if strings.TrimSpace(out) == "" {
			t.Fatalf("View() returned empty output for tab %v", tc.tab)
		}
		if !strings.Contains(out, tc.contains) {
			t.Fatalf("View() for tab %v missing %q\noutput:\n%s", tc.tab, tc.contains, out)
		}
	}

	// Disconnected banner
	updated, _ = m.Update(StreamErrMsg{Err: http.ErrServerClosed})
	m = updated.(Model)
	out := m.View()
	if !strings.Contains(strings.ToLower(out), "disconnected") {
		t.Fatalf("expected disconnected state in View() after StreamErrMsg, got:\n%s", out)
	}
}
