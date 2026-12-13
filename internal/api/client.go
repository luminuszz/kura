package api

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/daviribeiro/kura/internal/events"
	"github.com/daviribeiro/kura/internal/state"
)

type Client struct {
	baseURL    string
	httpClient *http.Client
}

func NewClient(baseURL, unixSock string) *Client {
	if unixSock != "" {
		useUnix := baseURL == ""
		if !useUnix {
			if conn, err := net.DialTimeout("unix", unixSock, 500*time.Millisecond); err == nil {
				_ = conn.Close()
				useUnix = true
			}
		}
		if useUnix {
			return &Client{
				baseURL: "http://unix",
				httpClient: &http.Client{
					Transport: &http.Transport{
						DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
							return (&net.Dialer{}).DialContext(ctx, "unix", unixSock)
						},
					},
				},
			}
		}
	}

	return &Client{
		baseURL:    strings.TrimRight(baseURL, "/"),
		httpClient: &http.Client{},
	}
}

func (c *Client) Health(ctx context.Context) (HealthResponse, error) {
	var out HealthResponse
	err := c.doJSON(ctx, http.MethodGet, "/v1/health", &out)
	return out, err
}

func (c *Client) Status(ctx context.Context) (StatusResponse, error) {
	var out StatusResponse
	err := c.doJSON(ctx, http.MethodGet, "/v1/status", &out)
	return out, err
}

func (c *Client) Targets(ctx context.Context) ([]TargetStatus, error) {
	var out []TargetStatus
	err := c.doJSON(ctx, http.MethodGet, "/v1/targets", &out)
	return out, err
}

func (c *Client) Transfers(ctx context.Context) (TransfersResponse, error) {
	var out TransfersResponse
	err := c.doJSON(ctx, http.MethodGet, "/v1/transfers", &out)
	return out, err
}

func (c *Client) Retries(ctx context.Context) ([]state.RetryRecord, error) {
	var out []state.RetryRecord
	err := c.doJSON(ctx, http.MethodGet, "/v1/retries", &out)
	return out, err
}

func (c *Client) Pause(ctx context.Context, target string) error {
	return c.doJSON(ctx, http.MethodPost, withTarget("/v1/pause", target), nil)
}

func (c *Client) Resume(ctx context.Context, target string) error {
	return c.doJSON(ctx, http.MethodPost, withTarget("/v1/resume", target), nil)
}

func (c *Client) TriggerSync(ctx context.Context, target string) error {
	return c.doJSON(ctx, http.MethodPost, withTarget("/v1/sync", target), nil)
}

func (c *Client) FlushRetries(ctx context.Context) error {
	return c.doJSON(ctx, http.MethodPost, "/v1/retries/flush", nil)
}

func (c *Client) SubscribeEvents(ctx context.Context) (<-chan events.Event, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/v1/events", nil)
	if err != nil {
		return nil, fmt.Errorf("create events request: %w", err)
	}
	req.Header.Set("Accept", "text/event-stream")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("connect events stream: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		return nil, fmt.Errorf("events stream status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	ch := make(chan events.Event, 64)
	go func() {
		defer close(ch)
		defer resp.Body.Close()

		scanner := bufio.NewScanner(resp.Body)
		var dataLines []string

		for scanner.Scan() {
			line := scanner.Text()
			if line == "" {
				if len(dataLines) > 0 {
					payload := strings.Join(dataLines, "\n")
					dataLines = dataLines[:0]
					var ev events.Event
					if err := json.Unmarshal([]byte(payload), &ev); err == nil {
						select {
						case ch <- ev:
						case <-ctx.Done():
							return
						}
					}
				}
				continue
			}
			if strings.HasPrefix(line, ":") {
				continue
			}
			if after, ok := strings.CutPrefix(line, "data:"); ok {
				dataLines = append(dataLines, strings.TrimPrefix(after, " "))
			}
		}
	}()

	return ch, nil
}

func (c *Client) doJSON(ctx context.Context, method, path string, dst any) error {
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, nil)
	if err != nil {
		return fmt.Errorf("create request %s %s: %w", method, path, err)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, path, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("%s %s: status %d: %s", method, path, resp.StatusCode, strings.TrimSpace(string(body)))
	}

	if dst != nil {
		if err := json.NewDecoder(resp.Body).Decode(dst); err != nil {
			return fmt.Errorf("decode %s %s response: %w", method, path, err)
		}
	}
	return nil
}

func withTarget(path, target string) string {
	if target == "" {
		return path
	}
	return path + "?target=" + url.QueryEscape(target)
}
