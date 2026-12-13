// SPDX-License-Identifier: Apache-2.0
package launch

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

func TestBundlePathsResolveAfterMoving(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "launch.json")
	data, _ := json.Marshal(Config{Core: "watchdog.exe", Tray: "tray.exe", Arguments: []string{"--dashboard=resources/dashboard.html", "--laya-root", "resources/laya", "--laya-python=/old/python", "--python", "/old/python", "--decision-port=8082"}, TrayArguments: []string{"--config", "launch.json", "--assets", "resources/icons"}})
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	c, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if c.Core != filepath.Join(root, "watchdog.exe") || len(c.Arguments) != 1 || c.Arguments[0] != "--dashboard="+filepath.Join(root, "resources", "dashboard.html") || c.TrayArguments[1] != path {
		t.Fatalf("bundle paths or legacy flag stripping failed: %+v", c)
	}
}

func TestWorkspaceSiblingPathsResolveRelativeToWatchdog(t *testing.T) {
	workspace := t.TempDir()
	watchdogDir := filepath.Join(workspace, "Watchdog")
	if err := os.MkdirAll(watchdogDir, 0755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(watchdogDir, "launch.json")
	data, _ := json.Marshal(Config{
		Core: "watchdog.exe",
		Tray: "tray.exe",
		Arguments: []string{
			"--dashboard", "resources/dashboard.html", "--models-dir", "../Models", "--llama", "../llama.cpp/llama-server.exe",
			"--mlx-python", "../.venv/bin/python3", "--omlx-bin=../.venv/bin/omlx", "--plamo-mlx-dir", "../Models/PLaMo",
		},
		TrayArguments: []string{"--config", "launch.json", "--assets", "resources/icons"},
	})
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	c, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	wantArgs := []string{
		"--dashboard", filepath.Join(watchdogDir, "resources", "dashboard.html"),
		"--models-dir", filepath.Join(workspace, "Models"),
		"--llama", filepath.Join(workspace, "llama.cpp", "llama-server.exe"),
		"--mlx-python", filepath.Join(workspace, ".venv", "bin", "python3"),
		"--omlx-bin=" + filepath.Join(workspace, ".venv", "bin", "omlx"),
		"--plamo-mlx-dir", filepath.Join(workspace, "Models", "PLaMo"),
	}
	if len(c.Arguments) != len(wantArgs) {
		t.Fatalf("unexpected resolved arguments: %+v", c.Arguments)
	}
	for i := range wantArgs {
		if c.Arguments[i] != wantArgs[i] {
			t.Fatalf("arg[%d] = %q, want %q", i, c.Arguments[i], wantArgs[i])
		}
	}
}

func TestFramingRejectsTruncatedOversizeAndInvalidUTF8(t *testing.T) {
	for _, frame := range [][]byte{{1, 0}, {4, 0, 0, 0, '{'}, {0, 0, 0, 0}, {1, 0, 1, 0}, {1, 0, 0, 0, 0xff}} {
		if _, err := ReadMessage(bytes.NewReader(frame)); err == nil {
			t.Fatalf("invalid frame accepted: %v", frame)
		}
	}
	var buffer bytes.Buffer
	if err := WriteMessage(&buffer, map[string]string{"action": "start"}); err != nil {
		t.Fatal(err)
	}
	message, err := ReadMessage(&buffer)
	if err != nil {
		t.Fatal(err)
	}
	if string(message) != `{"action":"start"}` {
		t.Fatal(string(message))
	}
	if _, err := ReadMessage(&buffer); err != io.EOF {
		t.Fatal("clean browser EOF", err)
	}
	frame := make([]byte, 4)
	binary.LittleEndian.PutUint32(frame, 65537)
	if _, err := ReadMessage(bytes.NewReader(frame)); err == nil {
		t.Fatal("oversize frame accepted")
	}
}

func TestNativeServiceHelper(t *testing.T) {
	if os.Getenv("WUF_NATIVE_HELPER") != "1" {
		return
	}
	listener, err := net.Listen("tcp", os.Getenv("WUF_NATIVE_ADDRESS"))
	if err != nil {
		os.Exit(8)
	}
	stop := make(chan struct{}, 1)
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/health" {
			fmt.Fprintf(w, `{"status":"ok","service":"wuf-translate","protocol_version":1,"pid":%d,"llm_status":"sleeping"}`, os.Getpid())
		} else {
			io.WriteString(w, `{"status":"stopped"}`)
			select {
			case stop <- struct{}{}:
			default:
			}
		}
	})}
	go server.Serve(listener)
	select {
	case <-stop:
	case <-time.After(20 * time.Second):
	}
	server.Close()
	os.Exit(0)
}

func TestConcurrentColdStartAndServiceReadiness(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	listener.Close()
	t.Setenv("WUF_NATIVE_HELPER", "1")
	t.Setenv("WUF_NATIVE_ADDRESS", address)
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	c := Config{Core: executable, Arguments: []string{"-test.run=^TestNativeServiceHelper$", "--"}, BaseURL: "http://" + address, DataDir: t.TempDir()}
	t.Cleanup(func() {
		request, err := http.NewRequest("POST", c.BaseURL+"/api/stop", nil)
		if err == nil {
			client := http.Client{Timeout: time.Second}
			if response, err := client.Do(request); err == nil {
				response.Body.Close()
			}
		}
	})
	var wg sync.WaitGroup
	replies := make(chan Reply, 8)
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			replies <- Start(ctx, c)
		}()
	}
	wg.Wait()
	close(replies)
	newInstances, pid := 0, 0
	for reply := range replies {
		if !reply.OK || !reply.ServiceReady || reply.ModelReady {
			t.Fatal("service readiness was confused with model readiness", reply)
		}
		if !reply.Already {
			newInstances++
		}
		if pid == 0 {
			pid = reply.PID
		} else if pid != reply.PID {
			t.Fatal("duplicate services were launched")
		}
	}
	if newInstances != 1 {
		t.Fatal("startup was not coordinated", newInstances)
	}
}

