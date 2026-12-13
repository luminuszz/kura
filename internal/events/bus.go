package events

import (
	"sync"
	"time"
)

type EventType string

const (
	EventTransferStarted   EventType = "transfer.started"
	EventTransferProgress  EventType = "transfer.progress"
	EventTransferCompleted EventType = "transfer.completed"
	EventTransferFailed    EventType = "transfer.failed"
	EventTargetState       EventType = "target.state"
	EventDaemonState       EventType = "daemon.state"
)

type Event struct {
	Type             EventType `json:"type"`
	Target           string    `json:"target,omitempty"`
	RelPath          string    `json:"rel_path,omitempty"`
	BytesTransferred int64     `json:"bytes_transferred,omitempty"`
	TotalBytes       int64     `json:"total_bytes,omitempty"`
	SpeedBps         int64     `json:"speed_bps,omitempty"`
	State            string    `json:"state,omitempty"`
	Error            string    `json:"error,omitempty"`
	Timestamp        time.Time `json:"timestamp"`
}

// Bus is a thread-safe non-blocking pub/sub event bus for daemon and transfer events.
type Bus struct {
	mu   sync.RWMutex
	subs map[uint64]chan Event
	next uint64
}

func NewBus() *Bus {
	return &Bus{
		subs: make(map[uint64]chan Event),
	}
}

// Subscribe registers a buffered event channel and returns an unsubscribe function.
func (b *Bus) Subscribe() (<-chan Event, func()) {
	ch := make(chan Event, 128)
	b.mu.Lock()
	id := b.next
	b.next++
	b.subs[id] = ch
	b.mu.Unlock()

	return ch, func() {
		b.mu.Lock()
		if sub, ok := b.subs[id]; ok {
			delete(b.subs, id)
			close(sub)
		}
		b.mu.Unlock()
	}
}

// Publish sends an event to all subscribers without blocking slow consumers.
func (b *Bus) Publish(ev Event) {
	if ev.Timestamp.IsZero() {
		ev.Timestamp = time.Now().UTC()
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	for _, ch := range b.subs {
		select {
		case ch <- ev:
		default:
			// Drop if subscriber buffer is full to avoid stalling sync workers.
		}
	}
}
