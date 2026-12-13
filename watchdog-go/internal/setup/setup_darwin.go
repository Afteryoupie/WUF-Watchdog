// SPDX-License-Identifier: Apache-2.0
//go:build darwin

package setup

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"wuf-translate/watchdog-go/internal/tooling"
)

func findAppBundle(exePath string) (string, bool) {
	if exePath == "" {
		return "", false
	}
	abs, err := filepath.Abs(exePath)
	if err != nil {
		return "", false
	}
	macosDir := filepath.Dir(abs)
	contentsDir := filepath.Dir(macosDir)
	appDir := filepath.Dir(contentsDir)
	if filepath.Base(macosDir) == "MacOS" && filepath.Base(contentsDir) == "Contents" && filepath.Ext(appDir) == ".app" {
		return appDir, true
	}
	return "", false
}

func ensureNativeHost(exePath string) error { return install(exePath, "install") }
func uninstall(exePath string) error        { return install(exePath, "uninstall") }
func setAutostart(exePath string, enabled bool) error {
	if enabled {
		return install(exePath, "enable-autostart")
	}
	return install(exePath, "disable-autostart")
}
func install(exePath, action string) error {
	app, ok := findAppBundle(exePath)
	if !ok {
		if action == "install" {
			return nil
		}
		if action != "uninstall" {
			action = "autostart"
		}
		return fmt.Errorf("%s requires running from WUF Watchdog.app", action)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	return tooling.InstallMac(action, app, home, func() error {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return tooling.Bootout(ctx)
	})
}

var fmStatusCache struct {
	mu      sync.Mutex
	bin     string
	status  string
	message string
	expires time.Time
}

func queryFM(ctx context.Context, fmBin string) (string, string) {
	if fmBin == "" {
		return "missing", ""
	}
	info, err := os.Stat(fmBin)
	if err != nil || !info.Mode().IsRegular() {
		return "missing", ""
	}
	now := time.Now()
	fmStatusCache.mu.Lock()
	if fmStatusCache.bin == fmBin && fmStatusCache.status == "available" && now.Before(fmStatusCache.expires) {
		status, msg := fmStatusCache.status, fmStatusCache.message
		fmStatusCache.mu.Unlock()
		return status, msg
	}
	fmStatusCache.mu.Unlock()

	fmCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(fmCtx, fmBin, "models").CombinedOutput()
	status, msg := tooling.FMAvailability(out, err)
	if status == "available" {
		fmStatusCache.mu.Lock()
		fmStatusCache.bin = fmBin
		fmStatusCache.status = "available"
		fmStatusCache.message = msg
		fmStatusCache.expires = time.Now().Add(30 * time.Second)
		fmStatusCache.mu.Unlock()
		return "available", msg
	}
	return status, msg
}

func queryPlatformStatus(ctx context.Context, exePath, fmBin string) Status {
	st := Status{NativeHost: "unsupported", Autostart: "unsupported"}
	st.FMStatus, st.FMMessage = queryFM(ctx, fmBin)
	app, ok := findAppBundle(exePath)
	if !ok {
		return st
	}
	home, err := os.UserHomeDir()
	if err != nil {
		st.NativeHostDetail = err.Error()
		return st
	}
	agent, manifests := tooling.MacRegistrationPaths(home)
	st.NativeHost, st.NativeHostDetail = registrationStatus(manifests, tooling.HostManifest(app), "installed", "not_installed")
	st.Autostart, st.AutostartDetail = registrationStatus([]string{agent}, tooling.LoginAgent(app), "enabled", "disabled")
	return st
}

func registrationStatus(paths []string, expected map[string]any, present, absent string) (string, string) {
	state := present
	for _, path := range paths {
		exists, match, err := tooling.Registration(path, expected)
		if err != nil {
			return "foreign", err.Error()
		}
		if exists && !match {
			return "foreign", path
		}
		if !exists {
			state = absent
		}
	}
	return state, ""
}
