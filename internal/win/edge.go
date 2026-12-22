//go:build windows

package win

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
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
	Screen  func() string // which screen cards go on, see screenArea; nil means the main one

	mu         sync.Mutex
	hwnd       uintptr
	proc       syscall.Handle
	geom       cardhost.Geometry // what the clip is cut to, re-applied if the browser wipes it
	clipD      bool
	want       rect  // the bounding box our clip should have, in window coordinates
	anim       int32 // >0 while the frame is following the card
	animGen    int32
	exiting    bool
	exitFrom   rect
	closing    chan struct{}
	parked     bool    // out of sight, waiting for the next card
	fastOK     bool    // the extras below were measured, so a resize can be done in one step
	ncW, ncH   int32   // browser window size minus its page area
	offX, offY int32   // where the browser window sits inside the host
	host       uintptr // the frameless window the browser window sits inside, when that worked
}

func (w *EdgeWindow) debug(f string, a ...any) {
	if w.Debug != nil {
		w.Debug(fmt.Sprintf(f, a...))
	}
}

// area is the usable part of the screen the card goes on.
func (w *EdgeWindow) area() rect {
	if w.Screen == nil {
		return screenArea("main")
	}
	return screenArea(w.Screen())
}

func (w *EdgeWindow) args(url string, g cardhost.Geometry) string {
	flags := []string{
		"--app=" + url,
		`--user-data-dir="` + w.Profile + `"`,
		fmt.Sprintf("--window-size=%d,%d", int(g.W), int(g.H)+40),
		"--no-first-run", "--no-default-browser-check", "--disable-extensions", "--disable-sync",
		"--disable-background-mode", "--disable-session-crashed-bubble", "--hide-crash-restore-bubble",
		"--disable-features=Translate,msEdgeSidebarV2,msEdgeSplitWindow,EdgeShoppingAssistant,CalculateNativeWinOcclusion",
		// Software drawing. Needed, not just for looks: with the GPU path the page doesn't follow the
		// window when it is resized inside the card frame, and the card never shows.
		"--disable-gpu", "--disable-gpu-compositing",
		"--autoplay-policy=no-user-gesture-required",
	}
	return `"` + w.Browser + `" ` + strings.Join(flags, " ")
}

func (w *EdgeWindow) Open(url, title string, g cardhost.Geometry) error {
	if w.Browser == "" {
		return errors.New("no browser found for the card window")
	}
	_ = os.MkdirAll(w.Profile, 0o755)
	w.mu.Lock()
	prev := w.closing
	w.mu.Unlock()
	if prev != nil { // the last card's browser is still shutting down
		select {
		case <-prev:
		case <-time.After(4 * time.Second):
		}
	}

	known := browserWindows() // so the new one can be told apart from any the person already has open
	si := new(syscall.StartupInfo)
	si.Cb = uint32(unsafe.Sizeof(*si))
	si.Flags = syscall.STARTF_USESHOWWINDOW
	si.ShowWindow = swHide // start hidden: no taskbar button or window flashing up before we take it over
	pi := new(syscall.ProcessInformation)
	cl, _ := syscall.UTF16FromString(w.args(url, g))
	if err := syscall.CreateProcess(nil, &cl[0], nil, nil, false, 0, nil, nil, si, pi); err != nil {
		return fmt.Errorf("starting %s: %w", w.Browser, err)
	}
	syscall.CloseHandle(pi.Thread)

	t0 := time.Now()
	var hwnd uintptr
	parked := false
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(15 * time.Millisecond) {
		if hwnd = findWindow(title); hwnd != 0 {
			break
		}
		// The browser shows its window at the screen's corner as soon as it exists, before the page (and so
		// the title we search for) has loaded. Send ours out of sight the moment it appears.
		for h, t := range browserWindows() {
			if _, old := known[h]; !old && (strings.Contains(t, "127.0.0.1") || strings.Contains(t, "Noodle")) {
				pSetWindowPos.Call(h, 0, uintptr(0xFFFFB1E0), uintptr(0xFFFFB1E0), 0, 0, swpNoSize|swpNoZOrder|swpNoActivate)
				if !parked {
					parked = true
					w.debug("card: early window %q sent off screen after %dms", t, time.Since(t0).Milliseconds())
				}
			}
		}
	}
	if hwnd == 0 {
		pTerminateProcess.Call(uintptr(pi.Process), 0)
		syscall.CloseHandle(pi.Process)
		return errors.New("the card window never appeared")
	}

	w.debug("card: browser window found after %dms", time.Since(t0).Milliseconds())
	w.mu.Lock()
	w.hwnd, w.proc = hwnd, pi.Process
	w.mu.Unlock()

	// Make it a floating no-focus tool window before it is shown.
	pShowWindow.Call(hwnd, swHide)
	ex, _, _ := pGetWindowLongPtrW.Call(hwnd, gwlExStyleIdx)
	ex = (ex | wsExNoActivate | wsExToolWindow) &^ wsExAppWindow
	pSetWindowLongPtrW.Call(hwnd, gwlExStyleIdx, ex)

	if w.tryEmbed(hwnd, g) {
		w.debug("card window up (framed) after %dms: %s", time.Since(t0).Milliseconds(), title)
		go w.keepPlaced(hwnd)
		go w.debugShots(hwnd)
		return nil
	}

	// A first guess at the outer size (page area plus title bar and borders), at the right corner. Fit corrects it.
	scale := dpiScale(hwnd)
	ow := int32(math.Round(g.W*scale)) + int32(16*scale)
	oh := int32(math.Round(g.H*scale)) + int32(48*scale)
	wa := w.area()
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
	go w.keepClipped(hwnd)
	go w.debugShots(hwnd)
	return nil
}

