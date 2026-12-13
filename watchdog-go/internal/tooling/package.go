// SPDX-License-Identifier: Apache-2.0
package tooling

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strconv"
	"strings"

	"wuf-translate/watchdog-go/internal/launch"
)

const Version = "0.2.4"

const LoginLabel = "local.wuf.translate.watchdog"

func copyFile(source, target string) error {
	data, err := os.ReadFile(source)
	if err != nil {
		return err
	}
	return writeNew(target, data)
}

func writeNew(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
	if err != nil {
		return err
	}
	_, writeErr := f.Write(data)
	return errors.Join(writeErr, f.Close())
}

// Plist emits the small XML property-list vocabulary used by our native bundle.
func Plist(values map[string]any) ([]byte, error) {
	var b bytes.Buffer
	b.WriteString("<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<!DOCTYPE plist PUBLIC \"-//Apple//DTD PLIST 1.0//EN\" \"http://www.apple.com/DTDs/PropertyList-1.0.dtd\">\n<plist version=\"1.0\"><dict>")
	var keys []string
	for k := range values {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	escaped := func(s string) { _ = xml.EscapeText(&b, []byte(s)) }
	for _, key := range keys {
		b.WriteString("<key>")
		escaped(key)
		b.WriteString("</key>")
		switch value := values[key].(type) {
		case string:
			b.WriteString("<string>")
			escaped(value)
			b.WriteString("</string>")
		case bool:
			if value {
				b.WriteString("<true/>")
			} else {
				b.WriteString("<false/>")
			}
		case []string:
			b.WriteString("<array>")
			for _, s := range value {
				b.WriteString("<string>")
				escaped(s)
				b.WriteString("</string>")
			}
			b.WriteString("</array>")
		default:
			return nil, fmt.Errorf("unsupported property-list value for %s", key)
		}
	}
	b.WriteString("</dict></plist>\n")
	return b.Bytes(), nil
}

func HostManifest(app string) map[string]any {
	return map[string]any{"name": launch.HostName, "description": "WUF Watchdog native launcher", "type": "stdio", "path": filepath.Join(app, "Contents", "MacOS", "native-host"), "allowed_origins": []string{launch.ExtensionOrigin}}
}
func LoginAgent(app string) map[string]any {
	return map[string]any{"Label": LoginLabel, "ProgramArguments": []string{filepath.Join(app, "Contents", "MacOS", "app"), "--quiet"}, "RunAtLoad": true, "ProcessType": "Background"}
}

// PopulateMac creates only a new directory; failed builds remain inspectable.
func PopulateMac(repo, app string) error {
	if !filepath.IsAbs(repo) || !filepath.IsAbs(app) || filepath.Ext(app) != ".app" {
		return errors.New("absolute repository and new .app paths are required")
	}
	if err := os.MkdirAll(filepath.Dir(app), 0755); err != nil {
		return err
	}
	if err := os.Mkdir(app, 0755); err != nil {
		return err
	}
	macos := filepath.Join(app, "Contents", "MacOS")
	resources := filepath.Join(app, "Contents", "Resources")
	for _, dir := range []string{macos, resources} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return err
		}
	}
	files := map[string]string{
		"watchdog/templates/dashboard.html": "dashboard.html", "watchdog/assets/guardian.icns": "guardian.icns", "watchdog-go/LICENSE": "LICENSE",
		"watchdog/assets/watchdog-vectors.json": "watchdog-vectors.json",
	}
	for source, target := range files {
		if err := copyFile(filepath.Join(repo, filepath.FromSlash(source)), filepath.Join(resources, filepath.FromSlash(target))); err != nil {
			return err
		}
	}
	config := launch.Config{Core: "watchdog", Tray: "tray", BaseURL: "http://127.0.0.1:8080", Arguments: []string{"--dashboard", "../Resources/dashboard.html"}, TrayArguments: []string{"--config", "launch.json", "--swift", "../Resources/WUFMenuBar"}}
	data, _ := json.MarshalIndent(config, "", "  ")
	if err := writeNew(filepath.Join(macos, "launch.json"), data); err != nil {
		return err
	}
	info, err := Plist(map[string]any{"CFBundleName": "WUF Watchdog", "CFBundleDisplayName": "WUF Watchdog", "CFBundleIdentifier": LoginLabel, "CFBundleExecutable": "app", "CFBundleIconFile": "guardian.icns", "CFBundlePackageType": "APPL", "CFBundleVersion": Version, "CFBundleShortVersionString": Version, "LSUIElement": true, "NSHighResolutionCapable": true})
	if err != nil {
		return err
	}
	return writeNew(filepath.Join(app, "Contents", "Info.plist"), info)
}

