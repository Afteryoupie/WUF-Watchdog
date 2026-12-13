// SPDX-License-Identifier: Apache-2.0
package core

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestDiscoveryFollowsOnlyRegularWeightLinks(t *testing.T) {
	c := Config{ModelsDir: t.TempDir()}
	target := writeFile(t, filepath.Join(t.TempDir(), "weights"))
	folder := filepath.Join(c.ModelsDir, "nested")
	good := writeFile(t, filepath.Join(folder, "z.gguf"))
	for link, dest := range map[string]string{
		filepath.Join(c.ModelsDir, "direct.gguf"): target,
		filepath.Join(folder, "a.gguf"):           t.TempDir(),
		filepath.Join(folder, "b.gguf"):           target + ".missing",
		filepath.Join(folder, "c.gguf"):           target,
	} {
		if err := os.Symlink(dest, link); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
	}
	check := func(want string) {
		t.Helper()
		models, err := Discover(c)
		if err != nil || len(models) != 2 || models[0].ID != "direct" || models[1].Path != want {
			t.Fatal(models, err, want)
		}
	}
	check(filepath.Join(folder, "c.gguf"))
	if err := os.Remove(filepath.Join(folder, "c.gguf")); err != nil {
		t.Fatal(err)
	}
	check(good)
}

func FuzzRefreshChanges(f *testing.F) {
	f.Add([]byte{0, 1, 2, 3, 4, 5, 6, 7, 0})
	f.Fuzz(func(t *testing.T, ops []byte) {
		if len(ops) > 32 {
			return
		}
		c := Config{ModelsDir: t.TempDir()}
		m := managerForModels(c, nil, "")
		defer m.cancel()
		names := []string{"plain.GGUF", "nested/weights.gguf", "nested/rl_agent_config.json", "nested/mmproj.gguf"}
		var present [4]bool
		for _, op := range ops {
			i := int(op % 4)
			path := filepath.Join(c.ModelsDir, names[i])
			if op&4 == 0 {
				writeFile(t, path)
				present[i] = true
			} else {
				if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
					t.Fatal(err)
				}
				present[i] = false
			}
			if err := m.Refresh(); err != nil {
				t.Fatal(err)
			}
			var want []string
			if present[1] && !present[2] {
				want = append(want, "nested")
			}
			if present[0] {
				want = append(want, "plain")
			}
			snapshot := m.Snapshot()
			got := snapshot.Models
			if len(got) == 0 && snapshot.CurrentModelID != "" || len(got) > 0 && !slices.Contains(got, m.current) {
				t.Fatalf("stale selection %q after %v", snapshot.CurrentModelID, ops)
			}
			if len(got) != len(want) {
				t.Fatal(ops, got, want)
			}
			for j, id := range want {
				if got[j].ID != id {
					t.Fatal(got, want)
				}
			}
		}
	})
}

func BenchmarkDiscover(b *testing.B) {
	for _, layout := range []string{"flat", "nested"} {
		b.Run(layout, func(b *testing.B) {
			c := Config{ModelsDir: b.TempDir()}
			for i := range 128 {
				path := filepath.Join(c.ModelsDir, fmt.Sprintf("Model-%03d", i))
				if layout == "nested" {
					if err := os.Mkdir(path, 0700); err != nil {
						b.Fatal(err)
					}
					path = filepath.Join(path, "weights")
				}
				if err := os.WriteFile(path+".gguf", nil, 0600); err != nil {
					b.Fatal(err)
				}
			}
			for b.Loop() {
				if models, err := Discover(c); err != nil || len(models) != 128 {
					b.Fatal(len(models), err)
				}
			}
		})
	}
}

func TestProjectorSkipsDirectoryLink(t *testing.T) {
	c := Config{ModelsDir: t.TempDir()}
	folder := filepath.Join(c.ModelsDir, "vision")
	model := Model{ID: "vision", Name: "vision", Type: "gguf", Path: writeFile(t, filepath.Join(folder, "weight.gguf"))}
	if err := os.Symlink(t.TempDir(), filepath.Join(folder, "a-mmproj.gguf")); err != nil {
		t.Skip(err)
	}
	good := writeFile(t, filepath.Join(folder, "z-mmproj.gguf"))
	if got := Projector(c, model); got != good {
		t.Fatal(got, good)
	}
}

