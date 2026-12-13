// SPDX-License-Identifier: Apache-2.0
package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"
)

var ErrBusy = errors.New("model is in use")
var ErrStopped = errors.New("watchdog has stopped")
var ErrBackendIdentity = errors.New("backend identity does not match this startup")
var ErrUnknownModel = errors.New("unknown model")

type Snapshot struct {
	Status           string  `json:"status"`
	CurrentModel     string  `json:"current_model"`
	CurrentModelID   string  `json:"current_model_id"`
	CurrentModelPath string  `json:"current_model_path,omitempty"`
	BackendType      string  `json:"backend_type"`
	IsTranslation    bool    `json:"is_translation"`
	IdleTimeout      int     `json:"idle_timeout"`
	IdleRemaining    int     `json:"idle_remaining"`
	AutoSleepEnabled bool    `json:"auto_sleep_enabled"`
	ActiveRequests   int     `json:"active_requests"`
	RequestCount     uint64  `json:"request_count"`
	Models           []Model `json:"models"`
}

type Manager struct {
	cfg                        Config
	mu                         sync.Mutex
	gate                       chan struct{}
	changed                    chan struct{}
	ctx                        context.Context
	cancel                     context.CancelFunc
	models                     []Model
	current                    Model
	lastSaved                  savedModel
	modelsDirMtime             time.Time
	proc                       *child
	starting, ready, autoSleep bool
	lastActive                 time.Time
	active                     int
	requests                   uint64
	client                     *http.Client
	onStop                     func()
	start                      func(context.Context, Model) (*child, error)
	probe                      func(context.Context, Model) error
}

func dirModTime(path string) time.Time {
	if info, err := os.Stat(path); err == nil {
		return info.ModTime()
	}
	return time.Time{}
}

func modelPathPresent(path string) bool {
	if !filepath.IsAbs(path) {
		return true
	}
	_, err := os.Stat(path)
	return err == nil
}

func NewManager(c Config) (*Manager, error) {
	if err := validateConfig(c); err != nil {
		return nil, err
	}
	models, err := Discover(c)
	if err != nil {
		return nil, err
	}
	last, err := loadSelection(c.DataDir)
	if err != nil {
		return nil, fmt.Errorf("read last model: %w", err)
	}
	m := managerForModels(c, models, last.ID)
	// The saved path only disambiguates an existing catalog entry.
	if last.Path != "" {
		for _, model := range models {
			if model.ID == last.ID && model.Path == last.Path {
				m.current = model
				break
			}
		}
	}
	m.lastSaved = last
	return m, nil
}

