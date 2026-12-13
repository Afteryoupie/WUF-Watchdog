// SPDX-License-Identifier: Apache-2.0
package control

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"syscall"
	"unsafe"

	"wuf-translate/watchdog-go/internal/winreg"
)

var kernel = syscall.NewLazyDLL("kernel32.dll")

var isolatedKey = regexp.MustCompile(`^Software\\WUFTranslate\\InstallTests\\[0-9a-fA-F-]{36}\\Run$`)

func registryPath(testKey string) (string, error) {
	if testKey == "" {
		return winreg.RunKey, nil
	}
	if !isolatedKey.MatchString(testKey) {
		return "", errors.New("test registry key must be Software\\WUFTranslate\\InstallTests\\<GUID>\\Run")
	}
	return testKey, nil
}

func readAutostart(testKey string) (string, bool, error) {
	path, err := registryPath(testKey)
	if err != nil {
		return "", false, err
	}
	return winreg.Read(path, "WUFTranslate")
}

func setAutostart(testKey, command, legacy string, enabled bool) error {
	path, err := registryPath(testKey)
	if err != nil {
		return err
	}
	return winreg.SetLogin(path, command, legacy, enabled)
}

func executablePath(pid int) (string, error) {
	handle, err := syscall.OpenProcess(0x1000, false, uint32(pid))
	if err != nil {
		return "", err
	}
	defer syscall.CloseHandle(handle)
	buffer := make([]uint16, 32768)
	size := uint32(len(buffer))
	result, _, callErr := kernel.NewProc("QueryFullProcessImageNameW").Call(uintptr(handle), 0, uintptr(unsafe.Pointer(&buffer[0])), uintptr(unsafe.Pointer(&size)))
	if result == 0 {
		return "", callErr
	}
	return syscall.UTF16ToString(buffer[:size]), nil
}
func waitForExit(ctx context.Context, pid int) error {
	handle, err := syscall.OpenProcess(syscall.SYNCHRONIZE, false, uint32(pid))
	if errors.Is(err, syscall.Errno(87)) {
		return nil
	}
	if err != nil {
		return err
	}
	defer syscall.CloseHandle(handle)
	for {
		result, _, callErr := kernel.NewProc("WaitForSingleObject").Call(uintptr(handle), 50)
		if result == 0 {
			return nil
		}
		if result != 0x102 {
			return fmt.Errorf("cannot wait for owned core: %v", callErr)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
	}
}