func TestWrongServiceIsNeverAdopted(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"status":"ok","pid":123,"service":"another-tool","protocol_version":1}`)
	}))
	defer upstream.Close()
	c := Config{Core: filepath.Join(t.TempDir(), "must-not-launch.exe"), BaseURL: upstream.URL, DataDir: t.TempDir()}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	reply := Start(ctx, c)
	if reply.OK || reply.ServiceReady || reply.Error != ErrWrongService.Error() {
		t.Fatal(reply)
	}
}

func TestConfigRejectsRemoteAndShellLaunchers(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "launch.json")
	for _, value := range []string{`{"core":"launch.bat","base_url":"http://127.0.0.1:8080"}`, `{"core":"watchdog.exe","base_url":"http://example.com:8080"}`, `{"core":"watchdog.exe","base_url":"http://127.0.0.1:8080/?token=secret"}`} {
		if err := os.WriteFile(path, []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadConfig(path); err == nil {
			t.Fatal("invalid launch config accepted", value)
		}
	}
	if err := os.WriteFile(path, []byte(`{"core":"watchdog.exe","base_url":"http://127.0.0.1:8080/"}`), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if c.Core != filepath.Join(root, "watchdog.exe") || strings.HasSuffix(c.BaseURL, "/") {
		t.Fatal(c)
	}
}

func FuzzLegacyArguments(f *testing.F) {
	f.Add(uint8(0), true, false, "old path")
	f.Add(uint8(2), false, true, "--python")
	f.Add(uint8(6), false, false, "=8082")
	f.Fuzz(func(t *testing.T, idx uint8, single, joined bool, value string) {
		if len(value) > 512 || !utf8.ValidString(value) {
			return
		}
		flags := []string{"laya-root", "laya-model", "laya-python", "python", "rapid-mlx", "omlx", "decision-port"}
		name := "--" + flags[int(idx)%len(flags)]
		if single {
			name = name[1:]
		}
		args := []string{"--listen", "localhost:8080"}
		if joined {
			args = append(args, name+"="+value)
		} else {
			args = append(args, name, value)
		}
		tail := []string{"--", "--python", "literal", "--dashboard=relative"}
		args = append(args, "--dashboard", "file.html")
		args = append(args, tail...)
		root := t.TempDir()
		path := filepath.Join(root, "launch.json")
		data, err := json.Marshal(Config{Core: "watchdog", Arguments: args, TrayArguments: args, DataDir: root})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		config, err := LoadConfig(path)
		if err != nil {
			t.Fatal(err)
		}
		want := append([]string{"--listen", "localhost:8080", "--dashboard", filepath.Join(root, "file.html")}, tail...)
		if !slices.Equal(config.Arguments, want) || !slices.Equal(config.TrayArguments, want) {
			t.Fatal(config.Arguments, config.TrayArguments, want)
		}
	})
}

func FuzzNativeFraming(f *testing.F) {
	f.Add([]byte(`{"action":"start"}`), uint32(18))
	f.Add([]byte{0xff}, uint32(1))
	f.Add([]byte("true"), uint32(65537))
	f.Fuzz(func(t *testing.T, payload []byte, n uint32) {
		if len(payload) > 1<<17 {
			return
		}
		frame := binary.LittleEndian.AppendUint32(nil, n)
		frame = append(frame, payload...)
		stream := bytes.NewReader(frame)
		got, err := ReadMessage(stream)
		valid := n > 0 && n <= 65536 && uint64(n) <= uint64(len(payload)) && utf8.Valid(payload[:n]) && json.Valid(payload[:n])
		if (err == nil) != valid {
			t.Fatal(n, len(payload), err)
		}
		if valid && (!bytes.Equal(got, payload[:n]) || stream.Len() != len(payload)-int(n)) {
			t.Fatal("read crossed frame boundary")
		}
		var out bytes.Buffer
		if err := WriteMessage(&out, string(payload)); err != nil {
			t.Fatal(err)
		}
		raw := out.Bytes()
		want, _ := json.Marshal(string(payload))
		if int(binary.LittleEndian.Uint32(raw)) != len(want) || !bytes.Equal(raw[4:], want) {
			t.Fatal("invalid reply")
		}
	})
}

func FuzzHealthReply(f *testing.F) {
	f.Add("{}", uint32(0))
	f.Add("", uint32(65536))
	f.Add("\n", uint32(0))
	f.Fuzz(func(t *testing.T, suffix string, pad uint32) {
		if len(suffix) > 1024 {
			return
		}
		body := `{"status":"ok","pid":123,"service":"wuf-translate","protocol_version":1}` + strings.Repeat(" ", int(pad%66000)) + suffix
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, body) }))
		defer server.Close()
		health, err := Probe(context.Background(), server.URL)
		valid := len(body) <= 65536 && strings.Trim(suffix, " \n\r\t") == ""
		if (err == nil) != valid || valid && health.PID != 123 {
			t.Fatal(len(body), err)
		}
	})
}
