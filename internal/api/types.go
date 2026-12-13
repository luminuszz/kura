package api

import (
	"context"
	"time"

	"github.com/daviribeiro/kura/internal/state"
)

type HealthResponse struct {
	Status        string `json:"status"`
	Version       string `json:"version"`
	UptimeSeconds int64  `json:"uptime_seconds"`
}

type StatusResponse struct {
	State         string `json:"state"`
	ActiveUploads int    `json:"active_uploads"`
	QueuedRetries int    `json:"queued_retries"`
	ErrorCount    int    `json:"error_count"`
	TotalFiles    int64  `json:"total_files"`
	TotalBytes    int64  `json:"total_bytes"`
	Paused        bool   `json:"paused"`
}

type TargetStatus struct {
	Name       string     `json:"name"`
	LocalPath  string     `json:"local_path"`
	Bucket     string     `json:"bucket"`
	State      string     `json:"state"`
	Paused     bool       `json:"paused"`
	FileCount  int64      `json:"file_count"`
	TotalBytes int64      `json:"total_bytes"`
	LastSyncAt *time.Time `json:"last_sync_at,omitempty"`
	LastError  string     `json:"last_error,omitempty"`
}

type TransferItem struct {
	Target           string    `json:"target"`
	RelPath          string    `json:"rel_path"`
	BytesTransferred int64     `json:"bytes_transferred"`
	TotalBytes       int64     `json:"total_bytes"`
	SpeedBps         int64     `json:"speed_bps"`
	Percent          float64   `json:"percent"`
	StartedAt        time.Time `json:"started_at"`
}

type TransfersResponse struct {
	Active []TransferItem         `json:"active"`
	Recent []state.ActivityRecord `json:"recent"`
}

type RetryItem = state.RetryRecord

type Controller interface {
	Status(ctx context.Context) (StatusResponse, error)
	Targets(ctx context.Context) ([]TargetStatus, error)
	Transfers(ctx context.Context) (TransfersResponse, error)
	Retries(ctx context.Context) ([]state.RetryRecord, error)
	Pause(target string)
	Resume(target string)
	TriggerSync(ctx context.Context, target string) error
	FlushRetries(ctx context.Context) error
}
