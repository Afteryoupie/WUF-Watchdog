// SPDX-License-Identifier: Apache-2.0
//go:build darwin

package setup

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"wuf-translate/watchdog-go/internal/tooling"
)

func TestFindAppBundle(t *testing.T) {
	cases := []struct {
		exe  string
		want string
		ok   bool
	}{
		{"/Users/test/Applications/WUF Watchdog.app/Contents/MacOS/watchdog", "/Users/test/Applications/WUF Watchdog.app", true},
		{"/Users/test/Applications/WUF Watchdog.app/Contents/MacOS/app", "/Users/test/Applications/WUF Watchdog.app", true},
		{"/tmp/watchdog", "", false},
		{"", "", false},
	}
	for _, tc := range cases {
		got, ok := findAppBundle(tc.exe)
		if ok != tc.ok || got != tc.want {
			t.Fatalf("findAppBundle(%q) = (%q, %v), want (%q, %v)", tc.exe, got, ok, tc.want, tc.ok)
		}
	}
}

func TestDarwinSetupLifecycle(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	app := filepath.Join(home, "Applications", "WUF Watchdog.app")
	macos := filepath.Join(app, "Contents", "MacOS")
	if err := os.MkdirAll(macos, 0755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"app", "native-host", "tray", "watchdog"} {
		if err := os.WriteFile(filepath.Join(macos, name), []byte("#!/bin/sh\n"), 0755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	exe := filepath.Join(macos, "watchdog")

	st := QueryStatus(context.Background(), exe, "")
	if st.NativeHost != "not_installed" || st.Autostart != "disabled" || st.FMStatus != "missing" {
		t.Fatalf("unexpected initial status: %+v", st)
	}

	if err := EnsureNativeHost(exe); err != nil {
		t.Fatalf("EnsureNativeHost failed: %v", err)
	}
	st = QueryStatus(context.Background(), exe, "")
	if st.NativeHost != "installed" {
		t.Fatalf("expected installed native host, got %+v", st)
	}

	if err := SetAutostart(exe, true); err != nil {
		t.Fatalf("SetAutostart(true) failed: %v", err)
	}
	st = QueryStatus(context.Background(), exe, "")
	if st.Autostart != "enabled" {
		t.Fatalf("expected enabled autostart, got %+v", st)
	}

	// HOME isolates files, but launchctl targets the real GUI login session.
	bootouts := 0
	bootout := func() error { bootouts++; return nil }
	if err := tooling.InstallMac("disable-autostart", app, home, bootout); err != nil || bootouts != 1 {
		t.Fatalf("disable-autostart: bootouts=%d err=%v", bootouts, err)
	}
	st = QueryStatus(context.Background(), exe, "")
	if st.Autostart != "disabled" {
		t.Fatalf("expected disabled autostart, got %+v", st)
	}

	if err := tooling.InstallMac("uninstall", app, home, bootout); err != nil || bootouts != 1 {
		t.Fatalf("uninstall: bootouts=%d err=%v", bootouts, err)
	}
	st = QueryStatus(context.Background(), exe, "")
	if st.NativeHost != "not_installed" {
		t.Fatalf("expected not_installed after uninstall, got %+v", st)
	}
}

func TestQueryFMClassification(t *testing.T) {
	tmp := t.TempDir()
	okScript := filepath.Join(tmp, "fm-ok")
	licScript := filepath.Join(tmp, "fm-lic")
	if err := os.WriteFile(okScript, []byte("#!/bin/sh\necho '✓ system'\n"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(licScript, []byte("#!/bin/sh\necho 'Please accept license terms via sudo fm license' >&2\nexit 1\n"), 0755); err != nil {
		t.Fatal(err)
	}
	if s, _ := queryFM(context.Background(), okScript); s != "available" {
		t.Fatalf("expected available, got %q", s)
	}
	if s, _ := queryFM(context.Background(), licScript); s != "license_required" {
		t.Fatalf("expected license_required, got %q", s)
	}
}

func TestQueryFMModels(t *testing.T) {
	for _, tc := range []struct{ name, output, exit, status, message string }{
		{"local ready cloud unavailable", "  ✓ system\n  ✗ pcc (unavailable)", "1", "available", "✓ system"},
		{"local not ready", "\033[31m  ✗ system (modelNotReady)\033[0m\n  ✓ pcc", "0", "unavailable", "✗ system (modelNotReady)"},
		{"unknown output", "unexpected output", "0", "unavailable", "unexpected output"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin := filepath.Join(t.TempDir(), "fm")
			script := "#!/bin/sh\n[ \"$*\" = models ] || { echo 'invalid arguments'; exit 64; }\nprintf '" + tc.output + "\\n'\nexit " + tc.exit + "\n"
			if err := os.WriteFile(bin, []byte(script), 0755); err != nil {
				t.Fatal(err)
			}
			status, msg := queryFM(context.Background(), bin)
			if status != tc.status || msg != tc.message {
				t.Fatalf("got (%q, %q), want (%q, %q)", status, msg, tc.status, tc.message)
			}
		})
	}
}

func FuzzRegistrationStatus(f *testing.F) {
	f.Add(uint8(0), uint8(1), uint8(2))
	f.Add(uint8(1), uint8(1), uint8(1))
	f.Fuzz(func(t *testing.T, chrome, edge, agent uint8) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		app := filepath.Join(home, "Watchdog.app")
		path, browsers := tooling.MacRegistrationPaths(home)
		manifest, _ := json.Marshal(tooling.HostManifest(app))
		plist, err := tooling.Plist(tooling.LoginAgent(app))
		if err != nil {
			t.Fatal(err)
		}
		write := func(p string, data []byte, mode uint8) {
			switch mode % 4 {
			case 0:
				return
			case 2:
				data = data[:len(data)-3]
			case 3:
				data = []byte("{}")
			}
			if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, data, 0600); err != nil {
				t.Fatal(err)
			}
		}
		write(browsers[0], manifest, chrome)
		write(browsers[1], manifest, edge)
		write(path, plist, agent)
		st := QueryStatus(context.Background(), filepath.Join(app, "Contents", "MacOS", "app"), "")
		want := "not_installed"
		if chrome%4 == 1 && edge%4 == 1 {
			want = "installed"
		}
		if chrome%4 > 1 || edge%4 > 1 {
			want = "foreign"
		}
		if st.NativeHost != want || st.Autostart != []string{"disabled", "enabled", "foreign", "foreign"}[agent%4] {
			t.Fatal(st, want, agent)
		}
	})
}