func run(executable, cwd string, env []string, args ...string) error {
	if !filepath.IsAbs(executable) {
		return errors.New("an absolute core executable path is required")
	}
	switch strings.ToLower(filepath.Ext(executable)) {
	case ".bat", ".cmd", ".command":
		return errors.New("shell launch shortcuts are not core executables")
	}
	command := exec.Command(executable, args...)
	command.Dir = cwd
	command.Env = append(os.Environ(), env...)
	command.Stdout = os.Stdout
	command.Stderr = os.Stderr
	return command.Run()
}

func copyGoLicense(root, dest string) error {
	path := filepath.Join(root, "LICENSE")
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		path = filepath.Join(filepath.Dir(root), "LICENSE") // Homebrew libexec
	}
	return copyFile(path, dest)
}

func BuildMac(repo, app, goExe, swiftc string, layoutOnly bool) error {
	if !layoutOnly && runtime.GOOS != "darwin" {
		return errors.New("compile and sign on native macOS; --layout-only is available elsewhere")
	}
	if !layoutOnly && (!filepath.IsAbs(goExe) || !filepath.IsAbs(swiftc)) {
		return errors.New("absolute Go and Swift compiler paths are required")
	}
	if err := PopulateMac(repo, app); err != nil {
		return err
	}
	if layoutOnly {
		return nil
	}
	macos := filepath.Join(app, "Contents", "MacOS")
	resources := filepath.Join(app, "Contents", "Resources")
	for _, entry := range []string{"watchdog", "native-host", "tray", "app", "wuf-tool"} {
		if err := run(goExe, filepath.Join(repo, "watchdog-go"), []string{"GOOS=darwin", "CGO_ENABLED=0"}, "build", "-trimpath", "-buildvcs=false", "-o", filepath.Join(macos, entry), "./cmd/"+entry); err != nil {
			return err
		}
	}
	if err := run(swiftc, repo, nil, "-O", filepath.Join(repo, "watchdog", "WUFMenuBar.swift"), "-o", filepath.Join(resources, "WUFMenuBar")); err != nil {
		return err
	}
	cmd := exec.Command(goExe, "env", "GOROOT")
	root, err := cmd.Output()
	if err != nil {
		return err
	}
	if err := copyGoLicense(strings.TrimSpace(string(root)), filepath.Join(resources, "GO-LICENSE.txt")); err != nil {
		return err
	}
	if err := writeNew(filepath.Join(resources, "NOTICE.txt"), []byte("First-party code: Apache-2.0. Go runtime: BSD-3-Clause. Models and inference runtimes supplied separately.\n")); err != nil {
		return err
	}
	return run("/usr/bin/codesign", repo, nil, "--force", "--deep", "--sign", "-", app)
}

// Parse only the XML types we write. Foreign/binary plists are refused, never replaced.
func readPlist(data []byte) (map[string]any, error) {
	type node struct {
		XMLName  xml.Name
		Text     string `xml:",chardata"`
		Children []node `xml:",any"`
	}
	var root node
	d := xml.NewDecoder(bytes.NewReader(data))
	if err := d.Decode(&root); err != nil {
		return nil, err
	}
	invalid := errors.New("unexpected LaunchAgent property list")
	for {
		tok, err := d.Token()
		if err == io.EOF {
			break
		}
		if text, ok := tok.(xml.CharData); err != nil || !ok || len(bytes.TrimSpace(text)) != 0 {
			return nil, invalid
		}
	}
	if root.XMLName.Local != "plist" || len(root.Children) != 1 || strings.TrimSpace(root.Text) != "" {
		return nil, invalid
	}
	dict := root.Children[0]
	fields := dict.Children
	if dict.XMLName.Local != "dict" || len(fields)%2 != 0 || strings.TrimSpace(dict.Text) != "" {
		return nil, invalid
	}
	result := map[string]any{}
	for i := 0; i < len(fields); i += 2 {
		k, v := fields[i], fields[i+1]
		if _, dup := result[k.Text]; dup || k.XMLName.Local != "key" || len(k.Children) != 0 {
			return nil, invalid
		}
		if v.XMLName.Local != "array" && len(v.Children) != 0 || v.XMLName.Local != "string" && strings.TrimSpace(v.Text) != "" {
			return nil, invalid
		}
		switch v.XMLName.Local {
		case "string":
			result[k.Text] = v.Text
		case "true", "false":
			result[k.Text] = v.XMLName.Local == "true"
		case "array":
			items := make([]string, len(v.Children))
			for j, child := range v.Children {
				if child.XMLName.Local != "string" || len(child.Children) != 0 {
					return nil, invalid
				}
				items[j] = child.Text
			}
			result[k.Text] = items
		default:
			return nil, invalid
		}
	}
	return result, nil
}

