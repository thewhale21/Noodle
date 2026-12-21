//go:build windows

package win

import (
	"errors"
	"fmt"
	"math"
	"os"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"noodle/internal/cardhost"
)

// EdgeWindow shows the card in a Microsoft Edge (or Chrome) app-mode window: no tabs or address bar,
// its own throw-away profile. The window is launched minimised without activation, found by its page
// title, then made a no-focus tool window that floats in the screen corner, so it can't steal the
// keyboard from your terminal or editor or show up in Alt+Tab or the taskbar.
type EdgeWindow struct {
	Browser string // path to msedge.exe or chrome.exe
	Profile string // --user-data-dir
	Debug   func(string)

	mu   sync.Mutex
	hwnd uintptr
	proc syscall.Handle
}

func (w *EdgeWindow) debug(f string, a ...any) {
	if w.Debug != nil {
		w.Debug(fmt.Sprintf(f, a...))
	}
}

func (w *EdgeWindow) args(url string, g cardhost.Geometry) string {
	flags := []string{
		"--app=" + url,
		`--user-data-dir="` + w.Profile + `"`,
		fmt.Sprintf("--window-size=%d,%d", int(g.W), int(g.H)+40),
		"--no-first-run", "--no-default-browser-check", "--disable-extensions", "--disable-sync",
		"--disable-background-mode", "--disable-session-crashed-bubble", "--hide-crash-restore-bubble",
		"--disable-features=Translate,msEdgeSidebarV2,msEdgeSplitWindow,EdgeShoppingAssistant",
		"--autoplay-policy=no-user-gesture-required",
	}
	return `"` + w.Browser + `" ` + strings.Join(flags, " ")
}

func (w *EdgeWindow) Open(url, title string, g cardhost.Geometry) error {
	if w.Browser == "" {
		return errors.New("no browser found for the card window")
	}
	_ = os.MkdirAll(w.Profile, 0o755)

	si := new(syscall.StartupInfo)
	si.Cb = uint32(unsafe.Sizeof(*si))
	si.Flags = syscall.STARTF_USESHOWWINDOW
	si.ShowWindow = swShowMinNoActive // start minimised and don't activate: no focus flash
	pi := new(syscall.ProcessInformation)
	cl, _ := syscall.UTF16FromString(w.args(url, g))
	if err := syscall.CreateProcess(nil, &cl[0], nil, nil, false, 0, nil, nil, si, pi); err != nil {
		return fmt.Errorf("starting %s: %w", w.Browser, err)
	}
	syscall.CloseHandle(pi.Thread)

	var hwnd uintptr
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(60 * time.Millisecond) {
		if hwnd = findWindow(title); hwnd != 0 {
			break
		}
	}
	if hwnd == 0 {
		pTerminateProcess.Call(uintptr(pi.Process), 0)
		syscall.CloseHandle(pi.Process)
		return errors.New("the card window never appeared")
	}

	w.mu.Lock()
	w.hwnd, w.proc = hwnd, pi.Process
	w.mu.Unlock()

	// Make it a floating no-focus tool window before it is shown.
	pShowWindow.Call(hwnd, swHide)
	ex, _, _ := pGetWindowLongPtrW.Call(hwnd, gwlExStyleIdx)
	ex = (ex | wsExNoActivate | wsExToolWindow) &^ wsExAppWindow
	pSetWindowLongPtrW.Call(hwnd, gwlExStyleIdx, ex)

	// A first guess at the outer size (page area plus title bar and borders), at the right corner. Fit corrects it.
	scale := dpiScale(hwnd)
	ow := int32(math.Round(g.W*scale)) + int32(16*scale)
	oh := int32(math.Round(g.H*scale)) + int32(48*scale)
	wa := workArea()
	x := wa.right - ow
	if !g.AnchorRight {
		x = wa.left
	}
	y := wa.top
	if !g.AnchorTop {
		y = wa.bottom - oh
	}
	wp := windowPlacement{showCmd: swShowNoActivate, rcNormal: rect{x, y, x + ow, y + oh}}
	wp.length = uint32(unsafe.Sizeof(wp))
	pSetWindowPlacement.Call(hwnd, uintptr(unsafe.Pointer(&wp)))
	pSetWindowPos.Call(hwnd, ^uintptr(0), 0, 0, 0, 0, swpNoMove|swpNoSize|swpNoActivate|swpShowWindow) // HWND_TOPMOST
	time.Sleep(120 * time.Millisecond)
	w.Fit(g)
	w.debug("card window up: %s", title)
	return nil
}

