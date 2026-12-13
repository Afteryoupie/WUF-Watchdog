// SPDX-License-Identifier: Apache-2.0
//go:build windows

package setup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"wuf-translate/watchdog-go/internal/launch"
	"wuf-translate/watchdog-go/internal/winreg"
)

var winNativeHostKeys = []string{
	`Software\Google\Chrome\NativeMessagingHosts\` + launch.HostName,
	`Software\Microsoft\Edge\NativeMessagingHosts\` + launch.HostName,
}

func isPackagedDir(dir string) bool {
	for _, name := range []string{"app.exe", "native-host.exe", "watchdog.exe", "tray.exe", "launch.json"} {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil || !info.Mode().IsRegular() {
			return false
		}
	}
	return true
}

func expectedAutostartCommands(dir string) (primary, legacy string) {
	app := filepath.Join(dir, "app.exe")
	cfg := filepath.Join(dir, "launch.json")
	return `"` + app + `" --config "` + cfg + `" --quiet`, `"` + app + `" --quiet`
}

func manifestPayload(dir string) ([]byte, string, error) {
	nativeHost := filepath.Join(dir, "native-host.exe")
	manifestPath := filepath.Join(dir, launch.HostName+".json")
	body := map[string]any{
		"name":            launch.HostName,
		"description":     "WUF Watchdog native launcher",
		"path":            nativeHost,
		"type":            "stdio",
		"allowed_origins": []string{launch.ExtensionOrigin},
	}
	data, err := json.MarshalIndent(body, "", "  ")
	return data, manifestPath, err
}

func manifestMatches(manifestPath, nativeHost string) (exists bool, match bool, err error) {
	raw, err := os.ReadFile(manifestPath)
	if errors.Is(err, os.ErrNotExist) {
		return false, false, nil
	}
	if err != nil {
		return true, false, err
	}
	var parsed struct {
		Name string `json:"name"`
		Path string `json:"path"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return true, false, err
	}
	ok := parsed.Name == launch.HostName && strings.EqualFold(filepath.Clean(parsed.Path), filepath.Clean(nativeHost))
	return true, ok, nil
}

func ensureNativeHost(exePath string) error {
	dir := filepath.Dir(exePath)
	if !isPackagedDir(dir) {
		return nil
	}
	data, manifestPath, err := manifestPayload(dir)
	if err != nil {
		return err
	}
	nativeHost := filepath.Join(dir, "native-host.exe")
	exists, match, err := manifestMatches(manifestPath, nativeHost)
	if err != nil {
		return fmt.Errorf("refusing foreign manifest %s: %w", manifestPath, err)
	}
	if exists && !match {
		return fmt.Errorf("refusing foreign manifest: %s", manifestPath)
	}
	for _, key := range winNativeHostKeys {
		val, found, err := winreg.Read(key, "")
		if err != nil {
			return err
		}
		if found && !strings.EqualFold(filepath.Clean(val), filepath.Clean(manifestPath)) {
			return fmt.Errorf("refusing foreign registration: %s", key)
		}
	}
	if !exists {
		if err := os.WriteFile(manifestPath, data, 0644); err != nil {
			return err
		}
	}
	for _, key := range winNativeHostKeys {
		_, found, err := winreg.Read(key, "")
		if err != nil {
			return err
		}
		if !found {
			if err := winreg.Write(key, "", manifestPath); err != nil {
				return err
			}
		}
	}
	return nil
}

func setAutostart(exePath string, enabled bool) error {
	dir := filepath.Dir(exePath)
	if !isPackagedDir(dir) {
		return errors.New("autostart requires running from the packaged Watchdog directory")
	}
	primary, legacy := expectedAutostartCommands(dir)
	return winreg.SetLogin(winreg.RunKey, primary, legacy, enabled)
}

func uninstall(exePath string) error {
	dir := filepath.Dir(exePath)
	if !isPackagedDir(dir) {
		return errors.New("uninstall requires running from the packaged Watchdog directory")
	}
	manifestPath := filepath.Join(dir, launch.HostName+".json")
	for _, key := range winNativeHostKeys {
		val, found, err := winreg.Read(key, "")
		if err != nil {
			return err
		}
		if found && strings.EqualFold(filepath.Clean(val), filepath.Clean(manifestPath)) {
			if err := winreg.Delete(key, ""); err != nil {
				return err
			}
		}
	}
	primary, legacy := expectedAutostartCommands(dir)
	val, found, err := winreg.Read(winreg.RunKey, "WUFTranslate")
	if err != nil {
		return err
	}
	if found && (val == primary || val == legacy) {
		if err := winreg.Delete(winreg.RunKey, "WUFTranslate"); err != nil {
			return err
		}
	}
	return nil
}

func queryPlatformStatus(_ context.Context, exePath, _ string) Status {
	dir := filepath.Dir(exePath)
	if !isPackagedDir(dir) {
		return Status{
			NativeHost: "unsupported",
			Autostart:  "unsupported",
			FMStatus:   "not_applicable",
		}
	}
	manifestPath := filepath.Join(dir, launch.HostName+".json")
	nativeState := "installed"
	nativeDetail := ""
	allInstalled := true
	for _, key := range winNativeHostKeys {
		val, found, err := winreg.Read(key, "")
		if err != nil {
			nativeState = "foreign"
			nativeDetail = err.Error()
			allInstalled = false
			break
		}
		if found && !strings.EqualFold(filepath.Clean(val), filepath.Clean(manifestPath)) {
			nativeState = "foreign"
			nativeDetail = key
			allInstalled = false
			break
		}
		if !found {
			allInstalled = false
		}
	}
	if nativeState == "installed" && !allInstalled {
		nativeState = "not_installed"
	} else if nativeState == "installed" {
		exists, match, err := manifestMatches(manifestPath, filepath.Join(dir, "native-host.exe"))
		if err != nil || (exists && !match) {
			nativeState = "foreign"
			nativeDetail = manifestPath
		} else if !exists {
			nativeState = "not_installed"
		}
	}

	autostartState := "disabled"
	autostartDetail := ""
	primary, legacy := expectedAutostartCommands(dir)
	val, found, err := winreg.Read(winreg.RunKey, "WUFTranslate")
	if err != nil {
		autostartState = "foreign"
		autostartDetail = err.Error()
	} else if found {
		if val == primary || val == legacy {
			autostartState = "enabled"
		} else {
			autostartState = "foreign"
			autostartDetail = val
		}
	}

	return Status{
		NativeHost:       nativeState,
		NativeHostDetail: nativeDetail,
		Autostart:        autostartState,
		AutostartDetail:  autostartDetail,
		FMStatus:         "not_applicable",
	}
}
