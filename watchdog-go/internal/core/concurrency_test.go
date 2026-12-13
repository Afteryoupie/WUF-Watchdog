// SPDX-License-Identifier: Apache-2.0
package core

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

func receiveStart(t *testing.T, started <-chan struct{}) {
	t.Helper()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("request did not enter inference")
	}
}

func TestModelConcurrencyLimit(t *testing.T) {
	for _, tc := range []struct {
		backend string
		limit   int
	}{
		{"apple-api", 1}, {"apple", 1}, {"gguf", 4},
		{"mlx", 4}, {"omlx", 4}, {"plamo-mlx", 4},
	} {
		t.Run(tc.backend, func(t *testing.T) {
			m := testManager(t)
			m.current.Type, m.models[0].Type = tc.backend, tc.backend
			var launches atomic.Int32
			start := m.start
			m.start = func(ctx context.Context, model Model) (*child, error) { launches.Add(1); return start(ctx, model) }
			started, finish := make(chan struct{}, tc.limit+1), make(chan struct{})
			defer close(finish)
			results := make(chan error, tc.limit+1)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			run := func(ctx context.Context, alias string) {
				results <- m.WithModel(ctx, alias, func(ctx context.Context, _ Model) error {
					started <- struct{}{}
					select {
					case <-finish:
						return nil
					case <-ctx.Done():
						return ctx.Err()
					}
				})
			}
			go run(ctx, "default")
			receiveStart(t, started)
			for i := 1; i < tc.limit; i++ {
				go run(context.Background(), m.models[0].Path)
				receiveStart(t, started)
			}
			if got := m.Snapshot().ActiveRequests; got != tc.limit {
				t.Fatalf("active=%d, want %d", got, tc.limit)
			}
			if got := launches.Load(); got != 1 {
				t.Fatalf("launched %d model processes", got)
			}
			if err := m.Sleep(context.Background()); !errors.Is(err, ErrBusy) {
				t.Fatalf("sleep interrupted inference: %v", err)
			}
			if err := m.Switch(context.Background(), "fixture"); !errors.Is(err, ErrBusy) {
				t.Fatalf("switch interrupted inference: %v", err)
			}
			go run(context.Background(), "")
			select {
			case <-started:
				t.Fatal("request bypassed concurrency limit")
			case <-time.After(30 * time.Millisecond):
			}
			cancel()
			if err := <-results; !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			receiveStart(t, started)
			if m.Snapshot().ActiveRequests != tc.limit {
				t.Fatal("cancel did not release exactly one slot")
			}
			if err := m.Stop(); err != nil {
				t.Fatal(err)
			}
			for i := 0; i < tc.limit; i++ {
				if err := <-results; !errors.Is(err, context.Canceled) {
					t.Fatal(err)
				}
			}
			if m.Snapshot().ActiveRequests != 0 {
				t.Fatal("shutdown left active leases")
			}
		})
	}
}

func TestQueuedCancellationAndModelSwitchWaitForAllResponses(t *testing.T) {
	m := testManager(t)
	fixture, ok := FindModel(m.models, "fixture")
	if !ok {
		t.Fatal("GGUF fixture is missing")
	}
	other := fixture
	other.ID, other.Path = "other", "/fixture/other.gguf"
	m.models = append(m.models, other)
	started := make(chan struct{}, 2)
	finish := []chan struct{}{make(chan struct{}), make(chan struct{})}
	results := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func(i int) {
			results <- m.WithModel(context.Background(), fixture.ID, func(ctx context.Context, _ Model) error {
				started <- struct{}{}
				select {
				case <-finish[i]:
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			})
		}(i)
	}
	receiveStart(t, started)
	receiveStart(t, started)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := m.WithModel(ctx, other.ID, func(context.Context, Model) error { t.Error("cancelled queued request entered inference"); return nil }); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	switched := make(chan error, 1)
	go func() {
		switched <- m.WithModel(context.Background(), other.ID, func(_ context.Context, model Model) error {
			if model.ID != other.ID {
				return errors.New("wrong model")
			}
			return nil
		})
	}()
	close(finish[0])
	if err := <-results; err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-switched:
		t.Fatalf("switched with one active response: %v", err)
	case <-time.After(30 * time.Millisecond):
	}
	close(finish[1])
	if err := <-results; err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-switched:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("model switch stuck")
	}
	if m.Snapshot().RequestCount != 3 {
		t.Fatal("queued cancellation counted as inference")
	}
}

