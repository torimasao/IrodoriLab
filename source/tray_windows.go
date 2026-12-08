//go:build windows

package main

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"runtime"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

const (
	wmDestroy         = 0x0002
	wmClose           = 0x0010
	wmQueryEndSession = 0x0011
	wmEndSession      = 0x0016
	wmSettingChange   = 0x001A
	wmDisplayChange   = 0x007E
	wmContextMenu     = 0x007B
	wmTimer           = 0x0113
	wmLButtonUp       = 0x0202
	wmLButtonDblClk   = 0x0203
	wmRButtonUp       = 0x0205
	wmPowerBroadcast  = 0x0218
	wmDpiChanged      = 0x02E0
	wmUser            = 0x0400
	wmTrayCallback    = wmUser + 42
	wmTrayActivate    = wmUser + 43

	nimAdd    = 0x00000000
	nimModify = 0x00000001
	nimDelete = 0x00000002

	nifMessage = 0x00000001
	nifIcon    = 0x00000002
	nifTip     = 0x00000004

	mfString       = 0x00000000
	mfSeparator    = 0x00000800
	tpmRightButton = 0x0002
	tpmReturnCmd   = 0x0100
	idiApplication = 32512

	menuIDOpen       = 1001
	menuIDStopEngine = 1002
	menuIDExit       = 1003

	timerIDHealth = 1
	timerIDReadd  = 2

	healthCheckIntervalMs = 15000
	readdDelayMs          = 1500
	smtoAbortIfHung       = 0x0002
	msgfltAllow           = 1

	pbtApmResumeSuspend   = 0x0007
	pbtApmResumeAutomatic = 0x0012
)

const trayWindowClassName = "IrodoriLabTrayWindowClass"

var (
	modKernel32 = syscall.NewLazyDLL("kernel32.dll")
	modUser32   = syscall.NewLazyDLL("user32.dll")
	modShell32  = syscall.NewLazyDLL("shell32.dll")

	procGetModuleHandleW            = modKernel32.NewProc("GetModuleHandleW")
	procRegisterClassExW            = modUser32.NewProc("RegisterClassExW")
	procCreateWindowExW             = modUser32.NewProc("CreateWindowExW")
	procDestroyWindow               = modUser32.NewProc("DestroyWindow")
	procDefWindowProcW              = modUser32.NewProc("DefWindowProcW")
	procGetMessageW                 = modUser32.NewProc("GetMessageW")
	procTranslateMessage            = modUser32.NewProc("TranslateMessage")
	procDispatchMessageW            = modUser32.NewProc("DispatchMessageW")
	procPostMessageW                = modUser32.NewProc("PostMessageW")
	procPostQuitMessage             = modUser32.NewProc("PostQuitMessage")
	procSendMessageTimeoutW         = modUser32.NewProc("SendMessageTimeoutW")
	procFindWindowW                 = modUser32.NewProc("FindWindowW")
	procRegisterWindowMessageW      = modUser32.NewProc("RegisterWindowMessageW")
	procChangeWindowMessageFilterEx = modUser32.NewProc("ChangeWindowMessageFilterEx")
	procSetTimer                    = modUser32.NewProc("SetTimer")
	procKillTimer                   = modUser32.NewProc("KillTimer")
	procCreatePopupMenu             = modUser32.NewProc("CreatePopupMenu")
	procAppendMenuW                 = modUser32.NewProc("AppendMenuW")
	procTrackPopupMenu              = modUser32.NewProc("TrackPopupMenu")
	procDestroyMenu                 = modUser32.NewProc("DestroyMenu")
	procGetCursorPos                = modUser32.NewProc("GetCursorPos")
	procSetForegroundWindow         = modUser32.NewProc("SetForegroundWindow")
	procCreateIconFromResourceEx    = modUser32.NewProc("CreateIconFromResourceEx")
	procLoadIconW                   = modUser32.NewProc("LoadIconW")
	procDestroyIcon                 = modUser32.NewProc("DestroyIcon")
	procShellNotifyIconW            = modShell32.NewProc("Shell_NotifyIconW")
)

type wndClassExW struct {
	Size       uint32
	Style      uint32
	WndProc    uintptr
	ClsExtra   int32
	WndExtra   int32
	Instance   uintptr
	Icon       uintptr
	Cursor     uintptr
	Background uintptr
	MenuName   *uint16
	ClassName  *uint16
	IconSm     uintptr
}

