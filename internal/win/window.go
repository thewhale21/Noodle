//go:build windows

package win

import (
	"time"
	"unsafe"
)

var pSetLayeredWindowAttributes = user32.NewProc("SetLayeredWindowAttributes")

const (
	wsPopup     = 0x80000000
	wsExTopmost = 0x00000008
)

// AppWindow is an ordinary window with a page in it: the settings window or the installer.
type AppWindow struct {
	hwnd uintptr
}

// Focus brings the window to the front (restoring it if it was minimised).
func (a *AppWindow) Focus() {
	pShowWindow.Call(a.hwnd, 9) // SW_RESTORE
	// Windows can refuse to let us take over from another program's window. Going topmost for an instant
	// still lifts the window above the rest, so it never opens out of sight.
	pSetWindowPos.Call(a.hwnd, ^uintptr(0), 0, 0, 0, 0, 0x0001|0x0002|swpNoActivate) // HWND_TOPMOST, SWP_NOSIZE, SWP_NOMOVE
	pSetWindowPos.Call(a.hwnd, ^uintptr(1), 0, 0, 0, 0, 0x0001|0x0002|swpNoActivate) // HWND_NOTOPMOST
	pSetForegroundWindow.Call(a.hwnd)
}

// LetOthersComeForward lets the next program that asks bring its window to the front. It works while we're the
// one in front, or were just started by it.
func LetOthersComeForward() {
	user32.NewProc("AllowSetForegroundWindow").Call(0xFFFFFFFF) // ASFW_ANY
}

func (a *AppWindow) Alive() bool {
	if a == nil || a.hwnd == 0 {
		return false
	}
	r, _, _ := pIsWindow.Call(a.hwnd)
	return r != 0
}

// Wait blocks until the window has been closed.
func (a *AppWindow) Wait() {
	for a.Alive() {
		time.Sleep(250 * time.Millisecond)
	}
}

// Close asks the window to close.
func (a *AppWindow) Close() {
	if a.Alive() {
		pPostMessageW.Call(a.hwnd, wmClose, 0, 0)
	}
}

// monitorRect is the whole screen area of the monitor that holds most of r.
func monitorRect(r rect) rect {
	cx, cy := (r.left+r.right)/2, (r.top+r.bottom)/2
	mon, _, _ := pMonitorFromPoint.Call(uintptr(uint64(uint32(cy))<<32|uint64(uint32(cx))), 2)
	mi := monitorInfo{cbSize: uint32(unsafe.Sizeof(monitorInfo{}))}
	if ok, _, _ := pGetMonitorInfoW.Call(mon, uintptr(unsafe.Pointer(&mi))); ok != 0 {
		return mi.rcMonitor
	}
	return r
}

// workArea is the usable area (taskbar excluded) of the monitor the mouse is on.
func workArea() rect {
	var pt point
	pGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	// POINT is passed by value: one 64-bit register on x64 and ARM64, x in the low half.
	mon, _, _ := pMonitorFromPoint.Call(uintptr(uint64(uint32(pt.y))<<32|uint64(uint32(pt.x))), 2) // MONITOR_DEFAULTTONEAREST
	mi := monitorInfo{cbSize: uint32(unsafe.Sizeof(monitorInfo{}))}
	if r, _, _ := pGetMonitorInfoW.Call(mon, uintptr(unsafe.Pointer(&mi))); r != 0 {
		return mi.rcWork
	}
	var r rect
	pSystemParametersInfoW.Call(spiGetWorkArea, 0, uintptr(unsafe.Pointer(&r)), 0)
	return r
}
