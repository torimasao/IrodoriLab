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
	"unsafe"
)

const (
	wmDestroy        = 0x0002
	wmClose          = 0x0010
	wmUser           = 0x0400
	wmTrayCallback   = wmUser + 42
	wmLButtonUp      = 0x0202
	wmLButtonDblClk  = 0x0203
	wmRButtonUp      = 0x0205
	wmContextMenu    = 0x007B
	nimAdd           = 0x00000000
	nimDelete        = 0x00000002
	nifMessage       = 0x00000001
	nifIcon          = 0x00000002
	nifTip           = 0x00000004
	mfString         = 0x00000000
	mfSeparator      = 0x00000800
	tpmRightButton   = 0x0002
	tpmReturnCmd     = 0x0100
	idiApplication   = 32512
	menuIDOpen       = 1001
	menuIDStopEngine = 1002
	menuIDExit       = 1003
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
	Size             uint32
	Hwnd             uintptr
	ID               uint32
	Flags            uint32
	CallbackMessage  uint32
	Icon             uintptr
	Tip              [128]uint16
	State            uint32
	StateMask        uint32
	Info             [256]uint16
	Version          uint32
	InfoTitle        [64]uint16
	InfoFlags        uint32
	GuidItem         [16]byte
	BalloonIcon      uintptr
}