func managerForModels(c Config, models []Model, last string) *Manager {
	ctx, cancel := context.WithCancel(context.Background())
	client := &http.Client{
		Timeout: 2 * time.Second,
		Transport: &http.Transport{
			Proxy:               nil,
			DisableKeepAlives:   false,
			MaxIdleConnsPerHost: 4,
			IdleConnTimeout:     30 * time.Second,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	m := &Manager{cfg: c, models: models, modelsDirMtime: dirModTime(c.ModelsDir), gate: make(chan struct{}, 1), changed: make(chan struct{}),
		ctx: ctx, cancel: cancel, autoSleep: true, lastActive: time.Now(), client: client}
	if model, ok := FindModel(models, last); last != "" && ok {
		m.current = model
	} else if len(models) > 0 {
		m.current = models[0]
	}
	m.start = func(ctx context.Context, model Model) (*child, error) { return startProcess(ctx, c, model) }
	m.probe = func(ctx context.Context, model Model) error {
		method := http.MethodGet
		var body io.Reader
		probeClient := *client
		if model.Type == "plamo-mlx" {
			// PFN's model list is served even when the tokenizer failed to load.
			method = http.MethodPost
			payload, err := json.Marshal(map[string]any{
				"model": model.Path, "max_tokens": 1, "temperature": 0,
				"messages":             []map[string]string{{"role": "user", "content": "Hello."}},
				"chat_template_kwargs": map[string]string{"target_lang": "ja"},
			})
			if err != nil {
				return err
			}
			body = bytes.NewReader(payload)
			probeClient.Timeout = 0 // Use the startup context while the model warms up.
		}
		request, err := http.NewRequestWithContext(ctx, method, fmt.Sprintf("http://127.0.0.1:%d%s", c.InternalPort, HealthPath(model)), body)
		if err != nil {
			return err
		}
		if body != nil {
			request.Header.Set("Content-Type", "application/json")
		}
		response, err := probeClient.Do(request)
		if err != nil {
			return err
		}
		defer response.Body.Close()
		if _, err := io.Copy(io.Discard, io.LimitReader(response.Body, 4096)); err != nil {
			return err
		}
		if response.StatusCode != http.StatusOK {
			return fmt.Errorf("backend health HTTP %d", response.StatusCode)
		}
		return nil
	}
	return m
}

// HasModel reports whether alias resolves to a known, still-present model without rescanning ModelsDir.
func (m *Manager) HasModel(alias string) bool {
	m.mu.Lock()
	current := m.current
	models := m.models
	mtime := m.modelsDirMtime
	m.mu.Unlock()
	if alias == "" || alias == "default" {
		if current.ID == "" {
			return false
		}
		if !filepath.IsAbs(current.Path) {
			return dirModTime(m.cfg.ModelsDir).Equal(mtime)
		}
		return modelPathPresent(current.Path)
	}
	model, ok := FindModel(models, alias)
	return ok && modelPathPresent(model.Path)
}

func (m *Manager) acquire(ctx context.Context, wait bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if m.ctx.Err() != nil {
		return ErrStopped
	}
	if wait {
		select {
		case m.gate <- struct{}{}:
		case <-ctx.Done():
			return ctx.Err()
		case <-m.ctx.Done():
			return ErrStopped
		}
	} else {
		select {
		case m.gate <- struct{}{}:
		default:
			return ErrBusy
		}
	}
	// Cancellation and gate availability can be selected simultaneously.
	if err := ctx.Err(); err != nil {
		m.release()
		return err
	}
	if m.ctx.Err() != nil {
		m.release()
		return ErrStopped
	}
	return nil
}

func (m *Manager) release() { <-m.gate }

// A nil alias requires an idle backend for lifecycle operations. A request
// can share the current backend up to its limit. Only releases can decrease
// active while we hold the gate, so capture the wakeup before checking capacity.
func (m *Manager) admit(ctx context.Context, wait bool, alias *string) error {
	for {
		if err := m.acquire(ctx, wait); err != nil {
			return err
		}
		m.mu.Lock()
		active, changed := m.active, m.changed
		m.mu.Unlock()
		if alias != nil {
			err := m.selectModel(*alias)
			if err == nil {
				return nil
			}
			if err != ErrBusy {
				m.release()
				return err
			}
		} else if active == 0 {
			return nil
		}
		m.release()
		if !wait {
			return ErrBusy
		}
		select {
		case <-m.ctx.Done():
			return ErrStopped
		case <-ctx.Done():
			return ctx.Err()
		case <-changed:
		}
	}
}

func modelConcurrency(model Model) int {
	if model.Type == "apple" || model.Type == "apple-api" {
		return 1
	}
	return 4
}

func (m *Manager) stopModel() error {
	m.mu.Lock()
	proc := m.proc
	onStop := m.onStop
	m.ready = false
	m.mu.Unlock()
	if proc != nil {
		if err := proc.stop(); err != nil {
			return err
		}
		m.mu.Lock()
		if m.proc == proc {
			m.proc = nil
		}
		m.mu.Unlock()
	}
	if m.client != nil {
		m.client.CloseIdleConnections()
	}
	if onStop != nil {
		onStop()
	}
	return nil
}

// wakeLocked is called only with the request gate held. All callers share the
// same startup and readiness check; a PID alone never makes a model ready.
func (m *Manager) wakeLocked(ctx context.Context) error {
	if m.ctx.Err() != nil {
		return ErrStopped
	}
	m.mu.Lock()
	model := m.current
	if m.ready && m.proc != nil {
		select {
		case <-m.proc.done:
			m.ready = false
		default:
			m.lastActive = time.Now()
			m.mu.Unlock()
			return nil
		}
	}
	if m.active > 0 {
		m.mu.Unlock()
		return errors.New("backend stopped during active requests")
	}
	m.starting = true
	m.mu.Unlock()
	defer func() { m.mu.Lock(); m.starting = false; m.mu.Unlock() }()
	if model.ID == "" {
		return errors.New("no available model")
	}
	timeout := m.cfg.StartupTimeout
	if model.Type == "apple" || model.Type == "apple-api" {
		timeout = min(timeout, 25*time.Second)
	}
	startup, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	stop := context.AfterFunc(m.ctx, cancel)
	defer stop()
	if err := m.stopModel(); err != nil {
		return err
	}
	proc, err := m.start(startup, model)
	if err != nil {
		return err
	}
	m.mu.Lock()
	m.proc = proc
	if m.ctx.Err() != nil {
		m.mu.Unlock()
		return errors.Join(ErrStopped, m.stopModel())
	}
	m.mu.Unlock()
	ticker := time.NewTicker(m.cfg.ProbeInterval)
	defer ticker.Stop()
	for {
		select {
		case <-proc.done:
			if model.Type == "apple" {
				invalidateFMVerified()
			}
			return errors.Join(fmt.Errorf("model exited before readiness: %v", proc.err), m.stopModel())
		case <-startup.Done():
			if model.Type == "apple" {
				invalidateFMVerified()
			}
			return errors.Join(startup.Err(), m.stopModel())
		case <-m.ctx.Done():
			return errors.Join(ErrStopped, m.stopModel())
		default:
		}
		probeError := m.probe(startup, model)
		if errors.Is(probeError, ErrBackendIdentity) {
			return errors.Join(probeError, m.stopModel())
		}
		if probeError == nil {
			m.mu.Lock()
			if m.ctx.Err() != nil || m.proc != proc {
				m.mu.Unlock()
				return ErrStopped
			}
			select {
			case <-proc.done:
				m.mu.Unlock()
				return errors.Join(errors.New("model exited at readiness"), m.stopModel())
			default:
			}
			m.ready, m.lastActive = true, time.Now()
			selection := savedModel{ID: model.ID}
			if filepath.IsAbs(model.Path) {
				selection.Path = model.Path
			}
			needSave := m.lastSaved != selection
			m.mu.Unlock()
			if needSave {
				if err := selection.save(m.cfg.DataDir); err != nil {
					return errors.Join(fmt.Errorf("save last model: %w", err), m.stopModel())
				}
				m.mu.Lock()
				m.lastSaved = selection
				m.mu.Unlock()
			}
			return nil
		}
		select {
		case <-ticker.C:
		case <-startup.Done():
		case <-m.ctx.Done():
		}
	}
}

func (m *Manager) Wake(ctx context.Context) error {
	queue, cancel := context.WithTimeout(ctx, m.cfg.QueueTimeout)
	defer cancel()
	if err := m.admit(queue, true, nil); err != nil {
		return err
	}
	defer m.release()
	return m.wakeLocked(ctx)
}

func (m *Manager) Sleep(ctx context.Context) error {
	if err := m.admit(ctx, false, nil); err != nil {
		return err
	}
	defer m.release()
	return m.stopModel()
}

func (m *Manager) selectModel(alias string) error {
	m.mu.Lock()
	current, models, active := m.current, m.models, m.active
	m.mu.Unlock()
	model := current
	if alias != "" && alias != "default" {
		var ok bool
		model, ok = FindModel(models, alias)
		if !ok {
			return fmt.Errorf("%w: %s", ErrUnknownModel, alias)
		}
	}
	if active >= modelConcurrency(current) {
		return ErrBusy
	}
	if model.ID != current.ID || model.Path != current.Path || model.Type != current.Type {
		if active > 0 {
			return ErrBusy
		}
		if err := m.stopModel(); err != nil {
			return err
		}
		m.mu.Lock()
		m.current = model
		m.mu.Unlock()
	}
	return nil
}

func (m *Manager) Switch(ctx context.Context, alias string) error {
	if err := m.admit(ctx, false, nil); err != nil {
		return err
	}
	defer m.release()
	if err := m.selectModel(alias); err != nil {
		return err
	}
	return m.wakeLocked(ctx)
}

// WithModel leases a model for the entire response, including SSE.
// Model switches and shutdown respect every lease.
// The callback must propagate ctx to its upstream HTTP request.
func (m *Manager) WithModel(ctx context.Context, alias string, send func(context.Context, Model) error) error {
	queue, cancelQueue := context.WithTimeout(ctx, m.cfg.QueueTimeout)
	defer cancelQueue()
	if err := m.admit(queue, true, &alias); err != nil {
		return err
	}
	if err := m.wakeLocked(queue); err != nil {
		m.release()
		return err
	}
	if err := queue.Err(); err != nil {
		m.release()
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(m.ctx, cancel)
	defer stop()
	defer cancel()
	m.mu.Lock()
	m.active++
	m.requests++
	model := m.current
	m.mu.Unlock()
	m.release()
	cancelQueue()
	defer func() {
		m.mu.Lock()
		m.active--
		m.lastActive = time.Now()
		close(m.changed)
		m.changed = make(chan struct{})
		m.mu.Unlock()
	}()
	return send(ctx, model)
}

func (m *Manager) SetAutoSleep(enabled *bool) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if enabled == nil {
		m.autoSleep = !m.autoSleep
	} else {
		m.autoSleep = *enabled
	}
	return m.autoSleep
}

func (m *Manager) Refresh() error {
	models, err := Discover(m.cfg)
	if err != nil {
		return err
	}
	mtime := dirModTime(m.cfg.ModelsDir)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.models = models
	m.modelsDirMtime = mtime
	// Refresh display keys even during a lease, without changing backend identity.
	var fallback Model
	for i, model := range models {
		if i == 0 || fallback.ID != m.current.ID && model.ID == m.current.ID {
			fallback = model
		}
		if model.ID == m.current.ID && model.Path == m.current.Path && model.Type == m.current.Type {
			m.current.SwitchKey = model.SwitchKey
			return nil
		}
	}
	if m.proc == nil && m.active == 0 && len(m.gate) == 0 {
		m.current = fallback
	} else if fallback.ID == m.current.ID {
		m.current.SwitchKey = m.current.Path
	}
	return nil
}

// CheckIdle is driven by the server's owned ticker; no hidden goroutine.
func (m *Manager) CheckIdle() error {
	if err := m.admit(context.Background(), false, nil); err != nil {
		if errors.Is(err, ErrBusy) || errors.Is(err, ErrStopped) {
			return nil
		}
		return err
	}
	defer m.release()
	m.mu.Lock()
	idle := m.autoSleep && m.ready && !m.starting && m.active == 0 &&
		m.current.IdleTimeout > 0 && time.Since(m.lastActive) >= time.Duration(m.current.IdleTimeout)*time.Second
	m.mu.Unlock()
	if idle {
		return m.stopModel()
	}
	return nil
}

func (m *Manager) Snapshot() Snapshot {
	s := m.snapshot()
	s.Models = append([]Model{}, s.Models...)
	return s
}

// snapshot borrows the immutable catalog. Refresh replaces the entire slice.
func (m *Manager) snapshot() Snapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := Snapshot{Status: "sleeping", CurrentModel: m.current.Name, CurrentModelID: m.current.ID, CurrentModelPath: m.current.SwitchKey,
		BackendType: m.current.Type, IsTranslation: m.current.IsTranslation, IdleTimeout: m.current.IdleTimeout,
		AutoSleepEnabled: m.autoSleep, ActiveRequests: m.active, RequestCount: m.requests,
		Models: m.models}
	alive := false
	if m.proc != nil {
		select {
		case <-m.proc.done:
		default:
			alive = true
		}
	}
	if m.starting {
		s.Status = "starting"
	} else if m.ready && alive {
		s.Status = "running"
		s.IdleRemaining = max(0, s.IdleTimeout-int(time.Since(m.lastActive).Seconds()))
	}
	return s
}

func (m *Manager) Stop() error {
	m.cancel() // Cancel both active upstream contexts and every queued request.
	err := m.stopModel()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for {
		select {
		case m.gate <- struct{}{}:
			m.mu.Lock()
			active, changed := m.active, m.changed
			m.mu.Unlock()
			if active == 0 {
				defer m.release()
				return errors.Join(err, m.stopModel())
			}
			m.release()
			select {
			case <-changed:
			case <-timer.C:
				return errors.Join(err, errors.New("active startup/request did not stop after cancellation"))
			}
		case <-timer.C:
			return errors.Join(err, errors.New("active startup/request did not stop after cancellation"))
		}
	}
}
