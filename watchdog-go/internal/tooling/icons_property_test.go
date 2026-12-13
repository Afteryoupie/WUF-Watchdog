// SPDX-License-Identifier: Apache-2.0
package tooling

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"image/png"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

const vectorFixture = "../../../watchdog/assets/watchdog-vectors.json"

func BenchmarkGenerateIcons(b *testing.B) {
	root := b.TempDir()
	for i := 0; b.Loop(); i++ {
		if err := GenerateIcons(vectorFixture, filepath.Join(root, fmt.Sprint(i))); err != nil {
			b.Fatal(err)
		}
	}
}

func TestIconStateEquivalence(t *testing.T) {
	root := filepath.Join(t.TempDir(), "icons")
	if err := GenerateIcons(vectorFixture, root); err != nil {
		t.Fatal(err)
	}
	read := func(name string) []byte {
		data, err := os.ReadFile(filepath.Join(root, name))
		if err != nil || len(data) == 0 {
			t.Fatal(name, err)
		}
		return data
	}
	// The distributed icon assets must be reproducible from the vector source.
	for _, state := range []string{"sleeping", "ready", "running", "starting", "offline", "guardian"} {
		exts := []string{".ico", ".svg"}
		if state == "guardian" {
			exts = []string{".icns"}
		} else {
			state = "watchdog-" + state
		}
		for _, ext := range exts {
			name := state + ext
			shipped, err := os.ReadFile(filepath.Join(filepath.Dir(vectorFixture), name))
			if ext == ".svg" {
				shipped = bytes.ReplaceAll(shipped, []byte("\r\n"), []byte("\n"))
			}
			if err != nil || !reflect.DeepEqual(iconContents(t, ext, shipped), iconContents(t, ext, read(name))) {
				t.Errorf("asset drift: %s (%v)", name, err)
			}
		}
	}
	for alias, original := range map[string]string{"starting": "ready", "offline": "sleeping"} {
		for _, ext := range []string{".png", ".ico", ".svg"} {
			if !bytes.Equal(read("watchdog-"+alias+ext), read("watchdog-"+original+ext)) {
				t.Fatal(alias, ext)
			}
		}
	}
	if !bytes.Equal(read("guardian-1024.png"), read("watchdog-ready.png")) {
		t.Fatal("guardian mismatch")
	}
}

// PNG compression varies by Go release. Compare decoded pixels and validate
// the container directory, including offsets and declared frame dimensions.
func iconContents(t *testing.T, ext string, data []byte) any {
	t.Helper()
	decode := func(frame []byte, size int) any {
		img, err := png.Decode(bytes.NewReader(frame))
		if err != nil || img.Bounds().Dx() != size || img.Bounds().Dy() != size {
			t.Fatalf("invalid %dpx frame: %v", size, err)
		}
		return img
	}
	switch ext {
	case ".icns":
		be := binary.BigEndian
		if len(data) < 16 || string(data[:4]) != "icns" || int(be.Uint32(data[4:])) != len(data) || string(data[8:12]) != "ic10" || int(be.Uint32(data[12:])) != len(data)-8 {
			t.Fatal("invalid ICNS directory")
		}
		return decode(data[16:], 1024)
	case ".ico":
		sizes := []int{16, 24, 32, 48, 64, 256}
		offset := 6 + 16*len(sizes)
		if len(data) < offset || !bytes.Equal(data[:6], []byte{0, 0, 1, 0, byte(len(sizes)), 0}) {
			t.Fatal("invalid ICO header")
		}
		frames := make([]any, len(sizes))
		for i, size := range sizes {
			entry := data[6+i*16:]
			n := int(binary.LittleEndian.Uint32(entry[8:]))
			if !bytes.Equal(entry[:8], []byte{byte(size), byte(size), 0, 0, 1, 0, 32, 0}) || int(binary.LittleEndian.Uint32(entry[12:])) != offset || n > len(data)-offset {
				t.Fatal("invalid ICO directory")
			}
			frames[i] = decode(data[offset:offset+n], size)
			offset += n
		}
		if offset != len(data) {
			t.Fatal("trailing ICO data")
		}
		return frames
	default:
		return data
	}
}
