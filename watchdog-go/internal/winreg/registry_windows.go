// SPDX-License-Identifier: Apache-2.0
// Package winreg manages current-user string values used by Watchdog.
package winreg

import (
	"errors"
	"syscall"
	"unsafe"
)

const RunKey = `Software\Microsoft\Windows\CurrentVersion\Run`

var (
	dll         = syscall.NewLazyDLL("advapi32.dll")
	createKey   = dll.NewProc("RegCreateKeyExW")
	setValue    = dll.NewProc("RegSetValueExW")
	deleteValue = dll.NewProc("RegDeleteValueW")
)

func open(path string, writable, create bool) (syscall.Handle, error) {
	wide, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return 0, err
	}
	var key syscall.Handle
	access := uint32(syscall.KEY_QUERY_VALUE)
	if writable {
		access |= syscall.KEY_SET_VALUE
	}
	if !create {
		err = syscall.RegOpenKeyEx(syscall.HKEY_CURRENT_USER, wide, 0, access, &key)
		return key, err
	}
	result, _, _ := createKey.Call(syscall.HKEY_CURRENT_USER, uintptr(unsafe.Pointer(wide)), 0, 0, 0, uintptr(access), 0, uintptr(unsafe.Pointer(&key)), 0)
	if result != 0 {
		return 0, syscall.Errno(result)
	}
	return key, nil
}

func Read(path, name string) (string, bool, error) {
	key, err := open(path, false, false)
	if errors.Is(err, syscall.ERROR_FILE_NOT_FOUND) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	defer syscall.RegCloseKey(key)
	return read(key, name)
}

func read(key syscall.Handle, name string) (string, bool, error) {
	wide, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return "", false, err
	}
	var kind, size uint32
	err = syscall.RegQueryValueEx(key, wide, nil, &kind, nil, &size)
	if errors.Is(err, syscall.ERROR_FILE_NOT_FOUND) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	if kind != syscall.REG_SZ || size%2 != 0 || size > 65536 {
		return "", true, errors.New("unexpected registry value type or size")
	}
	data := make([]uint16, size/2+1)
	if err := syscall.RegQueryValueEx(key, wide, nil, &kind, (*byte)(unsafe.Pointer(&data[0])), &size); err != nil {
		return "", false, err
	}
	return syscall.UTF16ToString(data), true, nil
}

func Write(path, name, value string) error { return update(path, name, &value, nil) }
func Delete(path, name string) error       { return update(path, name, nil, nil) }

// SetLogin checks ownership on the same open key used for the change.
func SetLogin(path, command, legacy string, enabled bool) error {
	if command == "" {
		return errors.New("empty startup command")
	}
	var value *string
	if enabled {
		value = &command
	}
	return update(path, "WUFTranslate", value, func(old string) bool { return old == command || old == legacy })
}

func update(path, name string, value *string, owns func(string) bool) error {
	key, err := open(path, true, value != nil)
	if value == nil && errors.Is(err, syscall.ERROR_FILE_NOT_FOUND) {
		return nil
	}
	if err != nil {
		return err
	}
	defer syscall.RegCloseKey(key)
	if owns != nil {
		old, found, err := read(key, name)
		if err != nil {
			return err
		}
		if found && !owns(old) {
			return errors.New("refusing to change another WUFTranslate login entry")
		}
	}
	wide, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return err
	}
	var result uintptr
	if value == nil {
		result, _, _ = deleteValue.Call(uintptr(key), uintptr(unsafe.Pointer(wide)))
		if syscall.Errno(result) == syscall.ERROR_FILE_NOT_FOUND {
			return nil
		}
	} else {
		data, err := syscall.UTF16FromString(*value)
		if err != nil {
			return err
		}
		result, _, _ = setValue.Call(uintptr(key), uintptr(unsafe.Pointer(wide)), 0, syscall.REG_SZ, uintptr(unsafe.Pointer(&data[0])), uintptr(len(data)*2))
	}
	if result != 0 {
		return syscall.Errno(result)
	}
	return nil
}