func createTrayIconHandle() (uintptr, bool) {
	// Generate a crisp 32x32 teal rounded-square icon with a dark "I" emblem.
	img := image.NewNRGBA(image.Rect(0, 0, 32, 32))
	bg := color.NRGBA{R: 0x63, G: 0xd3, B: 0xc7, A: 0xff}
	fg := color.NRGBA{R: 0x09, G: 0x26, B: 0x26, A: 0xff}
	for y := 0; y < 32; y++ {
		for x := 0; x < 32; x++ {
			// Rounded corners (radius ~6)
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
	// Draw bold "I" letter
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
		user32 := syscall.NewLazyDLL("user32.dll")
		hIcon, _, _ := user32.NewProc("CreateIconFromResourceEx").Call(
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
	user32 := syscall.NewLazyDLL("user32.dll")
	hIcon, _, _ := user32.NewProc("LoadIconW").Call(0, uintptr(idiApplication))
	return hIcon, false
}

var (
	trayMu          sync.Mutex
	trayOnOpen      func()
	trayOnStop      func()
	trayOnExit      func()
	trayIconData    notifyIconDataW
	trayIconAdded   bool
	trayCustomIcon  uintptr
	trayOwnsIcon    bool
)

func trayWndProc(hwnd uintptr, msg uint32, wParam, lParam uintptr) uintptr {
	user32 := syscall.NewLazyDLL("user32.dll")
	switch msg {
	case wmTrayCallback:
		switch uint32(lParam & 0xffff) {
		case wmLButtonUp, wmLButtonDblClk:
			trayMu.Lock()
			cb := trayOnOpen
			trayMu.Unlock()
			if cb != nil {
				go cb()
			}
			return 0
		case wmRButtonUp, wmContextMenu:
			showTrayMenu(hwnd)
			return 0
		}
	case wmClose:
		trayMu.Lock()
		if trayIconAdded {
			shell32 := syscall.NewLazyDLL("shell32.dll")
			_, _, _ = shell32.NewProc("Shell_NotifyIconW").Call(nimDelete, uintptr(unsafe.Pointer(&trayIconData)))
			trayIconAdded = false
		}
		if trayOwnsIcon && trayCustomIcon != 0 {
			_, _, _ = user32.NewProc("DestroyIcon").Call(trayCustomIcon)
			trayCustomIcon = 0
			trayOwnsIcon = false
		}
		trayMu.Unlock()
		_, _, _ = user32.NewProc("DestroyWindow").Call(hwnd)
		return 0
	case wmDestroy:
		_, _, _ = user32.NewProc("PostQuitMessage").Call(0)
		return 0
	}
	ret, _, _ := user32.NewProc("DefWindowProcW").Call(hwnd, uintptr(msg), wParam, lParam)
	return ret
}

func showTrayMenu(hwnd uintptr) {
	user32 := syscall.NewLazyDLL("user32.dll")
	hMenu, _, _ := user32.NewProc("CreatePopupMenu").Call()
	if hMenu == 0 {
		return
	}
	defer user32.NewProc("DestroyMenu").Call(hMenu)

	appendItem := func(flags uintptr, id uintptr, label string) {
		var ptr uintptr
		if label != "" {
			u16, _ := syscall.UTF16PtrFromString(label)
			ptr = uintptr(unsafe.Pointer(u16))
		}
		_, _, _ = user32.NewProc("AppendMenuW").Call(hMenu, flags, id, ptr)
	}
	appendItem(mfString, menuIDOpen, "管理画面を開く")
	appendItem(mfString, menuIDStopEngine, "エンジン終了 / VRAM 解放")
	appendItem(mfSeparator, 0, "")
	appendItem(mfString, menuIDExit, "終了")

	var pt point
	_, _, _ = user32.NewProc("GetCursorPos").Call(uintptr(unsafe.Pointer(&pt)))
	_, _, _ = user32.NewProc("SetForegroundWindow").Call(hwnd)
	cmd, _, _ := user32.NewProc("TrackPopupMenu").Call(
		hMenu,
		tpmRightButton|tpmReturnCmd,
		uintptr(pt.X),
		uintptr(pt.Y),
		0,
		hwnd,
		0,
	)
	_, _, _ = user32.NewProc("PostMessageW").Call(hwnd, 0, 0, 0)

	trayMu.Lock()
	openCb, stopCb, exitCb := trayOnOpen, trayOnStop, trayOnExit
	trayMu.Unlock()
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

func startTray(tooltip string, onOpen func(), onStopEngine func(), onExit func()) (func(), bool) {
	trayMu.Lock()
	trayOnOpen = onOpen
	trayOnStop = onStopEngine
	trayOnExit = onExit
	trayMu.Unlock()

	ready := make(chan uintptr, 1)
	done := make(chan struct{})

	go func() {
		defer close(done)
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		kernel32 := syscall.NewLazyDLL("kernel32.dll")
		user32 := syscall.NewLazyDLL("user32.dll")
		shell32 := syscall.NewLazyDLL("shell32.dll")

		hInst, _, _ := kernel32.NewProc("GetModuleHandleW").Call(0)
		className, _ := syscall.UTF16PtrFromString("IrodoriLabTrayWindowClass")
		wc := wndClassExW{
			Size:      uint32(unsafe.Sizeof(wndClassExW{})),
			WndProc:   syscall.NewCallback(trayWndProc),
			Instance:  hInst,
			ClassName: className,
		}
		_, _, _ = user32.NewProc("RegisterClassExW").Call(uintptr(unsafe.Pointer(&wc)))

		title, _ := syscall.UTF16PtrFromString("Irodori Lab")
		hwnd, _, _ := user32.NewProc("CreateWindowExW").Call(
			0,
			uintptr(unsafe.Pointer(className)),
			uintptr(unsafe.Pointer(title)),
			0, 0, 0, 0, 0, 0, 0, hInst, 0,
		)
		if hwnd == 0 {
			ready <- 0
			return
		}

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
		ok, _, _ := shell32.NewProc("Shell_NotifyIconW").Call(nimAdd, uintptr(unsafe.Pointer(&nid)))
		trayMu.Lock()
		trayIconData = nid
		trayIconAdded = ok != 0
		trayCustomIcon = hIcon
		trayOwnsIcon = owns
		trayMu.Unlock()

		ready <- hwnd

		var msg winMsg
		getMsg := user32.NewProc("GetMessageW")
		transMsg := user32.NewProc("TranslateMessage")
		dispMsg := user32.NewProc("DispatchMessageW")
		for {
			r, _, _ := getMsg.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
			if int32(r) <= 0 {
				break
			}
			_, _, _ = transMsg.Call(uintptr(unsafe.Pointer(&msg)))
			_, _, _ = dispMsg.Call(uintptr(unsafe.Pointer(&msg)))
		}
	}()

	hwnd := <-ready
	if hwnd == 0 {
		return func() {}, false
	}
	var once sync.Once
	stop := func() {
		once.Do(func() {
			user32 := syscall.NewLazyDLL("user32.dll")
			_, _, _ = user32.NewProc("PostMessageW").Call(hwnd, wmClose, 0, 0)
			<-done
		})
	}
	return stop, true
}
