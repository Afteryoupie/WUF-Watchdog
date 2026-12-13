// SPDX-License-Identifier: Apache-2.0
package core

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"wuf-translate/watchdog-go/internal/tooling"
)

func FuzzBrowserHeaders(f *testing.F) {
	f.Add("origin", "site")
	f.Add("Sec-Fetch-Mode", "cors")
	f.Fuzz(func(t *testing.T, k, v string) {
		h := http.Header{k: {v}, "Referer": {v}, "Origin": {v}, "sec-fetch-site": {v}}
		stripBrowserOriginHeaders(h)
		lower := strings.ToLower(k)
		want := lower != "origin" && lower != "referer" && !strings.HasPrefix(lower, "sec-fetch-")
		if _, ok := h[k]; ok != want || len(h) > 1 || (!want && len(h) != 0) {
			t.Fatal(h)
		}
	})
}

func FuzzRiva(f *testing.F) {
	f.Add("Hello", "French")
	f.Add("Translate this into Japanese: Hello", "Japanese")
	f.Fuzz(func(t *testing.T, text, target string) {
		msg := map[string]any{"role": "user", "content": text}
		p := map[string]any{"messages": []any{msg}}
		want := text
		if target != "" && !strings.HasPrefix(text, "Translate this into ") {
			want = "Translate this into " + target + ": " + text
		}
		for _, key := range []string{"target_language", "wuf_target_language", "shinkansen_target_language"} {
			p[key] = target
			AdaptPayload(p, Model{ID: "Riva-Translate"})
			if _, ok := p[key]; ok || msg["content"] != want {
				t.Fatal(p)
			}
		}
	})
}

func FuzzSystemAvailability(f *testing.F) {
	f.Add(true, false, "PCC unavailable")
	f.Fuzz(func(t *testing.T, system, pcc bool, detail string) {
		mark := map[bool]string{true: "✓", false: "✗"}
		line := mark[pcc] + " pcc " + strings.SplitN(detail, "\n", 2)[0]
		for _, output := range []string{line + "\n" + mark[system] + " system", mark[system] + " system\n" + line} {
			got, _ := tooling.FMAvailability([]byte(output), nil)
			if got != map[bool]string{true: "available", false: "unavailable"}[system] {
				t.Fatal(output, got)
			}
		}
	})
}

func TestHealthAllocationsIndependentOfCatalog(t *testing.T) {
	m := managerForModels(Config{}, make([]Model, 128), "")
	defer m.cancel()
	if got := testing.AllocsPerRun(100, func() { _ = m.snapshot() }); got != 0 {
		t.Fatalf("health allocated %v times", got)
	}
}

func FuzzDashboard(f *testing.F) {
	html, err := os.ReadFile("../../../watchdog/templates/dashboard.html")
	if err != nil {
		f.Fatal(err)
	}
	f.Add(uint16(8080), true)
	f.Add(uint16(8081), false)
	f.Fuzz(func(t *testing.T, port uint16, mac bool) {
		c := Config{ModelsDir: t.TempDir(), Platform: "windows"}
		if mac {
			c.Platform = "darwin"
		}
		writeFile(t, filepath.Join(c.ModelsDir, "__PUBLIC_PORT__.gguf"))
		a := NewAPI(managerForModels(c, nil, ""), string(html), int(port))
		defer a.Close()
		w := httptest.NewRecorder()
		a.ServeHTTP(w, httptest.NewRequest("GET", "/status", nil))
		body := w.Body.String()
		last := -1
		for _, label := range []string{fmt.Sprintf("127.0.0.1:%d/v1", port), "03 / Startup", "04 / System", "__PUBLIC_PORT__.gguf"} {
			pos := strings.Index(body, label)
			if pos <= last {
				t.Fatalf("missing or misplaced %q", label)
			}
			last = pos
		}
	})
}

func FuzzCatalog(f *testing.F) {
	f.Add([]byte{3, 0, 2, 1, 0}, true, true)
	f.Add([]byte{}, false, true)
	f.Fuzz(func(t *testing.T, choices []byte, api, fm bool) {
		if len(choices) > 24 {
			return
		}
		c := Config{ModelsDir: t.TempDir(), Platform: "darwin"}
		if api {
			c.Binaries.AppleAPI = writeFile(t, filepath.Join(t.TempDir(), "api"))
		}
		if fm {
			c.Binaries.FM = writeFile(t, filepath.Join(t.TempDir(), "fm"))
		}
		var want []string
		if api || fm {
			want = append(want, "apple-intelligence-translation")
		}
		for i, v := range choices {
			id := fmt.Sprintf("%02d-%s", i, []string{"Qwen3VL", "Translate", "Ling", "Other"}[v%4])
			writeFile(t, filepath.Join(c.ModelsDir, id+".gguf"))
			want = append(want, id)
		}
		sort.SliceStable(want, func(i, j int) bool { return modelPriority(want[i]) < modelPriority(want[j]) })
		got, err := Discover(c)
		if err != nil || got == nil || len(got) != len(want) {
			t.Fatal(got, err)
		}
		m := managerForModels(c, got, "removed")
		defer m.cancel()
		for i, id := range want {
			if got[i].ID != id {
				t.Fatal(got, want)
			}
			if i == 0 && m.current.ID != id {
				t.Fatal(m.current)
			}
			if id == "apple-intelligence-translation" && ((got[i].Type == "apple-api") != api) {
				t.Fatal(got[i])
			}
		}
	})
}

