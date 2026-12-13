package tui

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/charmbracelet/bubbles/progress"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/daviribeiro/kura/internal/api"
	"github.com/daviribeiro/kura/internal/events"
	"github.com/daviribeiro/kura/internal/state"
)

const (
	tabCount      = 4
	maxRecentRows = 100
	reconnectWait = 3 * time.Second
	requestWait   = 5 * time.Second
)

// Tab identifies one of the four dashboard views.
type Tab int

const (
	TabUploads Tab = iota
	TabTargets
	TabRetries
	TabActivity
)

// SnapshotMsg carries an initial or refreshed state snapshot from the daemon API.
type SnapshotMsg struct {
	Status    api.StatusResponse
	Targets   []api.TargetStatus
	Transfers api.TransfersResponse
	Retries   []state.RetryRecord
	Err       error
}

// EventMsg wraps a live SSE event from the daemon.
type EventMsg struct {
	Event events.Event
}

// StreamErrMsg reports a broken or failed SSE connection.
type StreamErrMsg struct {
	Err error
}

// ActionResultMsg reports the outcome of a user-triggered daemon command.
type ActionResultMsg struct {
	Action string
	Err    error
}

type streamConnectedMsg struct {
	ch <-chan events.Event
}

type reconnectMsg struct{}

type streamHandle struct {
	mu     sync.Mutex
	cancel context.CancelFunc
}

func (s *streamHandle) set(cancel context.CancelFunc) {
	s.mu.Lock()
	s.cancel = cancel
	s.mu.Unlock()
}