// Fit sizes the window so the page area is g.W x g.H CSS pixels, keeping the edges nearest the screen
// corner where they are. The extra the browser adds (title bar, borders) is measured from the real
// page widget rather than guessed, since it differs with the Windows version and scale.
func (w *EdgeWindow) Fit(g cardhost.Geometry) {
	w.mu.Lock()
	hwnd, host := w.hwnd, w.host
	w.mu.Unlock()
	if hwnd == 0 {
		return
	}
	if host != 0 {
		w.place(g, false)
		return
	}
	scale := dpiScale(hwnd)
	w.mu.Lock()
	w.geom, w.clipD = g, true
	w.mu.Unlock()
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
	page := pageWidget(hwnd)
	if page == 0 {
		w.debug("clip: page widget not found, card keeps its frame")
		return
	}
	// Where the page area sits inside the window, in window coordinates.
	origin := point{0, 0}
	pClientToScreen.Call(page, uintptr(unsafe.Pointer(&origin)))
	var wr rect
	pGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&wr)))
	ox, oy := origin.x-wr.left, origin.y-wr.top
	pad := int32(math.Round(g.Pad * scale))
	var pr rect
	pGetClientRect.Call(page, uintptr(unsafe.Pointer(&pr)))
	pw, ph := pr.w(), pr.h()
	if pw == 0 || ph == 0 {
		w.debug("clip: page widget has no size")
		return
	}
	d := int32(math.Round(2 * g.Radius * scale))
	rgn, _, _ := pCreateRoundRectRgn.Call(uintptr(ox+pad), uintptr(oy+pad), uintptr(ox+pw-pad+1), uintptr(oy+ph-pad+1), uintptr(d), uintptr(d))
	if rgn != 0 {
		ok, _, _ := pSetWindowRgn.Call(hwnd, rgn, 1) // the window now owns the region
		w.mu.Lock()
		w.want = rect{ox + pad, oy + pad, ox + pw - pad + 1, oy + ph - pad + 1}
		w.mu.Unlock()
		w.debug("clip: set ok=%d (page %dx%d at %d,%d, pad %d, window %dx%d)", ok, pw, ph, ox, oy, pad, wr.w(), wr.h())
	}
}

// keepClipped re-applies the clip whenever the browser has dropped it. Chromium resets a window's region
// when it handles size and DPI changes, which can happen after we've set ours.
func (w *EdgeWindow) keepClipped(hwnd uintptr) {
	probe, _, _ := pCreateRectRgn.Call(0, 0, 0, 0)
	if probe == 0 {
		return
	}
	defer pDeleteObject.Call(probe)
	for n := 0; ; n++ {
		time.Sleep(150 * time.Millisecond)
		if n > 66 { // after the first ten seconds, a slower beat is plenty
			time.Sleep(850 * time.Millisecond)
		}
		w.mu.Lock()
		cur, g, ok, want := w.hwnd, w.geom, w.clipD, w.want
		w.mu.Unlock()
		if cur != hwnd {
			return // closed, or a different window has taken over
		}
		if r, _, _ := pIsWindow.Call(hwnd); r == 0 {
			return
		}
		if !ok {
			continue
		}
		// Chromium sets a rounded region of its own (the whole window) when it handles a resize, which
		// replaces ours, so "there is a region" isn't enough: its outline has to be ours.
		var box rect
		kind, _, _ := pGetWindowRgn.Call(hwnd, probe)
		if kind != 0 {
			pGetRgnBox.Call(probe, uintptr(unsafe.Pointer(&box)))
		}
		if kind == 0 || (box.left != want.left || box.top != want.top || box.right < want.right-1 || box.bottom < want.bottom-1) {
			w.debug("clip: region is %v (wanted %v), setting it again", box, want)
			w.clip(hwnd, g, dpiScale(hwnd))
		}
	}
}

