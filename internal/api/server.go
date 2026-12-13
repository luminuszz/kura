package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/daviribeiro/kura/internal/events"
	"github.com/daviribeiro/kura/internal/state"
)

const sseKeepaliveInterval = 15 * time.Second

type Server struct {
	listenAddr string
	unixSock   string
	version    string
	ctrl       Controller
	bus        *events.Bus
	startedAt  time.Time
}

func NewServer(listenAddr, unixSock, version string, ctrl Controller, bus *events.Bus) *Server {
	return &Server{
		listenAddr: listenAddr,
		unixSock:   unixSock,
		version:    version,
		ctrl:       ctrl,
		bus:        bus,
		startedAt:  time.Now(),
	}
}

func (s *Server) Start(ctx context.Context) error {
	type boundServer struct {
		srv *http.Server
		ln  net.Listener
	}

	handler := s.routes()
	var servers []boundServer

	if s.listenAddr != "" {
		ln, err := net.Listen("tcp", s.listenAddr)
		if err != nil {
			return fmt.Errorf("listen tcp %s: %w", s.listenAddr, err)
		}
		servers = append(servers, boundServer{
			srv: &http.Server{
				Handler:           handler,
				ReadHeaderTimeout: 10 * time.Second,
				BaseContext:       func(net.Listener) context.Context { return ctx },
			},
			ln: ln,
		})
	}

	if s.unixSock != "" {
		if dir := filepath.Dir(s.unixSock); dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				for _, bs := range servers {
					_ = bs.ln.Close()
				}
				return fmt.Errorf("create unix socket dir: %w", err)
			}
		}
		if err := os.Remove(s.unixSock); err != nil && !errors.Is(err, os.ErrNotExist) {
			for _, bs := range servers {
				_ = bs.ln.Close()
			}
			return fmt.Errorf("remove stale unix socket: %w", err)
		}
		ln, err := net.Listen("unix", s.unixSock)
		if err != nil {
			for _, bs := range servers {
				_ = bs.ln.Close()
			}
			return fmt.Errorf("listen unix %s: %w", s.unixSock, err)
		}
		if err := os.Chmod(s.unixSock, 0o600); err != nil {
			_ = ln.Close()
			for _, bs := range servers {
				_ = bs.ln.Close()
			}
			return fmt.Errorf("chmod unix socket: %w", err)
		}
		servers = append(servers, boundServer{
			srv: &http.Server{
				Handler:           handler,
				ReadHeaderTimeout: 10 * time.Second,
				BaseContext:       func(net.Listener) context.Context { return ctx },
			},
			ln: ln,
		})
	}

	if len(servers) == 0 {
		<-ctx.Done()
		return nil
	}

	errCh := make(chan error, len(servers))
	var wg sync.WaitGroup
	for _, bs := range servers {
		wg.Add(1)
		go func(b boundServer) {
			defer wg.Done()
			if err := b.srv.Serve(b.ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errCh <- err
			}
		}(bs)
	}

	var serveErr error
	select {
	case <-ctx.Done():
	case err := <-errCh:
		serveErr = err
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, bs := range servers {
		_ = bs.srv.Shutdown(shutdownCtx)
	}
	wg.Wait()

	if s.unixSock != "" {
		_ = os.Remove(s.unixSock)
	}

	return serveErr
}

func (s *Server) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/health", methodOnly(http.MethodGet, s.handleHealth))
	mux.HandleFunc("/v1/status", methodOnly(http.MethodGet, s.handleStatus))
	mux.HandleFunc("/v1/targets", methodOnly(http.MethodGet, s.handleTargets))
	mux.HandleFunc("/v1/transfers", methodOnly(http.MethodGet, s.handleTransfers))
	mux.HandleFunc("/v1/retries", methodOnly(http.MethodGet, s.handleRetries))
	mux.HandleFunc("/v1/events", methodOnly(http.MethodGet, s.handleEvents))
	mux.HandleFunc("/v1/pause", methodOnly(http.MethodPost, s.handlePause))
	mux.HandleFunc("/v1/resume", methodOnly(http.MethodPost, s.handleResume))
	mux.HandleFunc("/v1/sync", methodOnly(http.MethodPost, s.handleSync))
	mux.HandleFunc("/v1/retries/flush", methodOnly(http.MethodPost, s.handleFlushRetries))
	return mux
}

func methodOnly(method string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != method {
			w.Header().Set("Allow", method)
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
			return
		}
		next(w, r)
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, map[string]string{"error": err.Error()})
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, HealthResponse{
		Status:        "ok",
		Version:       s.version,
		UptimeSeconds: int64(time.Since(s.startedAt).Seconds()),
	})
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	st, err := s.ctrl.Status(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleTargets(w http.ResponseWriter, r *http.Request) {
	targets, err := s.ctrl.Targets(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	if targets == nil {
		targets = []TargetStatus{}
	}
	writeJSON(w, http.StatusOK, targets)
}

func (s *Server) handleTransfers(w http.ResponseWriter, r *http.Request) {
	tr, err := s.ctrl.Transfers(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	if tr.Active == nil {
		tr.Active = []TransferItem{}
	}
	if tr.Recent == nil {
		tr.Recent = []state.ActivityRecord{}
	}
	writeJSON(w, http.StatusOK, tr)
}

func (s *Server) handleRetries(w http.ResponseWriter, r *http.Request) {
	retries, err := s.ctrl.Retries(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	if retries == nil {
		retries = []state.RetryRecord{}
	}
	writeJSON(w, http.StatusOK, retries)
}

func (s *Server) handlePause(w http.ResponseWriter, r *http.Request) {
	target := r.URL.Query().Get("target")
	s.ctrl.Pause(target)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleResume(w http.ResponseWriter, r *http.Request) {
	target := r.URL.Query().Get("target")
	s.ctrl.Resume(target)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleSync(w http.ResponseWriter, r *http.Request) {
	target := r.URL.Query().Get("target")
	if err := s.ctrl.TriggerSync(r.Context(), target); err != nil {
		msg := strings.ToLower(err.Error())
		if strings.Contains(msg, "not found") || strings.Contains(msg, "unknown target") {
			writeError(w, http.StatusNotFound, err)
			return
		}
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]bool{"ok": true})
}

func (s *Server) handleFlushRetries(w http.ResponseWriter, r *http.Request) {
	if err := s.ctrl.FlushRetries(r.Context()); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]bool{"ok": true})
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, errors.New("streaming unsupported"))
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	var ch <-chan events.Event
	if s.bus != nil {
		var unsub func()
		ch, unsub = s.bus.Subscribe()
		defer unsub()
	}

	ticker := time.NewTicker(sseKeepaliveInterval)
	defer ticker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case ev, ok := <-ch:
			if !ok {
				return
			}
			data, err := json.Marshal(ev)
			if err != nil {
				continue
			}
			if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Type, data); err != nil {
				return
			}
			flusher.Flush()
		case <-ticker.C:
			if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}
