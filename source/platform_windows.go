//go:build windows

package main

import (
	"fmt"
	"os/exec"
	"runtime"
	"sync"
	"syscall"
	"unsafe"
)

func platformProcess(c *exec.Cmd) { c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true} }
func openURL(url string) error {
	return exec.Command("rundll32.exe", "url.dll,FileProtocolHandler", url).Start()
}
func showError(message string) {
	u := syscall.NewLazyDLL("user32.dll")
	m, _ := syscall.UTF16PtrFromString(message)
	t, _ := syscall.UTF16PtrFromString("Irodori Lab")
	_, _, _ = u.NewProc("MessageBoxW").Call(0, uintptr(unsafe.Pointer(m)), uintptr(unsafe.Pointer(t)), 0x10)
}

type openFileName struct {
	Size            uint32
	Owner           uintptr
	Instance        uintptr
	Filter          *uint16
	CustomFilter    *uint16
	MaxCustomFilter uint32
	FilterIndex     uint32
	File            *uint16
	MaxFile         uint32
	FileTitle       *uint16
	MaxFileTitle    uint32
	InitialDir      *uint16
	Title           *uint16
	Flags           uint32
	FileOffset      uint16
	FileExtension   uint16
	DefaultExt      *uint16
	CustData        uintptr
	Hook            uintptr
	TemplateName    *uint16
	Reserved        unsafe.Pointer
	Reserved2       uint32
	FlagsEx         uint32
}

type browseInfo struct {
	HwndOwner      uintptr
	PidlRoot       uintptr
	PszDisplayName *uint16
	LpszTitle      *uint16
	UlFlags        uint32
	Lpfn           uintptr
	LParam         uintptr
	IImage         int32
}

func chooseFolder(titleText string) (string, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	ole32 := syscall.NewLazyDLL("ole32.dll")
	shell32 := syscall.NewLazyDLL("shell32.dll")
	// COINIT_APARTMENTTHREADED = 0x2
	hr, _, _ := ole32.NewProc("CoInitializeEx").Call(0, 0x2)
	if hr == 0 || hr == 1 {
		defer ole32.NewProc("CoUninitialize").Call()
	}
	title, _ := syscall.UTF16PtrFromString(titleText)
	display := make([]uint16, 260)
	bi := browseInfo{
		PszDisplayName: &display[0],
		LpszTitle:      title,
		UlFlags:        0x00000001 | 0x00000040, // BIF_RETURNONLYFSDIRS | BIF_NEWDIALOGSTYLE
	}
	pidl, _, _ := shell32.NewProc("SHBrowseForFolderW").Call(uintptr(unsafe.Pointer(&bi)))
	if pidl == 0 {
		return "", nil
	}
	defer ole32.NewProc("CoTaskMemFree").Call(pidl)
	pathBuf := make([]uint16, 32768)
	ok, _, _ := shell32.NewProc("SHGetPathFromIDListW").Call(pidl, uintptr(unsafe.Pointer(&pathBuf[0])))
	if ok == 0 {
		return "", nil
	}
	return syscall.UTF16ToString(pathBuf), nil
}

func chooseFile(kind string) (string, error) {
	if kind == "source" {
		return chooseFolder("Irodori-TTS ソースフォルダーを選択（irodori_tts の親フォルダー）")
	}
	if kind == "cache" {
		return chooseFolder("Hugging Face キャッシュフォルダー（HF_HOME）を選択")
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	patterns := map[string]string{
		"python":     "Python executable\x00python*.exe\x00All files\x00*.*\x00\x00",
		"speech_cpp": "speech.cpp executable\x00speech*.exe\x00All files\x00*.*\x00\x00",
		"ffmpeg":     "FFmpeg executable\x00ffmpeg*.exe\x00All files\x00*.*\x00\x00",
		"checkpoint": "Safetensors\x00*.safetensors\x00\x00",
		"reference":  "Audio\x00*.wav;*.flac;*.mp3;*.ogg;*.m4a;*.opus\x00All files\x00*.*\x00\x00",
	}
	raw := patterns[kind]
	filter := make([]uint16, len(raw))
	for i := range raw {
		filter[i] = uint16(raw[i])
	}
	buffer := make([]uint16, 32768)
	title, _ := syscall.UTF16PtrFromString("Irodori Lab - " + kind)
	ofn := openFileName{Filter: &filter[0], FilterIndex: 1, File: &buffer[0], MaxFile: uint32(len(buffer)), Title: title, Flags: 0x00080000 | 0x00001000 | 0x00000800 | 0x00000008}
	ofn.Size = uint32(unsafe.Sizeof(ofn))
	dll := syscall.NewLazyDLL("comdlg32.dll")
	r, _, _ := dll.NewProc("GetOpenFileNameW").Call(uintptr(unsafe.Pointer(&ofn)))
	if r == 0 {
		code, _, _ := dll.NewProc("CommDlgExtendedError").Call()
		if code != 0 {
			return "", fmt.Errorf("File picker error: 0x%x", code)
		}
		return "", nil
	}
	return syscall.UTF16ToString(buffer), nil
}

// A dedicated Windows Job Object owns ONLY the Python engine and descendants.
// Closing the parent process also closes this handle and releases CUDA memory.
type jobBasicLimits struct {
	ProcessUserTime    int64
	JobUserTime        int64
	Flags              uint32
	MinimumWorkingSet  uintptr
	MaximumWorkingSet  uintptr
	ActiveProcessLimit uint32
	Affinity           uintptr
	PriorityClass      uint32
	SchedulingClass    uint32
}
type jobExtendedLimits struct {
	Basic                 jobBasicLimits
	IO                    [6]uint64
	ProcessMemoryLimit    uintptr
	JobMemoryLimit        uintptr
	PeakProcessMemoryUsed uintptr
	PeakJobMemoryUsed     uintptr
}

func platformAfterStart(cmd *exec.Cmd) (func(), error) {
	kernel := syscall.NewLazyDLL("kernel32.dll")
	job, _, err := kernel.NewProc("CreateJobObjectW").Call(0, 0)
	if job == 0 {
		return nil, fmt.Errorf("CreateJobObject: %v", err)
	}
	var limits jobExtendedLimits
	limits.Basic.Flags = 0x00002000 // JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	ok, _, err := kernel.NewProc("SetInformationJobObject").Call(job, 9, uintptr(unsafe.Pointer(&limits)), unsafe.Sizeof(limits))
	if ok == 0 {
		_ = syscall.CloseHandle(syscall.Handle(job))
		return nil, fmt.Errorf("SetInformationJobObject: %v", err)
	}
	process, _, err := kernel.NewProc("OpenProcess").Call(0x0101, 0, uintptr(cmd.Process.Pid))
	if process == 0 {
		_ = syscall.CloseHandle(syscall.Handle(job))
		return nil, fmt.Errorf("OpenProcess: %v", err)
	}
	ok, _, err = kernel.NewProc("AssignProcessToJobObject").Call(job, process)
	_ = syscall.CloseHandle(syscall.Handle(process))
	if ok == 0 {
		_ = syscall.CloseHandle(syscall.Handle(job))
		return nil, fmt.Errorf("AssignProcessToJobObject: %v", err)
	}
	var once sync.Once
	return func() { once.Do(func() { _ = syscall.CloseHandle(syscall.Handle(job)) }) }, nil
}
