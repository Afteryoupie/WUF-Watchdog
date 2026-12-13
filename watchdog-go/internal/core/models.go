// SPDX-License-Identifier: Apache-2.0
package core

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
)

type Model struct {
	ID            string `json:"id"`
	SwitchKey     string `json:"switch_key,omitempty"`
	Name          string `json:"name"`
	Path          string `json:"path"`
	Type          string `json:"type"`
	IsTranslation bool   `json:"is_translation"`
	IdleTimeout   int    `json:"idle_timeout"`
}

func isFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func isTranslation(name string) bool {
	name = strings.ToLower(name)
	for _, marker := range []string{"qwen3vl", "mt", "translat"} {
		if strings.Contains(name, marker) {
			return true
		}
	}
	return false
}

func modelPriority(id string) int {
	id = strings.ToLower(id)
	switch {
	case strings.Contains(id, "qwen3vl"):
		return 0
	case strings.Contains(id, "hy-mt2") || strings.Contains(id, "translate"):
		return 1
	case strings.Contains(id, "ling"):
		return 2
	default:
		return 3
	}
}

// ReadDir already classifies ordinary files. Follow symlinks and Windows reparse points.
func entryMode(entry os.DirEntry, path string) (os.FileMode, error) {
	if mode := entry.Type(); mode&(os.ModeSymlink|os.ModeIrregular) == 0 {
		return mode, nil
	}
	info, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	return info.Mode(), nil
}

func Discover(c Config) ([]Model, error) {
	models := []Model{}
	add := func(id, path, kind string, translation bool) {
		models = append(models, Model{ID: id, Name: id, Path: path, Type: kind, IsTranslation: translation, IdleTimeout: int(c.IdleTimeout.Seconds())})
	}
	var apple Model
	if c.Platform == "darwin" {
		if isFile(c.Binaries.AppleAPI) {
			add("apple-intelligence-translation", "permissive", "apple-api", true)
		} else if isFile(c.Binaries.FM) {
			add("apple-intelligence-translation", "system", "apple", false)
		}
		if len(models) > 0 {
			models[0].Name = "Apple Foundation Models"
			apple = models[0]
		}
	}
	entries, err := os.ReadDir(c.ModelsDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return models, nil
		}
		return nil, err
	}
	root, err := filepath.Abs(c.ModelsDir)
	if err != nil {
		return nil, err
	}
	models = slices.Grow(models, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") || strings.Contains(strings.ToLower(name), "mmproj") {
			continue
		}
		path := filepath.Join(root, name)
		mode, err := entryMode(entry, path)
		if err != nil {
			return nil, err
		}
		if mode.IsDir() {
			if isFile(filepath.Join(path, "rl_agent_config.json")) {
				continue
			}
			children, err := os.ReadDir(path)
			if err != nil {
				return nil, err
			}
			weight := ""
			for _, child := range children {
				if !child.IsDir() && strings.EqualFold(filepath.Ext(child.Name()), ".gguf") &&
					!strings.Contains(strings.ToLower(child.Name()), "mmproj") {
					candidate := filepath.Join(path, child.Name())
					if mode, err := entryMode(child, candidate); err == nil && mode.IsRegular() {
						weight = candidate
						break
					}
				}
			}
			if weight != "" {
				add(name, weight, "gguf", isTranslation(name))
			} else if kind := mlxModelType(c, path); kind != "" {
				add(name, path, kind, kind == "plamo-mlx" || isTranslation(name))
			}
		} else if mode.IsRegular() && strings.EqualFold(filepath.Ext(name), ".gguf") {
			id := strings.TrimSuffix(name, filepath.Ext(name))
			add(id, path, "gguf", isTranslation(id))
		}
	}
	sort.SliceStable(models, func(i, j int) bool { return modelPriority(models[i].ID) < modelPriority(models[j].ID) })
	// Retain the public ID. Use paths for duplicate IDs and reserved aliases.
	seen := make(map[string]int, len(models))
	for i, m := range models {
		if m.ID == "default" || m.ID == apple.Name || m.ID == apple.Path {
			models[i].SwitchKey = m.Path
		} else if first, ok := seen[m.ID]; ok {
			models[first].SwitchKey = models[first].Path
			models[i].SwitchKey = m.Path
		} else {
			seen[m.ID] = i
		}
	}
	return models, nil
}

func FindModel(models []Model, alias string) (Model, bool) {
	for _, model := range models {
		if alias == model.ID || alias == model.Name || alias == model.Path {
			return model, true
		}
	}
	return Model{}, false
}

type savedModel struct {
	ID   string `json:"id"`
	Path string `json:"path,omitempty"`
}

func loadSelection(dataDir string) (savedModel, error) {
	var saved savedModel
	data, err := os.ReadFile(filepath.Join(dataDir, "last_model.json"))
	if errors.Is(err, os.ErrNotExist) {
		return saved, nil
	}
	if err != nil {
		return saved, err
	}
	err = json.Unmarshal(data, &saved)
	if saved.Path == "" {
		saved.ID = strings.TrimSpace(saved.ID)
	}
	return saved, err
}

func LoadLastModel(dataDir string) (string, error) {
	saved, err := loadSelection(dataDir)
	if err != nil {
		return "", err
	}
	return saved.ID, nil
}

func SaveLastModel(dataDir, id string) error { return savedModel{ID: id}.save(dataDir) }

func (saved savedModel) save(dataDir string) error {
	if err := os.MkdirAll(dataDir, 0700); err != nil {
		return err
	}
	data, err := json.Marshal(saved)
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(dataDir, ".last-model-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if _, err := file.Write(data); err != nil {
		file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), filepath.Join(dataDir, "last_model.json"))
}
