//go:build windows

package win

import (
	"errors"
	"fmt"
	"math"
	"os"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

// AppWindow is an ordinary, focusable Edge (or Chrome) app-mode window: no tabs or address bar, its own
// profile, titled by its page. It shows the settings window and the installer. (The stretch card uses
// EdgeWindow instead, which is a no-focus floating window.)
type AppWindow struct {
	hwnd uintptr
	proc syscall.Handle
}

// OpenApp starts a window at url whose page title is `title`, sized so the page area is w x h CSS pixels
// and centred on the screen the mouse is on. It returns once the window is on screen and in front.
func OpenApp(browser, profile, url, title string, w, h int) (*AppWindow, error) {
	if browser == "" {
		return nil, errors.New("no browser found")
	}
	_ = os.MkdirAll(profile, 0o755)
	flags := []string{
		"--app=" + url, `--user-data-dir="` + profile + `"`,
		fmt.Sprintf("--window-size=%d,%d", w+16, h+48),
		"--no-first-run", "--no-default-browser-check", "--disable-extensions", "--disable-sync",
		"--disable-background-mode", "--disable-session-crashed-bubble", "--hide-crash-restore-bubble",
		"--disable-features=Translate,msEdgeSidebarV2,msEdgeSplitWindow,EdgeShoppingAssistant,CalculateNativeWinOcclusion",
		// The setup and settings pages are simple, so draw them in software. Some graphics drivers (and
		// virtual machines) show a browser window that is moved or hidden while it starts as a blank rectangle.
		"--disable-gpu", "--disable-renderer-backgrounding", "--disable-backgrounding-occluded-windows",
	}
	known := browserWindows() // so the new window can be told apart from any the person already has open
	si := new(syscall.StartupInfo)
	si.Cb = uint32(unsafe.Sizeof(*si))
	si.Flags = syscall.STARTF_USESHOWWINDOW
	si.ShowWindow = 1 // SW_SHOWNORMAL
	pi := new(syscall.ProcessInformation)
	cl, _ := syscall.UTF16FromString(`"` + browser + `" ` + strings.Join(flags, " "))
	if err := syscall.CreateProcess(nil, &cl[0], nil, nil, false, 0, nil, nil, si, pi); err != nil {
		return nil, fmt.Errorf("starting %s: %w", browser, err)
	}
	syscall.CloseHandle(pi.Thread)

	var hwnd uintptr
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(15 * time.Millisecond) {
		if hwnd = findWindow(title); hwnd != 0 {
			break
		}
		// The browser puts its window at the screen's corner as soon as it exists, before the page has
		// loaded. Send it out of sight until it has been sized and centred.
		for h, t := range browserWindows() {
			if _, old := known[h]; !old && strings.Contains(t, "127.0.0.1") {
				pSetWindowPos.Call(h, 0, uintptr(0xFFFFB1E0), uintptr(0xFFFFB1E0), 0, 0, swpNoSize|swpNoZOrder|swpNoActivate)
			}
		}
	}
	if hwnd == 0 {
		pTerminateProcess.Call(uintptr(pi.Process), 0)
		syscall.CloseHandle(pi.Process)
		return nil, errors.New("the window never appeared")
	}
	a := &AppWindow{hwnd: hwnd, proc: pi.Process}
	a.fitAndCenter(w, h)
	pShowWindow.Call(hwnd, 5) // SW_SHOW
	a.Focus()
	a.repaint()
	return a, nil
}

// fitAndCenter makes the page area w x h CSS pixels (the browser adds a title bar and borders, which
// differ with the Windows version and scale, so they're measured) and centres the window.
func (a *AppWindow) fitAndCenter(w, h int) {
	scale := dpiScale(a.hwnd)
	wantW, wantH := int32(math.Round(float64(w)*scale)), int32(math.Round(float64(h)*scale))
	wa := workArea()
	if wantW > wa.w()-40 {
		wantW = wa.w() - 40
	}
	if wantH > wa.h()-40 {
		wantH = wa.h() - 40
	}
	for pass := 0; pass < 3; pass++ {
		var wr rect
		pGetWindowRect.Call(a.hwnd, uintptr(unsafe.Pointer(&wr)))
		cw, ch := pageSize(a.hwnd)
		if cw == 0 || ch == 0 {
			cw, ch = wr.w()-int32(16*scale), wr.h()-int32(48*scale)
		}
		nw, nh := wr.w()-cw+wantW, wr.h()-ch+wantH
		x, y := wa.left+(wa.w()-nw)/2, wa.top+(wa.h()-nh)/2
		pSetWindowPos.Call(a.hwnd, 0, uintptr(x), uintptr(y), uintptr(nw), uintptr(nh), swpNoZOrder)
		time.Sleep(80 * time.Millisecond)
		if nw == wr.w() && nh == wr.h() {
			break
		}
	}
}

// repaint makes the browser draw its page: a window that was kept off screen while it loaded can come up
// blank until it is resized, so grow it by a pixel and put it back.
func (a *AppWindow) repaint() {
	time.Sleep(120 * time.Millisecond)
	var r rect
	pGetWindowRect.Call(a.hwnd, uintptr(unsafe.Pointer(&r)))
	pSetWindowPos.Call(a.hwnd, 0, uintptr(r.left), uintptr(r.top), uintptr(r.w()+1), uintptr(r.h()), swpNoZOrder|swpNoActivate)
	time.Sleep(60 * time.Millisecond)
	pSetWindowPos.Call(a.hwnd, 0, uintptr(r.left), uintptr(r.top), uintptr(r.w()), uintptr(r.h()), swpNoZOrder|swpNoActivate)
}

// Focus brings the window to the front (restoring it if it was minimised).
func (a *AppWindow) Focus() {
	pShowWindow.Call(a.hwnd, 9) // SW_RESTORE
	pSetForegroundWindow.Call(a.hwnd)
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
	if a.proc != 0 {
		// The browser exits with its last window. Give it a moment, then make sure it's gone.
		if r, _, _ := pWaitForSingleObject.Call(uintptr(a.proc), 3000); r != 0 {
			pTerminateProcess.Call(uintptr(a.proc), 0)
		}
		syscall.CloseHandle(a.proc)
		a.proc = 0
	}
}

// Close asks the window to close.
func (a *AppWindow) Close() {
	if a.Alive() {
		pPostMessageW.Call(a.hwnd, wmClose, 0, 0)
	}
}

// CloseTitled closes any window with exactly this title, and waits a moment for it to go. It clears away a
// settings window left behind by an earlier Noodle (one that was replaced by an update, say) so that only
// one is ever open. It reports whether there was one.
func CloseTitled(title string) bool {
	hwnd := findWindow(title)
	if hwnd == 0 {
		return false
	}
	pPostMessageW.Call(hwnd, wmClose, 0, 0)
	for i := 0; i < 40 && findWindow(title) == hwnd; i++ {
		time.Sleep(50 * time.Millisecond)
	}
	return true
}
