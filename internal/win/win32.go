//go:build windows

// Package win holds everything Windows-specific: the tray icon, the browser window that shows the card,
// idle and call detection, and the registry/shortcut/process helpers the installer uses.
// Standard library only (raw Win32 calls through syscall), so it builds without any downloads.
package win

import (
	"fmt"
	"syscall"
	"unsafe"
)

var (
	user32              = syscall.NewLazyDLL("user32.dll")
	gdi32               = syscall.NewLazyDLL("gdi32.dll")
	pCreateRoundRectRgn = gdi32.NewProc("CreateRoundRectRgn")
	pSetWindowRgn       = user32.NewProc("SetWindowRgn")
	pGetWindowRgn       = user32.NewProc("GetWindowRgn")
	pIsWindowVisible    = user32.NewProc("IsWindowVisible")
	pCreateRectRgn      = gdi32.NewProc("CreateRectRgn")
	pDeleteObject       = gdi32.NewProc("DeleteObject")
	pGetRgnBox          = gdi32.NewProc("GetRgnBox")
	pClientToScreen     = user32.NewProc("ClientToScreen")
	kernel32            = syscall.NewLazyDLL("kernel32.dll")
	shell32             = syscall.NewLazyDLL("shell32.dll")
	advapi32            = syscall.NewLazyDLL("advapi32.dll")
	ole32               = syscall.NewLazyDLL("ole32.dll")

	pRegisterClassExW       = user32.NewProc("RegisterClassExW")
	pCreateWindowExW        = user32.NewProc("CreateWindowExW")
	pDefWindowProcW         = user32.NewProc("DefWindowProcW")
	pDestroyWindow          = user32.NewProc("DestroyWindow")
	pGetMessageW            = user32.NewProc("GetMessageW")
	pTranslateMessage       = user32.NewProc("TranslateMessage")
	pDispatchMessageW       = user32.NewProc("DispatchMessageW")
	pPostMessageW           = user32.NewProc("PostMessageW")
	pPostQuitMessage        = user32.NewProc("PostQuitMessage")
	pCreatePopupMenu        = user32.NewProc("CreatePopupMenu")
	pAppendMenuW            = user32.NewProc("AppendMenuW")
	pTrackPopupMenu         = user32.NewProc("TrackPopupMenu")
	pDestroyMenu            = user32.NewProc("DestroyMenu")
	pSetForegroundWindow    = user32.NewProc("SetForegroundWindow")
	pGetForegroundWindow    = user32.NewProc("GetForegroundWindow")
	pGetCursorPos           = user32.NewProc("GetCursorPos")
	pLoadImageW             = user32.NewProc("LoadImageW")
	pDestroyIcon            = user32.NewProc("DestroyIcon")
	pEnumWindows            = user32.NewProc("EnumWindows")
	pEnumChildWindows       = user32.NewProc("EnumChildWindows")
	pGetWindowTextW         = user32.NewProc("GetWindowTextW")
	pGetClassNameW          = user32.NewProc("GetClassNameW")
	pIsWindow               = user32.NewProc("IsWindow")
	pGetWindowRect          = user32.NewProc("GetWindowRect")
	pGetClientRect          = user32.NewProc("GetClientRect")
	pSetWindowPos           = user32.NewProc("SetWindowPos")
	pShowWindow             = user32.NewProc("ShowWindow")
	pSetWindowPlacement     = user32.NewProc("SetWindowPlacement")
	pGetWindowLongPtrW      = user32.NewProc("GetWindowLongPtrW")
	pSetWindowLongPtrW      = user32.NewProc("SetWindowLongPtrW")
	pMonitorFromPoint       = user32.NewProc("MonitorFromPoint")
	pGetMonitorInfoW        = user32.NewProc("GetMonitorInfoW")
	pMessageBoxW            = user32.NewProc("MessageBoxW")
	pSystemParametersInfoW  = user32.NewProc("SystemParametersInfoW")
	pRegisterWindowMessageW = user32.NewProc("RegisterWindowMessageW")
	pGetLastInputInfo       = user32.NewProc("GetLastInputInfo")
	pGetDpiForWindow        = user32.NewProc("GetDpiForWindow")
	pSetDpiAwarenessContext = user32.NewProc("SetProcessDpiAwarenessContext")
	pSetProcessDPIAware     = user32.NewProc("SetProcessDPIAware")
	pGetSystemMetrics       = user32.NewProc("GetSystemMetrics")

	pGetModuleHandleW    = kernel32.NewProc("GetModuleHandleW")
	pGetTickCount        = kernel32.NewProc("GetTickCount")
	pCreateMutexW        = kernel32.NewProc("CreateMutexW")
	pTerminateProcess    = kernel32.NewProc("TerminateProcess")
	pWaitForSingleObject = kernel32.NewProc("WaitForSingleObject")
	pCreateProcessW      = kernel32.NewProc("CreateProcessW")

	pShellNotifyIconW = shell32.NewProc("Shell_NotifyIconW")

	pRegCreateKeyExW = advapi32.NewProc("RegCreateKeyExW")
	pRegSetValueExW  = advapi32.NewProc("RegSetValueExW")
	pRegDeleteValueW = advapi32.NewProc("RegDeleteValueW")
	pRegDeleteTreeW  = advapi32.NewProc("RegDeleteTreeW")

	pCoInitializeEx   = ole32.NewProc("CoInitializeEx")
	pCoUninitialize   = ole32.NewProc("CoUninitialize")
	pCoCreateInstance = ole32.NewProc("CoCreateInstance")
)