func (s *streamHandle) cancelActive() {
	s.mu.Lock()
	cancel := s.cancel
	s.cancel = nil
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// Model is the Bubble Tea state model for the Kura dashboard.
type Model struct {
	client *api.Client
	ctx    context.Context
	cancel context.CancelFunc
	stream *streamHandle

	width  int
	height int

	activeTab Tab
	progress  progress.Model

	connected    bool
	reconnecting bool
	connErr      string
	notice       string

	status  api.StatusResponse
	targets []api.TargetStatus
	active  []api.TransferItem
	recent  []state.ActivityRecord
	retries []state.RetryRecord

	eventCh <-chan events.Event
}

// Run starts the interactive Bubble Tea dashboard.
func Run(client *api.Client) error {
	m := NewModel(client)
	defer m.Close()
	_, err := tea.NewProgram(m, tea.WithAltScreen()).Run()
	return err
}

// NewModel constructs a dashboard Model backed by client.
func NewModel(client *api.Client) Model {
	ctx, cancel := context.WithCancel(context.Background())
	prog := progress.New(
		progress.WithDefaultGradient(),
		progress.WithWidth(28),
	)
	return Model{
		client:   client,
		ctx:      ctx,
		cancel:   cancel,
		stream:   &streamHandle{},
		progress: prog,
		status:   api.StatusResponse{State: "disconnected"},
	}
}

// Close cancels any active SSE stream and the model's root context.
func (m Model) Close() {
	m.cancelStream()
	if m.cancel != nil {
		m.cancel()
	}
}

func (m Model) cancelStream() {
	if m.stream != nil {
		m.stream.cancelActive()
	}
}

func (m Model) startStreamCmd() tea.Cmd {
	if m.client == nil {
		return nil
	}
	m.cancelStream()
	parent := m.ctx
	if parent == nil {
		parent = context.Background()
	}
	if m.stream == nil {
		return subscribeEventsCmd(parent, m.client)
	}
	streamCtx, streamCancel := context.WithCancel(parent)
	m.stream.set(streamCancel)
	return subscribeEventsCmd(streamCtx, m.client)
}

// ActiveTab returns the currently selected tab.
func (m Model) ActiveTab() Tab {
	return m.activeTab
}

// Init fetches the initial snapshot and opens the SSE stream.
func (m Model) Init() tea.Cmd {
	return tea.Batch(
		fetchSnapshotCmd(m.client),
		m.startStreamCmd(),
	)
}

// Update handles terminal events, daemon snapshots, SSE updates, and action results.
func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		return m, nil

	case tea.KeyMsg:
		switch msg.Type {
		case tea.KeyCtrlC:
			m.Close()
			return m, tea.Quit
		case tea.KeyTab:
			m.activeTab = (m.activeTab + 1) % tabCount
			return m, nil
		case tea.KeyShiftTab:
			m.activeTab = (m.activeTab - 1 + tabCount) % tabCount
			return m, nil
		}

		switch msg.String() {
		case "q":
			m.Close()
			return m, tea.Quit
		case "1":
			m.activeTab = TabUploads
			return m, nil
		case "2":
			m.activeTab = TabTargets
			return m, nil
		case "3":
			m.activeTab = TabRetries
			return m, nil
		case "4":
			m.activeTab = TabActivity
			return m, nil
		case "p":
			if m.status.Paused {
				return m, actionCmd("resume", func(ctx context.Context) error {
					return m.client.Resume(ctx, "")
				}, m.client)
			}
			return m, actionCmd("pause", func(ctx context.Context) error {
				return m.client.Pause(ctx, "")
			}, m.client)
		case "s":
			return m, actionCmd("sync", func(ctx context.Context) error {
				return m.client.TriggerSync(ctx, "")
			}, m.client)
		case "r":
			return m, actionCmd("flush retries", func(ctx context.Context) error {
				return m.client.FlushRetries(ctx)
			}, m.client)
		}

	case SnapshotMsg:
		if msg.Err != nil {
			m.connected = false
			m.connErr = msg.Err.Error()
			m.status.State = "disconnected"
			return m, m.scheduleReconnect()
		}
		m.connected = true
		m.reconnecting = false
		m.connErr = ""
		m.status = msg.Status
		m.targets = msg.Targets
		m.active = msg.Transfers.Active
		m.recent = msg.Transfers.Recent
		m.retries = msg.Retries
		return m, nil

	case streamConnectedMsg:
		m.connected = true
		m.reconnecting = false
		m.connErr = ""
		m.eventCh = msg.ch
		return m, waitForEventCmd(m.eventCh)

	case EventMsg:
		m.applyEvent(msg.Event)
		if m.eventCh != nil {
			return m, waitForEventCmd(m.eventCh)
		}
		return m, nil

	case StreamErrMsg:
		m.connected = false
		m.eventCh = nil
		m.cancelStream()
		if msg.Err != nil {
			m.connErr = msg.Err.Error()
		}
		m.status.State = "disconnected"
		return m, m.scheduleReconnect()

	case reconnectMsg:
		m.reconnecting = false
		return m, tea.Batch(
			fetchSnapshotCmd(m.client),
			m.startStreamCmd(),
		)

	case ActionResultMsg:
		if msg.Err != nil {
			m.notice = fmt.Sprintf("%s failed: %v", msg.Action, msg.Err)
			return m, nil
		}
		m.notice = fmt.Sprintf("%s triggered", msg.Action)
		return m, fetchSnapshotCmd(m.client)
	}

	return m, nil
}

func (m *Model) scheduleReconnect() tea.Cmd {
	if m.reconnecting || m.client == nil {
		return nil
	}
	m.reconnecting = true
	return tea.Tick(reconnectWait, func(time.Time) tea.Msg {
		return reconnectMsg{}
	})
}

