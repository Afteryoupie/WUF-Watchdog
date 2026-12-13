// SPDX-License-Identifier: Apache-2.0
package tray

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"wuf-translate/watchdog-go/internal/core"
	"wuf-translate/watchdog-go/internal/launch"
	"wuf-translate/watchdog-go/internal/setup"
)

type Snapshot = core.Snapshot

func Compact(value string) string {
	characters := []rune(value)
	if len(characters) > 25 {
		value = string(characters[:14]) + "…" + string(characters[len(characters)-10:])
	}
	return value
}

func IconState(data *Snapshot) string {
	if data == nil {
		return "offline"
	}
	if data.Status == "starting" {
		return "starting"
	}
	if data.Status == "running" {
		if data.ActiveRequests > 0 {
			return "running"
		}
		return "ready"
	}
	return "sleeping"
}

func Countdown(data *Snapshot, elapsed time.Duration) string {
	if data == nil {
		return "尚未連線"
	}
	if data.Status == "starting" {
		return "載入中…"
	}
	if data.Status != "running" {
		return "休眠中"
	}
	if data.ActiveRequests > 0 {
		return "處理中…"
	}
	if !data.AutoSleepEnabled || data.IdleTimeout <= 0 {
		return "保持喚醒"
	}
	remaining := max(0, data.IdleRemaining-int(elapsed.Seconds()))
	return fmt.Sprintf("%02d:%02d", remaining/60, remaining%60)
}

type Client struct {
	BaseURL string
	HTTP    *http.Client
}

func NewClient(baseURL string) *Client {
	return &Client{BaseURL: strings.TrimSuffix(baseURL, "/"), HTTP: &http.Client{
		Transport:     &http.Transport{Proxy: nil, DisableKeepAlives: false, MaxIdleConnsPerHost: 2, IdleConnTimeout: 30 * time.Second},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func (c *Client) request(ctx context.Context, method, path string, body io.Reader, result any) (int, error) {
	timeout := 1500 * time.Millisecond
	if method == "POST" {
		timeout = 180 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+"/api/"+path, body)
	if err != nil {
		return 0, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if method == "GET" && resp.StatusCode != 200 {
		return 0, fmt.Errorf("%s HTTP %d", path, resp.StatusCode)
	}
	return resp.StatusCode, launch.ReadReply(resp.Body, 1<<20, result)
}

func (c *Client) Status(ctx context.Context) (*Snapshot, error) {
	var state Snapshot
	if _, err := c.request(ctx, "GET", "status", nil, &state); err != nil {
		return nil, err
	}
	if state.Status != "sleeping" && state.Status != "starting" && state.Status != "running" {
		return nil, errors.New("invalid Watchdog status")
	}
	return &state, nil
}

func (c *Client) Action(ctx context.Context, path string, query url.Values) error {
	var body io.Reader
	endpoint := path
	if path == "setup" && query.Has("action") {
		payload, err := json.Marshal(map[string]string{"action": query.Get("action")})
		if err != nil {
			return err
		}
		body = bytes.NewReader(payload)
	} else if len(query) > 0 {
		endpoint += "?" + query.Encode()
	}
	var result struct {
		Status  string `json:"status"`
		State   string `json:"state"`
		Message string `json:"message"`
		Error   struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	code, err := c.request(ctx, "POST", endpoint, body, &result)
	if err != nil {
		return err
	}
	success := result.Status == "ok" || path == "stop" && result.Status == "stopped"
	if code != 200 || !success {
		message := result.Error.Message
		if message == "" {
			message = result.Message
		}
		if message == "" {
			message = "操作未完成：" + result.State
		}
		return errors.New(message)
	}
	return nil
}

func (c *Client) Setup(ctx context.Context) (*setup.Status, error) {
	var st setup.Status
	if _, err := c.request(ctx, "GET", "setup", nil, &st); err != nil {
		return nil, err
	}
	return &st, nil
}