func FuzzManagementOrigin(f *testing.F) {
	f.Add(uint16(8080), uint16(8081), false)
	f.Add(uint16(80), uint16(80), true)
	f.Fuzz(func(t *testing.T, host, origin uint16, cross bool) {
		r := httptest.NewRequest("GET", fmt.Sprintf("http://localhost:%d/api/status", host), nil)
		r.Header.Set("Origin", fmt.Sprintf("http://localhost:%d", origin))
		if cross {
			r.Header.Set("Sec-Fetch-Site", "cross-site")
		}
		w := httptest.NewRecorder()
		w.Header().Set("Access-Control-Allow-Origin", "*")
		if validateManagementRequest(w, r, true) != (host == origin && !cross) || w.Header().Get("Access-Control-Allow-Origin") != "" {
			t.Fatal(w)
		}
	})
}

func FuzzFMCache(f *testing.F) {
	f.Add("fm", "other")
	f.Fuzz(func(t *testing.T, bin, other string) {
		defer invalidateFMVerified()
		markFMVerified(bin)
		if !isFMVerified(bin) || isFMVerified(other) != (bin == other) {
			t.Fatal("cache key mismatch")
		}
		invalidateFMVerified()
		if isFMVerified(bin) {
			t.Fatal("stale availability")
		}
	})
}

func TestSelectionAfterAliasReassignedDuringLease(t *testing.T) {
	m := managerForModels(Config{}, []Model{{ID: "first", Name: "shared"}}, "")
	defer m.cancel()
	m.active = 1
	m.models = []Model{{ID: "second", Name: "shared"}}
	if err := m.selectModel("shared"); err != ErrBusy || m.current.ID != "first" {
		t.Fatal(m.current, err)
	}
}

func FuzzJSONObject(f *testing.F) {
	f.Add(int64(9007199254740993), " ")
	f.Add(int64(0), "{}")
	f.Add(int64(-1), "\nnull")
	f.Fuzz(func(t *testing.T, n int64, suffix string) {
		if len(suffix) > 2048 {
			return
		}
		input := fmt.Sprintf(`{"seed":%d}`, n) + suffix
		r := httptest.NewRequest("POST", "/", strings.NewReader(input))
		obj, err := readObject(httptest.NewRecorder(), r, 1024)
		valid := len(input) <= 1024 && strings.Trim(suffix, " \t\r\n") == ""
		if (err == nil) != valid || valid && fmt.Sprint(obj["seed"]) != fmt.Sprint(n) {
			t.Fatal(n, obj, err)
		}
	})
}

func FuzzStatusRevalidation(f *testing.F) {
	f.Add([]byte{0, 1, 2, 3, 4, 5})
	f.Fuzz(func(t *testing.T, ops []byte) {
		if len(ops) > 24 {
			return
		}
		c := Config{ModelsDir: t.TempDir()}
		m := managerForModels(c, nil, "")
		a := NewAPI(m, "", 8080)
		defer a.Close()
		fetch := func(tag string) *httptest.ResponseRecorder {
			r := httptest.NewRequest("GET", "http://localhost/api/status", nil)
			if tag != "" {
				r.Header.Set("If-None-Match", tag)
			}
			w := httptest.NewRecorder()
			a.ServeHTTP(w, r)
			return w
		}
		last := fetch("")
		for _, op := range ops {
			switch op % 4 {
			case 1:
				m.SetAutoSleep(nil)
			case 2:
				writeFile(t, filepath.Join(c.ModelsDir, "test.gguf"))
			case 3:
				if err := os.Remove(filepath.Join(c.ModelsDir, "test.gguf")); err != nil && !os.IsNotExist(err) {
					t.Fatal(err)
				}
			}
			actual := fetch(last.Header().Get("ETag"))
			full := fetch("")
			if full.Code != 200 || full.Header().Get("ETag") == "" || actual.Header().Get("ETag") != full.Header().Get("ETag") {
				t.Fatal("missing or stale validator")
			}
			if full.Body.String() == last.Body.String() {
				if actual.Code != 304 || actual.Body.Len() != 0 {
					t.Fatal("unchanged payload transferred")
				}
			} else if actual.Code != 200 || actual.Body.String() != full.Body.String() {
				t.Fatal("update lost")
			}
			last = full
		}
	})
}