func (m *Model) applyEvent(ev events.Event) {
	ts := ev.Timestamp
	if ts.IsZero() {
		ts = time.Now().UTC()
	}

	switch ev.Type {
	case events.EventTransferStarted:
		idx := m.findActive(ev.Target, ev.RelPath)
		item := api.TransferItem{
			Target:     ev.Target,
			RelPath:    ev.RelPath,
			TotalBytes: ev.TotalBytes,
			StartedAt:  ts,
		}
		if idx >= 0 {
			m.active[idx] = item
		} else {
			m.active = append(m.active, item)
		}
		m.status.ActiveUploads = len(m.active)

	case events.EventTransferProgress:
		pct := 0.0
		if ev.TotalBytes > 0 {
			pct = float64(ev.BytesTransferred) * 100 / float64(ev.TotalBytes)
			if pct > 100 {
				pct = 100
			}
		}
		idx := m.findActive(ev.Target, ev.RelPath)
		if idx >= 0 {
			m.active[idx].BytesTransferred = ev.BytesTransferred
			if ev.TotalBytes > 0 {
				m.active[idx].TotalBytes = ev.TotalBytes
			}
			m.active[idx].SpeedBps = ev.SpeedBps
			m.active[idx].Percent = pct
		} else {
			m.active = append(m.active, api.TransferItem{
				Target:           ev.Target,
				RelPath:          ev.RelPath,
				BytesTransferred: ev.BytesTransferred,
				TotalBytes:       ev.TotalBytes,
				SpeedBps:         ev.SpeedBps,
				Percent:          pct,
				StartedAt:        ts,
			})
		}
		m.status.ActiveUploads = len(m.active)

	case events.EventTransferCompleted:
		m.removeActive(ev.Target, ev.RelPath)
		m.prependActivity(state.ActivityRecord{
			Target:    ev.Target,
			RelPath:   ev.RelPath,
			Op:        "upload",
			Status:    "completed",
			Size:      ev.TotalBytes,
			CreatedAt: ts,
		})
		m.status.ActiveUploads = len(m.active)

	case events.EventTransferFailed:
		m.removeActive(ev.Target, ev.RelPath)
		m.prependActivity(state.ActivityRecord{
			Target:    ev.Target,
			RelPath:   ev.RelPath,
			Op:        "upload",
			Status:    "failed",
			Size:      ev.TotalBytes,
			Error:     ev.Error,
			CreatedAt: ts,
		})
		m.status.ActiveUploads = len(m.active)
		m.status.ErrorCount++

	case events.EventDaemonState:
		m.status.State = ev.State
		m.status.Paused = ev.State == "paused"

	case events.EventTargetState:
		for i := range m.targets {
			if m.targets[i].Name == ev.Target {
				m.targets[i].State = ev.State
				m.targets[i].Paused = ev.State == "paused"
				m.targets[i].LastError = ev.Error
				break
			}
		}
	}
}

func (m *Model) findActive(target, relPath string) int {
	for i := range m.active {
		if m.active[i].Target == target && m.active[i].RelPath == relPath {
			return i
		}
	}
	return -1
}

func (m *Model) removeActive(target, relPath string) {
	idx := m.findActive(target, relPath)
	if idx < 0 {
		return
	}
	m.active = append(m.active[:idx], m.active[idx+1:]...)
}

func (m *Model) prependActivity(rec state.ActivityRecord) {
	m.recent = append([]state.ActivityRecord{rec}, m.recent...)
	if len(m.recent) > maxRecentRows {
		m.recent = m.recent[:maxRecentRows]
	}
}

func fetchSnapshotCmd(client *api.Client) tea.Cmd {
	if client == nil {
		return nil
	}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), requestWait)
		defer cancel()

		status, err := client.Status(ctx)
		if err != nil {
			return SnapshotMsg{Err: err}
		}
		targets, err := client.Targets(ctx)
		if err != nil {
			return SnapshotMsg{Err: err}
		}
		transfers, err := client.Transfers(ctx)
		if err != nil {
			return SnapshotMsg{Err: err}
		}
		retries, err := client.Retries(ctx)
		if err != nil {
			return SnapshotMsg{Err: err}
		}
		return SnapshotMsg{
			Status:    status,
			Targets:   targets,
			Transfers: transfers,
			Retries:   retries,
		}
	}
}

func subscribeEventsCmd(ctx context.Context, client *api.Client) tea.Cmd {
	if client == nil {
		return nil
	}
	return func() tea.Msg {
		ch, err := client.SubscribeEvents(ctx)
		if err != nil {
			return StreamErrMsg{Err: err}
		}
		return streamConnectedMsg{ch: ch}
	}
}

func waitForEventCmd(ch <-chan events.Event) tea.Cmd {
	return func() tea.Msg {
		ev, ok := <-ch
		if !ok {
			return StreamErrMsg{Err: fmt.Errorf("event stream closed")}
		}
		return EventMsg{Event: ev}
	}
}

func actionCmd(name string, fn func(context.Context) error, client *api.Client) tea.Cmd {
	if client == nil {
		return func() tea.Msg {
			return ActionResultMsg{Action: name, Err: fmt.Errorf("no client configured")}
		}
	}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), requestWait)
		defer cancel()
		return ActionResultMsg{Action: name, Err: fn(ctx)}
	}
}
