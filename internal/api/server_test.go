package api

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/daviribeiro/kura/internal/events"
	"github.com/daviribeiro/kura/internal/state"
)

type mockController struct {
	mu sync.Mutex

	status    StatusResponse
	targets   []TargetStatus
	transfers TransfersResponse
	retries   []state.RetryRecord

	pausedTargets  []string
	resumedTargets []string
	syncedTargets  []string
	flushed        int
	triggerSyncErr error
}

func (m *mockController) Status(ctx context.Context) (StatusResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.status, nil
}

func (m *mockController) Targets(ctx context.Context) ([]TargetStatus, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.targets, nil
}

func (m *mockController) Transfers(ctx context.Context) (TransfersResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.transfers, nil
}

func (m *mockController) Retries(ctx context.Context) ([]state.RetryRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.retries, nil
}

func (m *mockController) Pause(target string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pausedTargets = append(m.pausedTargets, target)
}

func (m *mockController) Resume(target string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.resumedTargets = append(m.resumedTargets, target)
}

func (m *mockController) TriggerSync(ctx context.Context, target string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.syncedTargets = append(m.syncedTargets, target)
	return m.triggerSyncErr
}

func (m *mockController) FlushRetries(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.flushed++
	return nil
}

func freeTCPAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen ephemeral port: %v", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

