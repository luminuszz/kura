package tui

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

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

func runBatchAndFindStream(t *testing.T, cmd tea.Cmd) {
	t.Helper()
	if cmd == nil {
		return
	}
	msg := cmd()
	switch v := msg.(type) {
	case tea.BatchMsg:
		for _, sub := range v {
			if sub != nil {
				runBatchAndFindStream(t, sub)
			}
		}
	case streamConnectedMsg:
		// connected
	case StreamErrMsg:
		t.Fatalf("unexpected stream error: %v", v.Err)
	}
}

func TestSSEReconnectCancelsPreviousStream(t *testing.T) {
	var activeConns atomic.Int32
	var totalConns atomic.Int32
	connectedCh := make(chan struct{}, 10)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/events" {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/v1/status":
				_, _ = fmt.Fprint(w, `{"state":"idle"}`)
			case "/v1/targets":
				_, _ = fmt.Fprint(w, `[]`)
			case "/v1/transfers":
				_, _ = fmt.Fprint(w, `{"active":[],"recent":[]}`)
			case "/v1/retries":
				_, _ = fmt.Fprint(w, `[]`)
			default:
				http.NotFound(w, r)
			}
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		activeConns.Add(1)
		totalConns.Add(1)
		connectedCh <- struct{}{}
		defer activeConns.Add(-1)
		<-r.Context().Done()
	}))
	defer srv.Close()

	client := api.NewClient(srv.URL, "")
	m := NewModel(client)
	defer m.Close()

	// Start initial SSE stream via Init().
	initCmd := m.Init()
	runBatchAndFindStream(t, initCmd)
	<-connectedCh

	if got := activeConns.Load(); got != 1 {
		t.Fatalf("activeConns after Init = %d, want 1", got)
	}

	// Trigger reconnectMsg; previous stream must be cancelled before new one opens.
	updated, recCmd := m.Update(reconnectMsg{})
	m = updated.(Model)
	runBatchAndFindStream(t, recCmd)
	<-connectedCh

	deadline := time.Now().Add(2 * time.Second)
	for activeConns.Load() != 1 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := activeConns.Load(); got != 1 {
		t.Fatalf("activeConns after reconnect = %d, want 1 (previous stream leaked)", got)
	}
	if got := totalConns.Load(); got != 2 {
		t.Fatalf("totalConns = %d, want 2", got)
	}

	// Close() must cancel active stream and root context.
	m.Close()
	deadline = time.Now().Add(2 * time.Second)
	for activeConns.Load() != 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := activeConns.Load(); got != 0 {
		t.Fatalf("activeConns after Close = %d, want 0", got)
	}
	select {
	case <-m.ctx.Done():
	default:
		t.Fatal("expected m.ctx to be cancelled after Close()")
	}
}

func TestTruncateUTF8(t *testing.T) {
	cases := []struct {
		s      string
		maxLen int
	}{
		{"日本語の長いファイル名テスト.txt", 1},
		{"日本語の長いファイル名テスト.txt", 3},
		{"日本語の長いファイル名テスト.txt", 5},
		{"日本語の長いファイル名テスト.txt", 10},
		{"🚀🔥✨🎉📦💾", 2},
		{"🚀🔥✨🎉📦💾", 4},
		{"café-résumé-naïve.pdf", 8},
	}

	for _, tc := range cases {
		got := truncate(tc.s, tc.maxLen)
		if !utf8.ValidString(got) {
			t.Fatalf("truncate(%q, %d) produced invalid UTF-8: %q", tc.s, tc.maxLen, got)
		}
		if runeCount := len([]rune(got)); runeCount > tc.maxLen {
			t.Fatalf("truncate(%q, %d) rune len = %d, want <= %d (got %q)", tc.s, tc.maxLen, runeCount, tc.maxLen, got)
		}
	}
}

func TestRenderUploadsTruncatesNameToColumnWidth(t *testing.T) {
	m := NewModel(nil)
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
	m = updated.(Model)

	longPath := "very/deeply/nested/directory/structure/with/日本語/filename-exceeding-36-chars.tar.zst"
	m.active = []api.TransferItem{
		{
			Target:           "vault",
			RelPath:          longPath,
			BytesTransferred: 512,
			TotalBytes:       1024,
			Percent:          50,
		},
	}

	out := m.View()
	if strings.Contains(out, longPath) {
		t.Fatalf("expected long upload path to be truncated in View(), got:\n%s", out)
	}
	wantPrefix := truncate("vault/"+longPath, 36)
	if !strings.Contains(out, wantPrefix) {
		t.Fatalf("expected View() to contain truncated name %q, got:\n%s", wantPrefix, out)
	}
}

func TestActivityStatusUnified(t *testing.T) {
	now := time.Now().UTC()
	m := NewModel(nil)
	m.activeTab = TabActivity

	m.recent = []state.ActivityRecord{
		{Target: "t1", RelPath: "a.txt", Op: "upload", Status: "completed", Size: 10, CreatedAt: now},
	}
	outCompleted := m.View()

	m.recent = []state.ActivityRecord{
		{Target: "t1", RelPath: "a.txt", Op: "upload", Status: "ok", Size: 10, CreatedAt: now},
	}
	outOK := m.View()

	if outCompleted != outOK {
		t.Fatalf("expected 'completed' and 'ok' to render identically:\ncompleted:\n%s\nok:\n%s", outCompleted, outOK)
	}

	m.recent = []state.ActivityRecord{
		{Target: "t1", RelPath: "b.txt", Op: "upload", Status: "failed", Size: 10, Error: "boom", CreatedAt: now},
	}
	outFailed := m.View()

	m.recent = []state.ActivityRecord{
		{Target: "t1", RelPath: "b.txt", Op: "upload", Status: "error", Size: 10, Error: "boom", CreatedAt: now},
	}
	outError := m.View()

	if outFailed != outError {
		t.Fatalf("expected 'failed' and 'error' to render identically:\nfailed:\n%s\nerror:\n%s", outFailed, outError)
	}
}

func TestEventTransferCompletedDoesNotIncrementTotalFiles(t *testing.T) {
	m := NewModel(nil)
	updated, _ := m.Update(SnapshotMsg{
		Status: api.StatusResponse{
			State:      "syncing",
			TotalFiles: 10,
			TotalBytes: 5000,
		},
		Transfers: api.TransfersResponse{
			Active: []api.TransferItem{
				{Target: "docs", RelPath: "existing.txt", TotalBytes: 2000},
			},
		},
	})
	m = updated.(Model)

	updated, _ = m.Update(EventMsg{Event: events.Event{
		Type:       events.EventTransferCompleted,
		Target:     "docs",
		RelPath:    "existing.txt",
		TotalBytes: 2000,
	}})
	m = updated.(Model)

	if len(m.active) != 0 {
		t.Fatalf("expected 0 active transfers, got %d", len(m.active))
	}
	if len(m.recent) != 1 || m.recent[0].Status != "completed" {
		t.Fatalf("expected 1 completed activity record, got %+v", m.recent)
	}
	if m.status.TotalFiles != 10 {
		t.Fatalf("TotalFiles = %d, want 10 (should not increment on EventTransferCompleted)", m.status.TotalFiles)
	}
	if m.status.TotalBytes != 5000 {
		t.Fatalf("TotalBytes = %d, want 5000 (should not increment on EventTransferCompleted)", m.status.TotalBytes)
	}
}