type point struct {
	X, Y int32
}

type winMsg struct {
	Hwnd    uintptr
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      point
}

type notifyIconDataW struct {
	Size            uint32
	Hwnd            uintptr
	ID              uint32
	Flags           uint32
	CallbackMessage uint32
	Icon            uintptr
	Tip             [128]uint16
	State           uint32
	StateMask       uint32
	Info            [256]uint16
	Version         uint32
	InfoTitle       [64]uint16
	InfoFlags       uint32
	GuidItem        [16]byte
	BalloonIcon     uintptr
}

type trayInstance struct {
	mu                sync.Mutex
	hwnd              uintptr
	nid               notifyIconDataW
	icon              uintptr
	ownsIcon          bool
	added             bool
	menuOpen          bool
	closing           bool
	lastOpen          time.Time
	taskbarCreatedMsg uint32
	retryCount        int
	onOpen            func()
	onStop            func()
	onExit            func()
}

var (
	trayClassOnce  sync.Once
	trayClassPtr   *uint16
	trayRegistryMu sync.Mutex
	trayInstances  = map[uintptr]*trayInstance{}
)

func registerTrayWindowClass(hInst uintptr) *uint16 {
	trayClassOnce.Do(func() {
		className, _ := syscall.UTF16PtrFromString(trayWindowClassName)
		trayClassPtr = className
		wc := wndClassExW{
			Size:      uint32(unsafe.Sizeof(wndClassExW{})),
			WndProc:   syscall.NewCallback(trayWndProc),
			Instance:  hInst,
			ClassName: className,
		}
		_, _, _ = procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))
	})
	return trayClassPtr
}

func getTrayInstance(hwnd uintptr) *trayInstance {
	trayRegistryMu.Lock()
	inst := trayInstances[hwnd]
	trayRegistryMu.Unlock()
	return inst
}

func setTrayInstance(hwnd uintptr, inst *trayInstance) {
	trayRegistryMu.Lock()
	trayInstances[hwnd] = inst
	trayRegistryMu.Unlock()
}

func deleteTrayInstance(hwnd uintptr) {
	trayRegistryMu.Lock()
	delete(trayInstances, hwnd)
	trayRegistryMu.Unlock()
}