// Registration reports whether the file exists and belongs to this app.
func Registration(path string, expected map[string]any) (exists, match bool, err error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, false, nil
	}
	if err != nil {
		return true, false, err
	}
	if filepath.Ext(path) == ".plist" {
		actual, err := readPlist(data)
		return true, err == nil && reflect.DeepEqual(actual, expected), err
	}
	var actual map[string]any
	if err := json.Unmarshal(data, &actual); err != nil {
		return true, false, err
	}
	a, _ := json.Marshal(actual)
	b, err := json.Marshal(expected)
	return true, err == nil && bytes.Equal(a, b), err
}

func MacRegistrationPaths(home string) (agent string, manifests []string) {
	agent = filepath.Join(home, "Library", "LaunchAgents", LoginLabel+".plist")
	for _, browser := range []string{"Google/Chrome", "Microsoft Edge"} {
		manifests = append(manifests, filepath.Join(home, "Library", "Application Support", filepath.FromSlash(browser), "NativeMessagingHosts", launch.HostName+".json"))
	}
	return agent, manifests
}

func Bootout(ctx context.Context) error {
	cmd := exec.CommandContext(ctx, "/bin/launchctl", "bootout", "gui/"+strconv.Itoa(os.Getuid())+"/"+LoginLabel)
	data, err := cmd.CombinedOutput()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && (exit.ExitCode() == 3 || exit.ExitCode() == 113) {
			return nil
		}
		return fmt.Errorf("launchctl failed, entry preserved: %w: %s", err, strings.TrimSpace(string(data)))
	}
	return nil
}

// InstallMac never changes an unrelated registration, login entry, model or setting.
func InstallMac(action, app, home string, bootout func() error) (err error) {
	expected := HostManifest(app)
	agent, manifests := MacRegistrationPaths(home)
	if action == "install" || action == "enable-autostart" {
		for _, name := range []string{"app", "native-host", "tray", "watchdog"} {
			info, err := os.Stat(filepath.Join(app, "Contents", "MacOS", name))
			if err != nil {
				return err
			}
			if !info.Mode().IsRegular() || (runtime.GOOS != "windows" && info.Mode().Perm()&0111 == 0) {
				return fmt.Errorf("missing native executable: %s", name)
			}
		}
	}
	switch action {
	case "install":
		for _, p := range manifests {
			exists, ok, err := Registration(p, expected)
			if err != nil {
				return err
			}
			if exists && !ok {
				return fmt.Errorf("refusing foreign registration: %s", p)
			}
		}
		data, _ := json.MarshalIndent(expected, "", "  ")
		var added []string
		defer func() {
			if err != nil {
				for _, created := range added {
					if _, ok, _ := Registration(created, expected); ok {
						_ = os.Remove(created)
					}
				}
			}
		}()
		for _, p := range manifests {
			if _, err := os.Stat(p); err == nil {
				continue
			}
			if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
				return err
			}
			if err := writeNew(p, data); err != nil {
				return err
			}
			added = append(added, p)
		}
	case "enable-autostart":
		exists, ok, err := Registration(agent, LoginAgent(app))
		if err != nil {
			return err
		}
		if exists && !ok {
			return errors.New("refusing foreign LaunchAgent")
		}
		if exists {
			return nil
		}
		if err := os.MkdirAll(filepath.Dir(agent), 0755); err != nil {
			return err
		}
		data, err := Plist(LoginAgent(app))
		if err != nil {
			return err
		}
		return writeNew(agent, data)
	case "uninstall", "disable-autostart":
		if action == "uninstall" {
			for _, p := range manifests {
				_, ok, err := Registration(p, expected)
				if err != nil {
					return err
				}
				if ok {
					if err := os.Remove(p); err != nil {
						return err
					}
				}
			}
		}
		_, ok, err := Registration(agent, LoginAgent(app))
		if err != nil {
			return err
		}
		if ok {
			if err := bootout(); err != nil {
				return err
			}
			return os.Remove(agent)
		}
	default:
		return errors.New("action must be install, uninstall, enable-autostart or disable-autostart")
	}
	return nil
}