// Enumerate every legal occupancy and all alias classes for the supported backends.
func TestAdmissionStateSpace(t *testing.T) {
	for _, backend := range []string{"apple", "apple-api", "gguf", "mlx", "omlx", "plamo-mlx"} {
		limit := 4
		if backend == "apple" || backend == "apple-api" {
			limit = 1
		}
		current := Model{ID: "one", Name: "One", Type: backend, Path: "first"}
		for _, other := range []Model{{ID: "two", Path: "second", Type: backend}, {ID: "one", Path: "second", Type: backend}, {ID: "one", Path: "first", Type: backend + "-replacement"}} {
			for active := 0; active <= limit; active++ {
				for _, alias := range []string{"", "default", "one", "One", "first", "second", "missing"} {
					models := []Model{current, other}
					if other.Path == current.Path {
						models = []Model{other}
					}
					m := &Manager{models: models, current: current, active: active}
					target := current
					unknown := alias == "missing" || alias == "second" && other.Path == "first" || alias == "One" && other.Path == "first"
					if alias == "second" || other.Path == "first" && (alias == "one" || alias == "first") {
						target = other
					}
					err := m.selectModel(alias)
					var want error
					if unknown {
						want = ErrUnknownModel
					} else if active == limit || active > 0 && target != current {
						want = ErrBusy
					}
					if want != nil {
						target = current
					}
					if !errors.Is(err, want) || m.current != target || m.active != active {
						t.Fatalf("backend=%s active=%d alias=%q other=%+v got=(%+v,%v) want=(%+v,%v)", backend, active, alias, other, m.current, err, target, want)
					}
				}
			}
		}
	}
}

// Cancel when select evaluates Done, after acquire's initial checks. Both the
// gate and cancellation are ready before select chooses a case.
type cancelAtSelect struct {
	context.Context
	cancel context.CancelFunc
}

func (c cancelAtSelect) Done() <-chan struct{} { c.cancel(); return c.Context.Done() }

func TestCancelledGateCannotChangeSelection(t *testing.T) {
	m := managerForModels(Config{}, []Model{{ID: "a"}, {ID: "b"}}, "")
	defer m.cancel()
	for range 64 {
		ctx, cancel := context.WithCancel(context.Background())
		alias := "b"
		err := m.admit(cancelAtSelect{ctx, cancel}, true, &alias)
		cancel()
		if err == nil {
			m.release()
		}
		if !errors.Is(err, context.Canceled) || m.current.ID != "a" || len(m.gate) != 0 {
			t.Fatalf("cancelled admission selected %q, err=%v", m.current.ID, err)
		}
	}
}

// Check closure of the finite admission model. A pending request may retry
// after any release. The scheduler and backend are outside this abstraction.
func TestAdmissionTransitionClosure(t *testing.T) {
	catalog := []Model{{ID: "a", Type: "apple"}, {ID: "b", Type: "gguf"}}
	type state struct {
		id     string
		active int
	}
	initial := state{"a", 0}
	pending := []state{initial}
	seen := map[state]bool{}
	limits := map[string]int{"a": 1, "b": 4}
	for len(pending) > 0 {
		s := pending[0]
		pending = pending[1:]
		if seen[s] {
			continue
		}
		seen[s] = true
		if s.active < 0 || s.active > limits[s.id] {
			t.Fatal("capacity violation", s)
		}
		if s.active > 0 {
			pending = append(pending, state{s.id, s.active - 1})
		}
		for _, op := range []string{"a", "b", "default", "idle", "cancel", "unknown"} {
			m := managerForModels(Config{}, catalog, s.id)
			m.active = s.active
			ctx, cancel := context.WithCancel(context.Background())
			alias := op
			target := &alias
			next := s
			var want error
			switch op {
			case "cancel":
				cancel()
				alias = "b"
				want = context.Canceled
			case "unknown":
				want = ErrUnknownModel
			case "idle":
				target = nil
				if s.active != 0 {
					want = ErrBusy
				}
			default:
				if alias == "default" {
					next.id = s.id
				} else {
					next.id = alias
				}
				if s.active > 0 && (s.id != next.id || s.active == limits[s.id]) {
					want = ErrBusy
					next = s
				} else {
					next.active++
				}
			}
			err := m.admit(ctx, false, target)
			cancel()
			m.cancel()
			if !errors.Is(err, want) || (len(m.gate) == 1) != (err == nil) {
				t.Fatalf("%v %s: err=%v want=%v gate=%d", s, op, err, want, len(m.gate))
			}
			if err == nil {
				if target != nil {
					m.active++
				}
				m.release()
			}
			actual := state{m.current.ID, m.active}
			if actual != next {
				t.Fatalf("%v %s: got %v want %v", s, op, actual, next)
			}
			pending = append(pending, actual)
		}
	}
	if len(seen) != 7 {
		t.Fatal("unreachable occupancy", seen)
	}
}
