//go:build windows

package main

import (
	"syscall"
	"testing"
	"time"
	"unsafe"
)

func TestTrayLifecycleAndActivateExistingInstance(t *testing.T) {
	key := trayInstanceKey(t.TempDir())
	otherKey := trayInstanceKey(t.TempDir())

	opened := make(chan struct{}, 4)
	stop, ok := startTray(key, "Irodori Lab Test", func() {
		opened <- struct{}{}
	}, nil, nil)
	if !ok {
		t.Fatal("startTray returned ok=false")
	}
	defer stop()

	if activateExistingTrayInstance(otherKey) {
		t.Fatalf("unrelated data-dir key %q must not match %q", otherKey, key)
	}
	if !activateExistingTrayInstance(key) {
		t.Fatalf("activateExistingTrayInstance(%q) returned false while tray is running", key)
	}

	select {
	case <-opened:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for onOpen callback after activateExistingTrayInstance")
	}

	stop()
	if activateExistingTrayInstance(key) {
		t.Fatal("activateExistingTrayInstance must return false after stop()")
	}
}

func TestTrayTaskbarCreatedAndTimerRecovery(t *testing.T) {
	key := trayInstanceKey(t.TempDir())
	stop, ok := startTray(key, "Irodori Lab Recovery Test", nil, nil, nil)
	if !ok {
		t.Fatal("startTray returned ok=false")
	}
	defer stop()

	clsU16, _ := syscall.UTF16PtrFromString(trayWindowClassName)
	keyU16, _ := syscall.UTF16PtrFromString(key)
	hwnd, _, _ := procFindWindowW.Call(uintptr(unsafe.Pointer(clsU16)), uintptr(unsafe.Pointer(keyU16)))
	if hwnd == 0 {
		t.Fatal("tray window hwnd not found")
	}

	taskbarName, _ := syscall.UTF16PtrFromString("TaskbarCreated")
	taskbarMsg, _, _ := procRegisterWindowMessageW.Call(uintptr(unsafe.Pointer(taskbarName)))
	if taskbarMsg == 0 {
		t.Fatal("RegisterWindowMessageW(TaskbarCreated) returned 0")
	}

	var res uintptr
	sent, _, _ := procSendMessageTimeoutW.Call(hwnd, taskbarMsg, 0, 0, smtoAbortIfHung, 2000, uintptr(unsafe.Pointer(&res)))
	if sent == 0 {
		t.Fatal("SendMessageTimeoutW(TaskbarCreated) failed")
	}

	sentPwr, _, _ := procSendMessageTimeoutW.Call(hwnd, wmPowerBroadcast, pbtApmResumeAutomatic, 0, smtoAbortIfHung, 2000, uintptr(unsafe.Pointer(&res)))
	if sentPwr == 0 {
		t.Fatal("SendMessageTimeoutW(WM_POWERBROADCAST) failed")
	}

	sentDisp, _, _ := procSendMessageTimeoutW.Call(hwnd, wmDisplayChange, 32, 0, smtoAbortIfHung, 2000, uintptr(unsafe.Pointer(&res)))
	if sentDisp == 0 {
		t.Fatal("SendMessageTimeoutW(WM_DISPLAYCHANGE) failed")
	}

	stop()
}