// Fit sizes the window so the page area is g.W x g.H CSS pixels, keeping the edges nearest the screen
// corner where they are. The extra the browser adds (title bar, borders) is measured from the real
// page widget rather than guessed, since it differs with the Windows version and scale.
func (w *EdgeWindow) Fit(g cardhost.Geometry) {
	w.mu.Lock()
	hwnd := w.hwnd
	w.mu.Unlock()
	if hwnd == 0 {
		return
	}
	scale := dpiScale(hwnd)
	defer w.clip(hwnd, g, scale)
	wantW, wantH := int32(math.Round(g.W*scale)), int32(math.Round(g.H*scale))
	for pass := 0; pass < 3; pass++ {
		var wr rect
		pGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&wr)))
		cw, ch := pageSize(hwnd)
		if cw == 0 || ch == 0 { // page widget not found: assume a typical title bar
			cw, ch = wr.w()-int32(16*scale), wr.h()-int32(48*scale)
		}
		nw, nh := wr.w()-cw+wantW, wr.h()-ch+wantH
		if nw == wr.w() && nh == wr.h() {
			return
		}
		x := wr.left
		if g.AnchorRight {
			x = wr.right - nw
		}
		y := wr.top
		if !g.AnchorTop {
			y = wr.bottom - nh
		}
		pSetWindowPos.Call(hwnd, 0, uintptr(x), uintptr(y), uintptr(nw), uintptr(nh), swpNoZOrder|swpNoActivate)
		time.Sleep(80 * time.Millisecond)
	}
}

// clip cuts the window down to the card's own rounded rectangle, which hides the title bar, the border
// and the page's margin, so only the card shows. The page background is set to the card colour (see
// cardsrv), so the few pixels at the rounded corners match the card rather than showing white.
func (w *EdgeWindow) clip(hwnd uintptr, g cardhost.Geometry, scale float64) {
	if g.Pad <= 0 || g.W <= 0 {
		return
	}
	findMu.Lock()
	findResult = 0
	pEnumChildWindows.Call(hwnd, childCB, 0)
	page := findResult
	findMu.Unlock()
	if page == 0 {
		return
	}
	// Where the page area sits inside the window, in window coordinates.
	origin := point{0, 0}
	pClientToScreen.Call(page, uintptr(unsafe.Pointer(&origin)))
	var wr rect
	pGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&wr)))
	ox, oy := origin.x-wr.left, origin.y-wr.top
	pad := int32(math.Round(g.Pad * scale))
	pw, ph := pageSize(hwnd)
	if pw == 0 || ph == 0 {
		return
	}
	d := int32(math.Round(2 * g.Radius * scale))
	rgn, _, _ := pCreateRoundRectRgn.Call(uintptr(ox+pad), uintptr(oy+pad), uintptr(ox+pw-pad+1), uintptr(oy+ph-pad+1), uintptr(d), uintptr(d))
	if rgn != 0 {
		pSetWindowRgn.Call(hwnd, rgn, 1) // the window now owns the region
	}
}

func (w *EdgeWindow) Alive() bool {
	w.mu.Lock()
	hwnd := w.hwnd
	w.mu.Unlock()
	if hwnd == 0 {
		return false
	}
	r, _, _ := pIsWindow.Call(hwnd)
	return r != 0
}

// Close asks the window to close, and ends the browser if it doesn't.
func (w *EdgeWindow) Close() {
	w.mu.Lock()
	hwnd, proc := w.hwnd, w.proc
	w.hwnd, w.proc = 0, 0
	w.mu.Unlock()
	if hwnd == 0 {
		return
	}
	pPostMessageW.Call(hwnd, wmClose, 0, 0)
	go func() {
		for i := 0; i < 40; i++ {
			if r, _, _ := pIsWindow.Call(hwnd); r == 0 {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		if r, _, _ := pIsWindow.Call(hwnd); r != 0 && proc != 0 {
			pTerminateProcess.Call(uintptr(proc), 0)
		}
		if proc != 0 {
			syscall.CloseHandle(proc)
		}
	}()
}

// ---- Finding windows ----

var (
	findMu     sync.Mutex
	findTitle  string
	findResult uintptr
	findCB     = syscall.NewCallback(func(hwnd, _ uintptr) uintptr {
		var buf [256]uint16
		n, _, _ := pGetWindowTextW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
		if n > 0 && strings.Contains(syscall.UTF16ToString(buf[:n]), findTitle) {
			findResult = hwnd
			return 0 // stop
		}
		return 1
	})
	childCB = syscall.NewCallback(func(hwnd, _ uintptr) uintptr {
		var buf [128]uint16
		n, _, _ := pGetClassNameW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
		if syscall.UTF16ToString(buf[:n]) == "Chrome_RenderWidgetHostHWND" {
			findResult = hwnd
			return 0
		}
		return 1
	})
)

func findWindow(title string) uintptr {
	findMu.Lock()
	defer findMu.Unlock()
	findTitle, findResult = title, 0
	pEnumWindows.Call(findCB, 0)
	return findResult
}

// pageSize is the size in pixels of the browser's page area inside a window, or 0,0 if it can't be found.
func pageSize(hwnd uintptr) (int32, int32) {
	findMu.Lock()
	defer findMu.Unlock()
	findResult = 0
	pEnumChildWindows.Call(hwnd, childCB, 0)
	if findResult == 0 {
		return 0, 0
	}
	var r rect
	pGetClientRect.Call(findResult, uintptr(unsafe.Pointer(&r)))
	return r.w(), r.h()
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