func BenchmarkBackendCommand(b *testing.B) {
	exe, err := os.Executable()
	if err != nil {
		b.Fatal(err)
	}
	c := Config{Platform: "darwin", Binaries: Binaries{FM: exe, Llama: exe}, ModelsDir: b.TempDir(), VRAMMiB: 12224}
	for i := range 128 {
		if err := os.WriteFile(filepath.Join(c.ModelsDir, fmt.Sprintf("model-%03d.gguf", i)), nil, 0600); err != nil {
			b.Fatal(err)
		}
	}
	for _, name := range []string{"vision.gguf", "vision-mmproj.gguf"} {
		if err := os.WriteFile(filepath.Join(c.ModelsDir, name), nil, 0600); err != nil {
			b.Fatal(err)
		}
	}
	for _, m := range []Model{{Type: "gguf", ID: "vision", Name: "vision", Path: filepath.Join(c.ModelsDir, "vision.gguf")}, {Type: "apple", ID: "apple", Name: "Apple Foundation Models", Path: "system"}} {
		b.Run(m.Type, func(b *testing.B) {
			for b.Loop() {
				if _, err := Command(c, m); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func TestRefreshPreservesInUseSelection(t *testing.T) {
	c := Config{ModelsDir: t.TempDir()}
	old := Model{ID: "model", Path: filepath.Join(c.ModelsDir, "model.gguf"), Type: "gguf"}
	newPath := writeFile(t, filepath.Join(c.ModelsDir, "model", "new.gguf"))
	writeFile(t, filepath.Join(c.ModelsDir, "alpha.gguf"))
	m := managerForModels(c, []Model{old}, "")
	defer m.cancel()
	check := func(want string) {
		t.Helper()
		if err := m.Refresh(); err != nil || m.current.Path != want {
			t.Fatalf("got %q want %q err=%v", m.current.Path, want, err)
		}
	}
	m.gate <- struct{}{}
	check(old.Path)
	m.release()
	m.active = 1
	check(old.Path)
	m.active = 0
	m.proc = &child{done: make(chan struct{})}
	check(old.Path)
	m.proc = nil
	check(newPath)
}

func TestDuplicateModelRestart(t *testing.T) {
	c := testConfig(t)
	c.Platform = "windows"
	nested := writeFile(t, filepath.Join(c.ModelsDir, "same", "model.gguf"))
	flat := writeFile(t, filepath.Join(c.ModelsDir, "same.gguf"))
	m, err := NewManager(c)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Stop()
	m.start = func(context.Context, Model) (*child, error) { return helper(t, false), nil }
	m.probe = func(context.Context, Model) error { return nil }
	check := func(want string) {
		t.Helper()
		restarted, err := NewManager(c)
		if err != nil {
			t.Fatal(err)
		}
		defer restarted.Stop()
		if restarted.current.Path != want {
			t.Fatalf("restart selected %s, wanted %s", restarted.current.Path, want)
		}
		if id, err := LoadLastModel(c.DataDir); err != nil || id != "same" {
			t.Fatal(id, err)
		}
	}
	for _, path := range []string{nested, flat, nested} {
		if err := m.Switch(context.Background(), path); err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(m.Snapshot())
		if err != nil {
			t.Fatal(err)
		}
		var wire struct {
			ID   string `json:"current_model_id"`
			Path string `json:"current_model_path"`
		}
		if err := json.Unmarshal(raw, &wire); err != nil || wire.Path != path || wire.ID != "same" {
			t.Fatalf("ambiguous selection: %+v, %v", wire, err)
		}
		check(path)
	}
	if err := m.Sleep(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(nested); err != nil {
		t.Fatal(err)
	}
	check(flat)
}

func FuzzSavedSelection(f *testing.F) {
	f.Add("same", true)
	f.Add(" spaced ", true)
	f.Add("模型", false)
	f.Fuzz(func(t *testing.T, id string, present bool) {
		if id == "" || len(id) > 48 || !utf8.ValidString(id) || strings.ContainsAny(id, "/\\:\x00") || strings.HasPrefix(id, ".") || strings.Contains(strings.ToLower(id), "mmproj") {
			return
		}
		c := testConfig(t)
		c.Platform = "windows"
		id = "z" + id
		path := filepath.Join(c.ModelsDir, id+".gguf")
		if err := os.WriteFile(path, nil, 0600); err != nil {
			t.Skip(err)
		}
		saved := savedModel{ID: id, Path: path}
		if !present {
			saved.Path = filepath.Join(t.TempDir(), "unknown.gguf")
		}
		if err := saved.save(c.DataDir); err != nil {
			t.Fatal(err)
		}
		m, err := NewManager(c)
		if err != nil {
			t.Fatal(err)
		}
		defer m.Stop()
		if m.current.Path != path {
			t.Fatalf("unexpected selection: %q for %q", m.current.Path, id)
		}
	})
}

func TestRunningSelectionTracksNewDuplicate(t *testing.T) {
	c := Config{ModelsDir: t.TempDir()}
	flat := writeFile(t, filepath.Join(c.ModelsDir, "same.gguf"))
	m := managerForModels(c, nil, "")
	defer m.cancel()
	if err := m.Refresh(); err != nil {
		t.Fatal(err)
	}
	m.active = 1
	nested := writeFile(t, filepath.Join(c.ModelsDir, "same", "weights.gguf"))
	if err := m.Refresh(); err != nil {
		t.Fatal(err)
	}
	s := m.Snapshot()
	if s.CurrentModelPath != flat || len(s.Models) != 2 || s.Models[0].SwitchKey != nested || s.Models[1].SwitchKey != flat {
		t.Fatal("duplicate keys are inconsistent")
	}
	if err := os.Remove(nested); err != nil {
		t.Fatal(err)
	}
	if err := m.Refresh(); err != nil || m.Snapshot().CurrentModelPath != "" {
		t.Fatal("obsolete key", err)
	}
}

func TestCatalogSwitchKeyRoundTrip(t *testing.T) {
	for _, api := range []bool{false, true} {
		c := Config{Platform: "darwin", ModelsDir: t.TempDir()}
		c.Binaries.FM = writeFile(t, filepath.Join(t.TempDir(), "fm"))
		if api {
			c.Binaries.AppleAPI = c.Binaries.FM
		}
		for _, id := range []string{"default", "system", "permissive", "Apple Foundation Models", "apple-intelligence-translation"} {
			writeFile(t, filepath.Join(c.ModelsDir, id+".gguf"))
		}
		models, err := Discover(c)
		if err != nil || len(models) != 6 {
			t.Fatalf("catalog %v: %v", models, err)
		}
		m := managerForModels(c, models, "")
		defer m.cancel()
		for _, model := range models {
			key := model.SwitchKey
			if key == "" {
				key = model.ID
			}
			if err := m.selectModel(key); err != nil || m.current.Path != model.Path {
				t.Errorf("key %q selected %q, want %q: %v", key, m.current.Path, model.Path, err)
			}
		}
	}
}
