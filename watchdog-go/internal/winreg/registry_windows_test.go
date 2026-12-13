// SPDX-License-Identifier: Apache-2.0
package winreg

import (
	"crypto/rand"
	"fmt"
	"syscall"
	"testing"
	"unsafe"
)

func TestDefaultAndNamedValues(t *testing.T) {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf(`Software\WUFTranslate\InstallTests\%x`, id)
	name, _ := syscall.UTF16PtrFromString(path)
	defer func() {
		result, _, _ := syscall.NewLazyDLL("advapi32.dll").NewProc("RegDeleteKeyW").Call(syscall.HKEY_CURRENT_USER, uintptr(unsafe.Pointer(name)))
		if result != 0 {
			t.Error(syscall.Errno(result))
		}
	}()
	for _, key := range []string{"", "named"} {
		if err := Write(path, key, "模型"+key); err != nil {
			t.Fatal(err)
		}
	}
	for _, key := range []string{"", "named"} {
		if got, ok, err := Read(path, key); err != nil || !ok || got != "模型"+key {
			t.Fatal(got, ok, err)
		}
		for range 2 {
			if err := Delete(path, key); err != nil {
				t.Fatal(err)
			}
		}
		if _, ok, err := Read(path, key); err != nil || ok {
			t.Fatal(ok, err)
		}
	}
}