func createTrayIconHandle() (uintptr, bool) {
	// Generate a crisp 32x32 teal rounded-square icon with a dark "I" emblem.
	img := image.NewNRGBA(image.Rect(0, 0, 32, 32))
	bg := color.NRGBA{R: 0x63, G: 0xd3, B: 0xc7, A: 0xff}
	fg := color.NRGBA{R: 0x09, G: 0x26, B: 0x26, A: 0xff}
	for y := 0; y < 32; y++ {
		for x := 0; x < 32; x++ {
			dx := 0
			if x < 6 {
				dx = 6 - x
			} else if x > 25 {
				dx = x - 25
			}
			dy := 0
			if y < 6 {
				dy = 6 - y
			} else if y > 25 {
				dy = y - 25
			}
			if dx*dx+dy*dy > 36 {
				continue
			}
			img.SetNRGBA(x, y, bg)
		}
	}
	for y := 7; y <= 24; y++ {
		for x := 13; x <= 18; x++ {
			img.SetNRGBA(x, y, fg)
		}
	}
	for y := 7; y <= 10; y++ {
		for x := 9; x <= 22; x++ {
			img.SetNRGBA(x, y, fg)
		}
	}
	for y := 21; y <= 24; y++ {
		for x := 9; x <= 22; x++ {
			img.SetNRGBA(x, y, fg)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err == nil {
		b := buf.Bytes()
		hIcon, _, _ := procCreateIconFromResourceEx.Call(
			uintptr(unsafe.Pointer(&b[0])),
			uintptr(len(b)),
			1,          // TRUE = icon
			0x00030000, // format version
			32,
			32,
			0,
		)
		if hIcon != 0 {
			return hIcon, true
		}
	}
	hIcon, _, _ := procLoadIconW.Call(0, uintptr(idiApplication))
	return hIcon, false
}

func allowWindowMessageUIPI(hwnd uintptr, msg uint32) {
	if msg == 0 || procChangeWindowMessageFilterEx.Find() != nil {
		return
	}
	_, _, _ = procChangeWindowMessageFilterEx.Call(hwnd, uintptr(msg), msgfltAllow, 0)
}

func scheduleReaddTimer(inst *trayInstance) {
	inst.mu.Lock()
	hwnd := inst.hwnd
	closing := inst.closing
	delay := readdDelayMs
	if inst.retryCount >= 3 && inst.retryCount < 6 {
		delay = 3000
	} else if inst.retryCount >= 6 {
		delay = 5000
	}
	inst.mu.Unlock()
	if closing || hwnd == 0 {
		return
	}
	_, _, _ = procSetTimer.Call(hwnd, timerIDReadd, uintptr(delay), 0)
}

// ensureTrayIcon verifies the notification icon is alive (NIM_MODIFY) and re-adds it (NIM_ADD) whenever missing.
// When taskbarRecreated is true (e.g. Explorer restarted and sent TaskbarCreated), NIM_ADD is attempted first.
func ensureTrayIcon(inst *trayInstance, taskbarRecreated bool) bool {
	if inst == nil {
		return false
	}
	inst.mu.Lock()
	if inst.closing || inst.hwnd == 0 {
		inst.mu.Unlock()
		return false
	}
	if inst.icon == 0 {
		hIcon, owns := createTrayIconHandle()
		inst.icon = hIcon
		inst.ownsIcon = owns
		inst.nid.Icon = hIcon
	}
	nid := inst.nid
	wasAdded := inst.added
	inst.mu.Unlock()

	var ok uintptr
	if taskbarRecreated {
		ok, _, _ = procShellNotifyIconW.Call(nimAdd, uintptr(unsafe.Pointer(&nid)))
		if ok == 0 {
			ok, _, _ = procShellNotifyIconW.Call(nimModify, uintptr(unsafe.Pointer(&nid)))
		}
	} else if wasAdded {
		ok, _, _ = procShellNotifyIconW.Call(nimModify, uintptr(unsafe.Pointer(&nid)))
		if ok == 0 {
			ok, _, _ = procShellNotifyIconW.Call(nimAdd, uintptr(unsafe.Pointer(&nid)))
		}
	} else {
		ok, _, _ = procShellNotifyIconW.Call(nimAdd, uintptr(unsafe.Pointer(&nid)))
		if ok == 0 {
			ok, _, _ = procShellNotifyIconW.Call(nimModify, uintptr(unsafe.Pointer(&nid)))
		}
	}

	inst.mu.Lock()
	if ok != 0 {
		inst.added = true
		inst.retryCount = 0
		inst.mu.Unlock()
		return true
	}
	inst.added = false
	inst.retryCount++
	inst.mu.Unlock()
	return false
}

func cleanupTrayResources(inst *trayInstance) {
	inst.mu.Lock()
	inst.closing = true
	hwnd := inst.hwnd
	nid := inst.nid
	added := inst.added
	hIcon := inst.icon
	owns := inst.ownsIcon
	inst.added = false
	inst.icon = 0
	inst.ownsIcon = false
	inst.mu.Unlock()

	if hwnd != 0 {
		_, _, _ = procKillTimer.Call(hwnd, timerIDHealth)
		_, _, _ = procKillTimer.Call(hwnd, timerIDReadd)
	}
	if added {
		_, _, _ = procShellNotifyIconW.Call(nimDelete, uintptr(unsafe.Pointer(&nid)))
	}
	if owns && hIcon != 0 {
		_, _, _ = procDestroyIcon.Call(hIcon)
	}
}

func triggerOpenCallback(inst *trayInstance, bypassDebounce bool) {
	if inst == nil {
		return
	}
	inst.mu.Lock()
	if inst.closing {
		inst.mu.Unlock()
		return
	}
	now := time.Now()
	if !bypassDebounce && !inst.lastOpen.IsZero() && now.Sub(inst.lastOpen) < 800*time.Millisecond {
		inst.mu.Unlock()
		return
	}
	inst.lastOpen = now
	cb := inst.onOpen
	inst.mu.Unlock()
	if cb != nil {
		go cb()
	}
}

func trayWndProc(hwnd uintptr, msg uint32, wParam, lParam uintptr) uintptr {
	inst := getTrayInstance(hwnd)
	if inst != nil && inst.taskbarCreatedMsg != 0 && msg == inst.taskbarCreatedMsg {
		_ = ensureTrayIcon(inst, true)
		if !inst.closing {
			_, _, _ = procSetTimer.Call(hwnd, timerIDReadd, 2000, 0)
		}
		return 0
	}

	switch msg {
	case wmTrayCallback:
		switch uint32(lParam & 0xffff) {
		case wmLButtonUp, wmLButtonDblClk:
			triggerOpenCallback(inst, false)
			return 0
		case wmRButtonUp, wmContextMenu:
			showTrayMenu(hwnd, inst)
			return 0
		}
	case wmTrayActivate:
		if inst != nil {
			if !ensureTrayIcon(inst, true) {
				scheduleReaddTimer(inst)
			}
			triggerOpenCallback(inst, true)
			return 1
		}
		return 0
	case wmTimer:
		if inst != nil {
			switch wParam {
			case timerIDHealth:
				if !ensureTrayIcon(inst, false) {
					scheduleReaddTimer(inst)
				}
			case timerIDReadd:
				_, _, _ = procKillTimer.Call(hwnd, timerIDReadd)
				if !ensureTrayIcon(inst, false) {
					scheduleReaddTimer(inst)
				}
			}
		}
		return 0
	case wmPowerBroadcast:
		if inst != nil && (wParam == pbtApmResumeAutomatic || wParam == pbtApmResumeSuspend) {
			if !ensureTrayIcon(inst, false) {
				scheduleReaddTimer(inst)
			} else {
				_, _, _ = procSetTimer.Call(hwnd, timerIDReadd, 2500, 0)
			}
		}
		return 1
	case wmDisplayChange, wmDpiChanged, wmSettingChange:
		if inst != nil {
			_, _, _ = procSetTimer.Call(hwnd, timerIDReadd, 2000, 0)
		}
		return 0
	case wmQueryEndSession:
		return 1
	case wmEndSession:
		if wParam != 0 && inst != nil {
			cleanupTrayResources(inst)
			inst.mu.Lock()
			exitCb := inst.onExit
			inst.mu.Unlock()
			if exitCb != nil {
				go exitCb()
			}
		}
		return 0
	case wmClose:
		if inst != nil {
			cleanupTrayResources(inst)
			deleteTrayInstance(hwnd)
		}
		_, _, _ = procDestroyWindow.Call(hwnd)
		return 0
	case wmDestroy:
		deleteTrayInstance(hwnd)
		_, _, _ = procPostQuitMessage.Call(0)
		return 0
	}
	ret, _, _ := procDefWindowProcW.Call(hwnd, uintptr(msg), wParam, lParam)
	return ret
}

func showTrayMenu(hwnd uintptr, inst *trayInstance) {
	if inst == nil {
		return
	}
	inst.mu.Lock()
	if inst.closing || inst.menuOpen {
		inst.mu.Unlock()
		return
	}
	inst.menuOpen = true
	inst.mu.Unlock()
	defer func() {
		inst.mu.Lock()
		inst.menuOpen = false
		inst.mu.Unlock()
	}()

	hMenu, _, _ := procCreatePopupMenu.Call()
	if hMenu == 0 {
		return
	}
	defer procDestroyMenu.Call(hMenu)

	appendItem := func(flags uintptr, id uintptr, label string) {
		var ptr uintptr
		if label != "" {
			u16, _ := syscall.UTF16PtrFromString(label)
			ptr = uintptr(unsafe.Pointer(u16))
		}
		_, _, _ = procAppendMenuW.Call(hMenu, flags, id, ptr)
	}
	appendItem(mfString, menuIDOpen, "管理画面を開く")
	appendItem(mfString, menuIDStopEngine, "エンジン終了 / VRAM 解放")
	appendItem(mfSeparator, 0, "")
	appendItem(mfString, menuIDExit, "終了")

	var pt point
	_, _, _ = procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	_, _, _ = procSetForegroundWindow.Call(hwnd)
	cmd, _, _ := procTrackPopupMenu.Call(
		hMenu,
		tpmRightButton|tpmReturnCmd,
		uintptr(pt.X),
		uintptr(pt.Y),
		0,
		hwnd,
		0,
	)
	_, _, _ = procPostMessageW.Call(hwnd, 0, 0, 0)

	inst.mu.Lock()
	openCb, stopCb, exitCb := inst.onOpen, inst.onStop, inst.onExit
	inst.mu.Unlock()
	switch cmd {
	case menuIDOpen:
		if openCb != nil {
			go openCb()
		}
	case menuIDStopEngine:
		if stopCb != nil {
			go stopCb()
		}
	case menuIDExit:
		if exitCb != nil {
			go exitCb()
		}
	}
}

// activateExistingTrayInstance locates a running Irodori Lab instance for the same data directory,
// asks it to restore its tray icon and re-open the management UI, and returns true if handled.
func activateExistingTrayInstance(instanceKey string) bool {
	if instanceKey == "" {
		return false
	}
	clsU16, err1 := syscall.UTF16PtrFromString(trayWindowClassName)
	keyU16, err2 := syscall.UTF16PtrFromString(instanceKey)
	if err1 != nil || err2 != nil {
		return false
	}
	hwnd, _, _ := procFindWindowW.Call(uintptr(unsafe.Pointer(clsU16)), uintptr(unsafe.Pointer(keyU16)))
	if hwnd == 0 {
		return false
	}
	var res uintptr
	ok, _, _ := procSendMessageTimeoutW.Call(
		hwnd,
		wmTrayActivate,
		0,
		0,
		smtoAbortIfHung,
		2000,
		uintptr(unsafe.Pointer(&res)),
	)
	return ok != 0 && res == 1
}

func startTray(instanceKey, tooltip string, onOpen func(), onStopEngine func(), onExit func()) (func(), bool) {
	if instanceKey == "" {
		instanceKey = "Irodori Lab"
	}

	ready := make(chan uintptr, 1)
	done := make(chan struct{})

	go func() {
		defer close(done)
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		hInst, _, _ := procGetModuleHandleW.Call(0)
		classPtr := registerTrayWindowClass(hInst)

		taskbarMsgName, _ := syscall.UTF16PtrFromString("TaskbarCreated")
		taskbarMsg, _, _ := procRegisterWindowMessageW.Call(uintptr(unsafe.Pointer(taskbarMsgName)))

		title, _ := syscall.UTF16PtrFromString(instanceKey)
		// Top-level hidden window (hwndParent=0) is required to receive TaskbarCreated broadcasts.
		hwnd, _, _ := procCreateWindowExW.Call(
			0,
			uintptr(unsafe.Pointer(classPtr)),
			uintptr(unsafe.Pointer(title)),
			0, 0, 0, 0, 0, 0, 0, hInst, 0,
		)
		if hwnd == 0 {
			ready <- 0
			return
		}

		allowWindowMessageUIPI(hwnd, uint32(taskbarMsg))
		allowWindowMessageUIPI(hwnd, wmTrayActivate)

		hIcon, owns := createTrayIconHandle()
		var nid notifyIconDataW
		nid.Size = uint32(unsafe.Sizeof(nid))
		nid.Hwnd = hwnd
		nid.ID = 1
		nid.Flags = nifMessage | nifIcon | nifTip
		nid.CallbackMessage = wmTrayCallback
		nid.Icon = hIcon
		tipU16, _ := syscall.UTF16FromString(tooltip)
		for i := 0; i < len(tipU16) && i < len(nid.Tip)-1; i++ {
			nid.Tip[i] = tipU16[i]
		}

		inst := &trayInstance{
			hwnd:              hwnd,
			nid:               nid,
			icon:              hIcon,
			ownsIcon:          owns,
			taskbarCreatedMsg: uint32(taskbarMsg),
			onOpen:            onOpen,
			onStop:            onStopEngine,
			onExit:            onExit,
		}
		setTrayInstance(hwnd, inst)

		if !ensureTrayIcon(inst, true) {
			scheduleReaddTimer(inst)
		}
		_, _, _ = procSetTimer.Call(hwnd, timerIDHealth, healthCheckIntervalMs, 0)

		ready <- hwnd

		var msg winMsg
		for {
			r, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
			if int32(r) <= 0 {
				break
			}
			_, _, _ = procTranslateMessage.Call(uintptr(unsafe.Pointer(&msg)))
			_, _, _ = procDispatchMessageW.Call(uintptr(unsafe.Pointer(&msg)))
		}
		cleanupTrayResources(inst)
		deleteTrayInstance(hwnd)
	}()

	hwnd := <-ready
	if hwnd == 0 {
		return func() {}, false
	}
	var once sync.Once
	stop := func() {
		once.Do(func() {
			_, _, _ = procPostMessageW.Call(hwnd, wmClose, 0, 0)
			<-done
		})
	}
	return stop, true
}
