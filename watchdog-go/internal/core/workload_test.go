// SPDX-License-Identifier: Apache-2.0
package core

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func BenchmarkWatchdog(b *testing.B) {
	html, err := os.ReadFile("../../../watchdog/templates/dashboard.html")
	if err != nil {
		b.Fatal(err)
	}
	c := Config{ModelsDir: b.TempDir()}
	for i := range 128 {
		if err := os.WriteFile(filepath.Join(c.ModelsDir, fmt.Sprintf("Model-%03d-%d.gguf", i, i%4)), nil, 0600); err != nil {
			b.Fatal(err)
		}
	}
	m := managerForModels(c, nil, "")
	a := NewAPI(m, string(html), 8080)
	defer a.Close()
	if err := m.Refresh(); err != nil {
		b.Fatal(err)
	}
	b.Run("lookup", func(b *testing.B) {
		for b.Loop() {
			if !m.HasModel("Model-127-3") {
				b.Fatal("missing")
			}
		}
	})
	b.Run("unchanged", func(b *testing.B) {
		r := httptest.NewRequest("GET", "http://127.0.0.1:8080/api/status", nil)
		full := httptest.NewRecorder()
		a.ServeHTTP(full, r)
		r.Header.Set("If-None-Match", full.Header().Get("ETag"))
		for b.Loop() {
			w := httptest.NewRecorder()
			a.ServeHTTP(w, r)
			if w.Code != 304 || w.Body.Len() != 0 {
				b.Fatal(w.Code)
			}
		}
		b.ReportMetric(float64(full.Body.Len()), "bytes-saved/op")
	})
	for _, path := range []string{"/status", "/api/status", "/health"} {
		b.Run(path, func(b *testing.B) {
			r := httptest.NewRequest("GET", "http://127.0.0.1:8080"+path, nil)
			for b.Loop() {
				w := httptest.NewRecorder()
				a.ServeHTTP(w, r)
				if w.Code != 200 {
					b.Fatal(w.Body.String())
				}
			}
		})
	}
}

func BenchmarkLocalTranslation(b *testing.B) {
	if os.Getenv("WUF_BENCH_FM") != "1" {
		b.Skip("requires local Apple system model")
	}
	c, err := DefaultConfig()
	if err != nil {
		b.Fatal(err)
	}
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		b.Fatal(err)
	}
	c.InternalPort = l.Addr().(*net.TCPAddr).Port
	l.Close()
	c.ModelsDir, c.DataDir, c.Binaries.AppleAPI = b.TempDir(), b.TempDir(), ""
	m, err := NewManager(c)
	if err != nil {
		b.Fatal(err)
	}
	a := NewAPI(m, "", 8080)
	defer a.Close()
	const message = `"messages":[{"role":"user","content":"Translate Hello into French. Reply with just the translation."}],"temperature":0}`
	const route = "/v1/chat/completions"
	send := func(b *testing.B, direct bool) {
		var code int
		var data []byte
		if direct {
			response, err := m.client.Post(fmt.Sprintf("http://127.0.0.1:%d%s", c.InternalPort, route), "application/json", strings.NewReader(`{"model":"system","stream":false,`+message))
			if err != nil {
				b.Fatal(err)
			}
			defer response.Body.Close()
			code = response.StatusCode
			data, err = io.ReadAll(response.Body)
			if err != nil {
				b.Fatal(err)
			}
		} else {
			r := httptest.NewRequest("POST", "http://127.0.0.1:8080"+route, strings.NewReader(`{"model":"default",`+message))
			r.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			a.ServeHTTP(w, r)
			code, data = w.Code, w.Body.Bytes()
		}
		if code != http.StatusOK || !strings.Contains(strings.ToLower(string(data)), "bonjour") {
			b.Fatal(code, string(data))
		}
	}
	send(b, false)
	for _, name := range []string{"direct", "watchdog"} {
		b.Run(name, func(b *testing.B) {
			direct := name == "direct"
			send(b, direct)
			for b.Loop() {
				send(b, direct)
			}
		})
	}
}

// BenchmarkWarmRouting includes presence validation and a full lease. Only
// the model process and upstream inference are replaced by an idle fake.
func BenchmarkWarmRouting(b *testing.B) {
	c := Config{ModelsDir: b.TempDir(), QueueTimeout: time.Second}
	models := make([]Model, 128)
	for i := range models {
		id := fmt.Sprintf("model-%03d", i)
		models[i] = Model{ID: id, Name: id, Type: "gguf", Path: filepath.Join(c.ModelsDir, id+".gguf")}
	}
	target := models[len(models)-1]
	if err := os.WriteFile(target.Path, nil, 0600); err != nil {
		b.Fatal(err)
	}
	m := managerForModels(c, models, target.ID)
	defer m.cancel()
	m.ready, m.proc = true, &child{done: make(chan struct{})}
	send := func(_ context.Context, model Model) error {
		if model != target {
			b.Fatal(model)
		}
		return nil
	}
	for b.Loop() {
		if !m.HasModel(target.ID) {
			b.Fatal("missing model")
		}
		if err := m.WithModel(context.Background(), target.ID, send); err != nil {
			b.Fatal(err)
		}
	}
}