const (
	wmNull        = 0x0000
	wmClose       = 0x0010
	wmDestroy     = 0x0002
	wmLButtonUp   = 0x0202
	wmRButtonUp   = 0x0205
	wmContextMenu = 0x007B
	wmApp         = 0x8000

	swHide            = 0
	swShowNoActivate  = 4
	swShowMinNoActive = 7

	swpNoSize     = 0x0001
	swpNoMove     = 0x0002
	swpNoZOrder   = 0x0004
	swpNoActivate = 0x0010
	swpShowWindow = 0x0040

	wsExToolWindow = 0x00000080
	wsExNoActivate = 0x08000000
	wsExAppWindow  = 0x00040000

	mfString    = 0x0000
	mfGrayed    = 0x0001
	mfChecked   = 0x0008
	mfPopup     = 0x0010
	mfSeparator = 0x0800

	tpmRightButton = 0x0002
	tpmReturnCmd   = 0x0100

	mbYesNo         = 0x00000004
	mbOK            = 0x00000000
	mbIconError     = 0x00000010
	mbIconQuestion  = 0x00000020
	mbIconInfo      = 0x00000040
	mbSetForeground = 0x00010000
	idYes           = 6

	nimAdd     = 0
	nimModify  = 1
	nimDelete  = 2
	nifMessage = 0x1
	nifIcon    = 0x2
	nifTip     = 0x4

	spiGetWorkArea            = 0x0030
	spiGetClientAreaAnimation = 0x1042

	imageIcon      = 1
	lrLoadFromFile = 0x0010

	errorAlreadyExists = 183
)

// GWL_EXSTYLE is -20; as an unsigned argument that is ^19.
var gwlExStyleIdx = ^uintptr(19)

func u16(s string) *uint16 {
	p, _ := syscall.UTF16PtrFromString(s)
	return p
}

type point struct{ x, y int32 }
type rect struct{ left, top, right, bottom int32 }

func (r rect) w() int32 { return r.right - r.left }
func (r rect) h() int32 { return r.bottom - r.top }

type monitorInfo struct {
	cbSize    uint32
	rcMonitor rect
	rcWork    rect
	dwFlags   uint32
}

type windowPlacement struct {
	length, flags, showCmd uint32
	ptMin, ptMax           point
	rcNormal               rect
}