func waitForTCP(t *testing.T, addr string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("tcp", addr, 50*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("server did not become ready on %s", addr)
}

func waitForUnix(t *testing.T, sock string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("unix", sock, 50*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("server did not become ready on %s", sock)
}

func TestRESTEndpoints(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	ctrl := &mockController{
		status: StatusResponse{
			State:         "syncing",
			ActiveUploads: 2,
			QueuedRetries: 1,
			ErrorCount:    0,
			TotalFiles:    42,
			TotalBytes:    102400,
			Paused:        false,
		},
		targets: []TargetStatus{
			{
				Name:       "docs",
				LocalPath:  "/home/user/docs",
				Bucket:     "my-bucket",
				State:      "idle",
				Paused:     false,
				FileCount:  42,
				TotalBytes: 102400,
				LastSyncAt: &now,
			},
		},
		transfers: TransfersResponse{
			Active: []TransferItem{
				{
					Target:           "docs",
					RelPath:          "report.pdf",
					BytesTransferred: 512,
					TotalBytes:       1024,
					SpeedBps:         256,
					Percent:          50.0,
					StartedAt:        now,
				},
			},
			Recent: []state.ActivityRecord{
				{
					ID:        1,
					Target:    "docs",
					RelPath:   "notes.txt",
					Op:        "upload",
					Status:    "completed",
					Size:      128,
					CreatedAt: now,
				},
			},
		},
		retries: []state.RetryRecord{
			{
				ID:          7,
				Target:      "docs",
				RelPath:     "broken.bin",
				Op:          "upload",
				Attempts:    3,
				NextRetryAt: now.Add(time.Minute),
				LastError:   "timeout",
				CreatedAt:   now,
			},
		},
	}

	addr := freeTCPAddr(t)
	bus := events.NewBus()
	srv := NewServer(addr, "", "1.2.3", ctrl, bus)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	errCh := make(chan error, 1)
	go func() {
		errCh <- srv.Start(ctx)
	}()
	waitForTCP(t, addr)

	client := NewClient("http://"+addr, "")

	health, err := client.Health(ctx)
	if err != nil {
		t.Fatalf("Health: %v", err)
	}
	if health.Status != "ok" || health.Version != "1.2.3" || health.UptimeSeconds < 0 {
		t.Fatalf("unexpected health: %+v", health)
	}

	st, err := client.Status(ctx)
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if st != ctrl.status {
		t.Fatalf("status mismatch: got %+v, want %+v", st, ctrl.status)
	}

	targets, err := client.Targets(ctx)
	if err != nil {
		t.Fatalf("Targets: %v", err)
	}
	if len(targets) != 1 || targets[0].Name != "docs" || targets[0].LastSyncAt == nil || !targets[0].LastSyncAt.Equal(now) {
		t.Fatalf("unexpected targets: %+v", targets)
	}

	transfers, err := client.Transfers(ctx)
	if err != nil {
		t.Fatalf("Transfers: %v", err)
	}
	if len(transfers.Active) != 1 || transfers.Active[0].RelPath != "report.pdf" {
		t.Fatalf("unexpected active transfers: %+v", transfers.Active)
	}
	if len(transfers.Recent) != 1 || transfers.Recent[0].RelPath != "notes.txt" {
		t.Fatalf("unexpected recent transfers: %+v", transfers.Recent)
	}

	retries, err := client.Retries(ctx)
	if err != nil {
		t.Fatalf("Retries: %v", err)
	}
	if len(retries) != 1 || retries[0].RelPath != "broken.bin" || retries[0].Attempts != 3 {
		t.Fatalf("unexpected retries: %+v", retries)
	}

	if err := client.Pause(ctx, "docs"); err != nil {
		t.Fatalf("Pause: %v", err)
	}
	if err := client.Resume(ctx, ""); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if err := client.TriggerSync(ctx, "photos"); err != nil {
		t.Fatalf("TriggerSync: %v", err)
	}
	if err := client.FlushRetries(ctx); err != nil {
		t.Fatalf("FlushRetries: %v", err)
	}

	ctrl.mu.Lock()
	if len(ctrl.pausedTargets) != 1 || ctrl.pausedTargets[0] != "docs" {
		t.Fatalf("pausedTargets = %v", ctrl.pausedTargets)
	}
	if len(ctrl.resumedTargets) != 1 || ctrl.resumedTargets[0] != "" {
		t.Fatalf("resumedTargets = %v", ctrl.resumedTargets)
	}
	if len(ctrl.syncedTargets) != 1 || ctrl.syncedTargets[0] != "photos" {
		t.Fatalf("syncedTargets = %v", ctrl.syncedTargets)
	}
	if ctrl.flushed != 1 {
		t.Fatalf("flushed = %d", ctrl.flushed)
	}
	ctrl.mu.Unlock()

	cancel()
	if err := <-errCh; err != nil {
		t.Fatalf("server Start returned error: %v", err)
	}
}

func TestMethodNotAllowed(t *testing.T) {
	addr := freeTCPAddr(t)
	srv := NewServer(addr, "", "0.1.0", &mockController{}, events.NewBus())

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = srv.Start(ctx) }()
	waitForTCP(t, addr)

	cases := []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/v1/health"},
		{http.MethodPost, "/v1/status"},
		{http.MethodDelete, "/v1/targets"},
		{http.MethodPost, "/v1/transfers"},
		{http.MethodPost, "/v1/retries"},
		{http.MethodPost, "/v1/events"},
		{http.MethodGet, "/v1/pause"},
		{http.MethodGet, "/v1/resume"},
		{http.MethodGet, "/v1/sync"},
		{http.MethodGet, "/v1/retries/flush"},
	}

	for _, tc := range cases {
		req, err := http.NewRequestWithContext(ctx, tc.method, "http://"+addr+tc.path, nil)
		if err != nil {
			t.Fatalf("new request: %v", err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", tc.method, tc.path, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusMethodNotAllowed {
			t.Fatalf("%s %s: got status %d, want %d", tc.method, tc.path, resp.StatusCode, http.StatusMethodNotAllowed)
		}
	}
}

func TestSSESubscribeEvents(t *testing.T) {
	addr := freeTCPAddr(t)
	bus := events.NewBus()
	srv := NewServer(addr, "", "0.1.0", &mockController{}, bus)

	srvCtx, srvCancel := context.WithCancel(context.Background())
	defer srvCancel()
	go func() { _ = srv.Start(srvCtx) }()
	waitForTCP(t, addr)

	client := NewClient("http://"+addr, "")
	subCtx, subCancel := context.WithCancel(context.Background())
	defer subCancel()

	ch, err := client.SubscribeEvents(subCtx)
	if err != nil {
		t.Fatalf("SubscribeEvents: %v", err)
	}

	want := []events.Event{
		{Type: events.EventTransferStarted, Target: "docs", RelPath: "a.txt", TotalBytes: 100},
		{Type: events.EventTransferProgress, Target: "docs", RelPath: "a.txt", BytesTransferred: 50, TotalBytes: 100, SpeedBps: 50},
		{Type: events.EventTransferCompleted, Target: "docs", RelPath: "a.txt", BytesTransferred: 100, TotalBytes: 100},
	}

	for _, ev := range want {
		bus.Publish(ev)
	}

	for i, w := range want {
		select {
		case got, ok := <-ch:
			if !ok {
				t.Fatalf("channel closed early at index %d", i)
			}
			if got.Type != w.Type || got.Target != w.Target || got.RelPath != w.RelPath || got.BytesTransferred != w.BytesTransferred {
				t.Fatalf("event %d mismatch: got %+v, want %+v", i, got, w)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for event %d", i)
		}
	}

	subCancel()
	select {
	case _, ok := <-ch:
		if ok {
			// Drain any buffered events; channel should close shortly.
			for range ch {
			}
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for SSE channel to close after cancel")
	}
}

func TestUnixSocketAndPermissions(t *testing.T) {
	dir := t.TempDir()
	sock := filepath.Join(dir, "run", "kura.sock")

	// Create stale socket file beforehand to verify removal + parent dir creation.
	if err := os.MkdirAll(filepath.Dir(sock), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(sock, []byte("stale"), 0o644); err != nil {
		t.Fatalf("write stale file: %v", err)
	}

	ctrl := &mockController{
		status: StatusResponse{State: "idle", TotalFiles: 5},
	}
	srv := NewServer("", sock, "2.0.0", ctrl, events.NewBus())

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		errCh <- srv.Start(ctx)
	}()
	waitForUnix(t, sock)

	info, err := os.Stat(sock)
	if err != nil {
		t.Fatalf("stat unix socket: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("unix socket perm = %o, want 0600", perm)
	}

	client := NewClient("", sock)
	health, err := client.Health(ctx)
	if err != nil {
		t.Fatalf("unix Health: %v", err)
	}
	if health.Version != "2.0.0" {
		t.Fatalf("version = %q, want 2.0.0", health.Version)
	}

	st, err := client.Status(ctx)
	if err != nil {
		t.Fatalf("unix Status: %v", err)
	}
	if st.TotalFiles != 5 {
		t.Fatalf("TotalFiles = %d, want 5", st.TotalFiles)
	}

	cancel()
	if err := <-errCh; err != nil {
		t.Fatalf("server Start error: %v", err)
	}

	if _, err := os.Stat(sock); !os.IsNotExist(err) {
		t.Fatalf("expected unix socket %s to be removed on shutdown, stat err = %v", sock, err)
	}
}

func TestHandleSyncErrors(t *testing.T) {
	cases := []struct {
		name       string
		err        error
		wantStatus int
	}{
		{
			name:       "not found error",
			err:        errors.New(`target "foo" not found`),
			wantStatus: http.StatusNotFound,
		},
		{
			name:       "unknown target error",
			err:        errors.New(`unknown target: bar`),
			wantStatus: http.StatusNotFound,
		},
		{
			name:       "internal error",
			err:        errors.New("database unavailable"),
			wantStatus: http.StatusInternalServerError,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := &mockController{triggerSyncErr: tc.err}
			srv := NewServer("", "", "0.1.0", ctrl, events.NewBus())
			req := httptest.NewRequest(http.MethodPost, "/v1/sync?target=foo", nil)
			rec := httptest.NewRecorder()

			srv.routes().ServeHTTP(rec, req)

			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d (body: %s)", rec.Code, tc.wantStatus, rec.Body.String())
			}

			var body map[string]string
			if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
				t.Fatalf("decode error response: %v", err)
			}
			if body["error"] != tc.err.Error() {
				t.Fatalf("error = %q, want %q", body["error"], tc.err.Error())
			}
		})
	}
}