// debugShots saves a picture of the card window, once it has settled, when a file called "debugshot"
// sits in Noodle's data folder. The picture and the window's style flags go next to the log.
func (w *EdgeWindow) debugShots(hwnd uintptr) {
	dir := filepath.Dir(w.Profile)
	if _, err := os.Stat(filepath.Join(dir, "debugshot")); err != nil {
		return
	}
	time.Sleep(1500 * time.Millisecond)
	if r, _, _ := pIsWindow.Call(hwnd); r == 0 {
		return
	}
	ex, _, _ := pGetWindowLongPtrW.Call(hwnd, gwlExStyleIdx)
	st, _, _ := pGetWindowLongPtrW.Call(hwnd, ^uintptr(15)) // GWL_STYLE (-16)
	w.debug("shot: style=%#x exstyle=%#x (NOREDIRECTIONBITMAP=%v LAYERED=%v)", st, ex, ex&0x00200000 != 0, ex&0x80000 != 0)
	w.mu.Lock()
	shot := w.host
	w.mu.Unlock()
	if shot == 0 {
		shot = hwnd
	}
	if err := ShotWindow(shot, filepath.Join(dir, "card-shot.bmp")); err != nil {
		w.debug("shot failed: %v", err)
	} else {
		w.debug("shot saved: card-shot.bmp")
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
	hwnd, proc, host := w.hwnd, w.proc, w.host
	w.hwnd, w.proc, w.host = 0, 0, 0
	w.mu.Unlock()
	if hwnd == 0 {
		return
	}
	pPostMessageW.Call(hwnd, wmClose, 0, 0)
	done := make(chan struct{})
	w.mu.Lock()
	w.closing = done
	w.mu.Unlock()
	go func() {
		defer close(done)
		for i := 0; i < 40; i++ {
			if r, _, _ := pIsWindow.Call(hwnd); r == 0 {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		if host != 0 {
			pPostMessageW.Call(host, wmClose, 0, 0) // the frame goes with the window, not after the browser exits
		}
		if proc != 0 {
			// The window is gone; give the browser a moment to exit, then end it. A lingering one makes the
			// next card's launch wait on it for seconds. (Its profile is a throw-away.)
			if ev, _, _ := pWaitForSingleObject.Call(uintptr(proc), 700); ev != 0 {
				pTerminateProcess.Call(uintptr(proc), 0)
				pWaitForSingleObject.Call(uintptr(proc), 1500)
			}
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

	kidMu sync.Mutex
	kids  []kid
	kidCB = syscall.NewCallback(func(hwnd, _ uintptr) uintptr {
		var buf [128]uint16
		n, _, _ := pGetClassNameW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
		var r rect
		pGetClientRect.Call(hwnd, uintptr(unsafe.Pointer(&r)))
		vis, _, _ := pIsWindowVisible.Call(hwnd)
		kids = append(kids, kid{hwnd, syscall.UTF16ToString(buf[:n]), int64(r.w()) * int64(r.h()), vis != 0})
		return 1
	})
)

type kid struct {
	hwnd  uintptr
	class string
	area  int64
	vis   bool
}

// pageWidget is the child window that shows the web page: Chromium's render widget, or failing that the
// biggest visible child (builds differ in which windows they create, and one of them always covers the page).
func pageWidget(hwnd uintptr) uintptr {
	kidMu.Lock()
	defer kidMu.Unlock()
	kids = nil
	pEnumChildWindows.Call(hwnd, kidCB, 0)
	var best kid
	for _, k := range kids {
		if k.class == "Chrome_RenderWidgetHostHWND" && k.area > 0 {
			return k.hwnd
		}
		if k.vis && k.area > best.area {
			best = k
		}
	}
	return best.hwnd
}

// browserWindows lists the browser's visible top-level windows and their titles.
func browserWindows() map[uintptr]string {
	bwMu.Lock()
	defer bwMu.Unlock()
	bwOut = map[uintptr]string{}
	pEnumWindows.Call(bwCB, 0)
	return bwOut
}

var (
	bwMu  sync.Mutex
	bwOut map[uintptr]string
	bwCB  = syscall.NewCallback(func(hwnd, _ uintptr) uintptr {
		if v, _, _ := pIsWindowVisible.Call(hwnd); v == 0 {
			return 1
		}
		var cls [64]uint16
		n, _, _ := pGetClassNameW.Call(hwnd, uintptr(unsafe.Pointer(&cls[0])), uintptr(len(cls)))
		if syscall.UTF16ToString(cls[:n]) != "Chrome_WidgetWin_1" {
			return 1
		}
		var buf [256]uint16
		m, _, _ := pGetWindowTextW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
		bwOut[hwnd] = syscall.UTF16ToString(buf[:m])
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
	page := pageWidget(hwnd)
	if page == 0 {
		return 0, 0
	}
	var r rect
	pGetClientRect.Call(page, uintptr(unsafe.Pointer(&r)))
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