type msg struct {
	hwnd    uintptr
	message uint32
	wParam  uintptr
	lParam  uintptr
	time    uint32
	pt      point
	private uint32
}

type wndClassEx struct {
	cbSize        uint32
	style         uint32
	lpfnWndProc   uintptr
	cbClsExtra    int32
	cbWndExtra    int32
	hInstance     uintptr
	hIcon         uintptr
	hCursor       uintptr
	hbrBackground uintptr
	lpszMenuName  *uint16
	lpszClassName *uint16
	hIconSm       uintptr
}

type lastInputInfo struct{ cbSize, dwTime uint32 }

type guid struct {
	d1 uint32
	d2 uint16
	d3 uint16
	d4 [8]byte
}

type notifyIconData struct {
	cbSize           uint32
	hWnd             uintptr
	uID              uint32
	uFlags           uint32
	uCallbackMessage uint32
	hIcon            uintptr
	szTip            [128]uint16
	dwState          uint32
	dwStateMask      uint32
	szInfo           [256]uint16
	uVersion         uint32
	szInfoTitle      [64]uint16
	dwInfoFlags      uint32
	guidItem         guid
	hBalloonIcon     uintptr
}

// MessageBox shows a modal box and returns the button id (6 = Yes).
func messageBox(title, text string, flags uint32) int {
	r, _, _ := pMessageBoxW.Call(0, uintptr(unsafe.Pointer(u16(text))), uintptr(unsafe.Pointer(u16(title))), uintptr(flags|mbSetForeground))
	return int(r)
}

// Info shows an information box.
func Info(title, text string) { messageBox(title, text, mbOK|mbIconInfo) }

// Error shows an error box.
func Error(title, text string) { messageBox(title, text, mbOK|mbIconError) }

// Confirm asks a Yes/No question.
func Confirm(title, text string) bool {
	return messageBox(title, text, mbYesNo|mbIconQuestion) == idYes
}

// InitDPI makes the process per-monitor DPI aware, so every coordinate below is in physical pixels.
// Call it before creating any window.
func InitDPI() {
	if r, _, _ := pSetDpiAwarenessContext.Call(^uintptr(3)); r != 0 { // DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2 = -4
		return
	}
	pSetProcessDPIAware.Call()
}

func dpiScale(hwnd uintptr) float64 {
	if pGetDpiForWindow.Find() == nil {
		if r, _, _ := pGetDpiForWindow.Call(hwnd); r != 0 {
			return float64(r) / 96
		}
	}
	return 1
}

// AnimationsOn reports Windows' "Show animations in Windows" setting.
func AnimationsOn() bool {
	var on int32 = 1
	if r, _, _ := pSystemParametersInfoW.Call(spiGetClientAreaAnimation, 0, uintptr(unsafe.Pointer(&on)), 0); r == 0 {
		return true
	}
	return on != 0
}

// IdleSeconds is the time since the last keyboard or mouse input.
func IdleSeconds() float64 {
	li := lastInputInfo{cbSize: uint32(unsafe.Sizeof(lastInputInfo{}))}
	if r, _, _ := pGetLastInputInfo.Call(uintptr(unsafe.Pointer(&li))); r == 0 {
		return 0
	}
	tick, _, _ := pGetTickCount.Call()
	return float64(uint32(tick)-li.dwTime) / 1000
}

// SingleInstance takes a per-session mutex. It returns false when another Noodle already holds it.
func SingleInstance(name string) bool {
	h, _, err := pCreateMutexW.Call(0, 0, uintptr(unsafe.Pointer(u16(name))))
	if h == 0 {
		return true // can't tell; carry on
	}
	if en, ok := err.(syscall.Errno); ok && en == errorAlreadyExists {
		return false
	}
	return true // the handle stays open for the life of the process
}

func lastErr(r uintptr, what string) error {
	if r == 0 {
		return nil
	}
	return fmt.Errorf("%s failed (error %d)", what, r)
}
