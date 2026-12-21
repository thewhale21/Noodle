//go:build windows

package win

import (
	"math"
	"runtime"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"noodle/internal/cardhost"
)

// The card is shown by putting the browser's window inside a small frameless window of our own that is
// exactly the card's size and shape, and sliding the browser window so only the card part of its page
// lands inside it. A window is cropped to its parent, so the browser's title bar, borders and the page's
// margin are simply outside the frame and never drawn. (Giving the browser window itself a shape doesn't
// work: it is painted through DirectComposition, which ignores window shapes.)

var (
	pSetParent = user32.NewProc("SetParent")
	pGetParent = user32.NewProc("GetParent")

	hostOnce sync.Once
	hostErr  error
)

const (
	wsPopup       = 0x80000000
	wsChild       = 0x40000000
	wsCaption     = 0x00C00000
	wsThickFrame  = 0x00040000
	wsSysMenu     = 0x00080000
	wsMinimize    = 0x20000000
	wsMaximize    = 0x01000000
	wsMinBox      = 0x00020000
	wsMaxBox      = 0x00010000
	wsClipSibling = 0x04000000
	wsExTopmost   = 0x00000008
	swpFrameChgd  = 0x0020
	swShowNA      = 4
)

var gwlStyleIdx = ^uintptr(15) // GWL_STYLE is -16

func hostProc(hwnd, message, wparam, lparam uintptr) uintptr {
	switch message {
	case wmDestroy:
		pPostQuitMessage.Call(0)
		return 0
	case 0x0021: // WM_MOUSEACTIVATE: clicking the card must not take the keyboard from your editor
		return 3 // MA_NOACTIVATE
	case 0x0014: // WM_ERASEBKGND
		return 1
	}
	r, _, _ := pDefWindowProcW.Call(hwnd, message, wparam, lparam)
	return r
}

// newHost creates the frameless window on a thread of its own that runs its message loop (the browser
// window becomes its child, so the two share an input queue and it must keep answering messages).
func newHost() (uintptr, error) {
	type res struct {
		h   uintptr
		err error
	}
	ch := make(chan res, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		hinst, _, _ := pGetModuleHandleW.Call(0)
		class := u16("NoodleCardHost")
		hostOnce.Do(func() {
			wc := wndClassEx{cbSize: uint32(unsafe.Sizeof(wndClassEx{})), lpfnWndProc: syscall.NewCallback(hostProc), hInstance: hinst, lpszClassName: class}
			if r, _, err := pRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc))); r == 0 {
				hostErr = err
			}
		})
		if hostErr != nil {
			ch <- res{0, hostErr}
			return
		}
		h, _, err := pCreateWindowExW.Call(wsExToolWindow|wsExNoActivate|wsExTopmost, uintptr(unsafe.Pointer(class)), uintptr(unsafe.Pointer(u16("Noodle card"))),
			wsPopup, 0, 0, 200, 100, 0, 0, hinst, 0)
		if h == 0 {
			ch <- res{0, err}
			return
		}
		ch <- res{h, nil}
		var m msg
		for {
			r, _, _ := pGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
			if int32(r) <= 0 {
				return
			}
			pTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
			pDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
		}
	}()
	r := <-ch
	return r.h, r.err
}

// tryEmbed moves the browser window into a frameless host and shows it. False means it couldn't, and the
// caller carries on with the old way (the browser window on its own, cut to shape).
func (w *EdgeWindow) tryEmbed(edge uintptr, g cardhost.Geometry) bool {
	if g.Pad <= 0 {
		return false
	}
	host, err := newHost()
	if err != nil || host == 0 {
		w.debug("card host: %v", err)
		return false
	}
	// The browser window was started minimised; a minimised browser keeps its page parked far off screen
	// and tiny, however it's reparented. Restore it first, out of sight.
	wp := windowPlacement{showCmd: swShowNoActivate, rcNormal: rect{-20000, -20000, -20000 + 800, -20000 + 600}}
	wp.length = uint32(unsafe.Sizeof(wp))
	pSetWindowPlacement.Call(edge, uintptr(unsafe.Pointer(&wp)))
	time.Sleep(150 * time.Millisecond)
	st, _, _ := pGetWindowLongPtrW.Call(edge, gwlStyleIdx)
	st = (st &^ (wsPopup | wsCaption | wsThickFrame | wsSysMenu | wsMinimize | wsMaximize | wsMinBox | wsMaxBox)) | wsChild | wsClipSibling
	pSetWindowLongPtrW.Call(edge, gwlStyleIdx, st)
	if p, _, err := pSetParent.Call(edge, host); p == 0 && err != syscall.Errno(0) {
		w.debug("card host: SetParent: %v", err)
		pPostMessageW.Call(host, wmClose, 0, 0)
		return false
	}
	pSetWindowPos.Call(edge, 0, 0, 0, 0, 0, swpNoSize|swpNoZOrder|swpNoActivate|swpFrameChgd) // at the host's corner
	// The browser only lays its page out once the window counts as visible, so show the host now, well out
	// of sight and big enough to hold the whole browser window. place() moves it to its corner once ready.
	pSetWindowPos.Call(host, ^uintptr(0), uintptr(0xFFFFB1E0), uintptr(0xFFFFB1E0), 1000, 800, swpNoActivate|swpShowWindow) // -20000,-20000
	w.mu.Lock()
	w.host, w.geom, w.clipD = host, g, false
	w.exiting, w.anim, w.fastOK = false, 0, false
	w.mu.Unlock()
	// Show it before placing it: showing a window puts it back where the browser last had it, which would
	// undo the placement (that is why the page used to be found far off screen and fixed a second later).
	pShowWindow.Call(edge, swShowNA)
	w.place(g, true)
	pSetWindowPos.Call(host, ^uintptr(0), 0, 0, 0, 0, swpNoMove|swpNoSize|swpNoActivate|swpShowWindow)
	return true
}

// place sizes the host to the card, puts it at its screen corner (or, after a resize, keeps the anchored
// edges where they were), and slides the browser window so the card part of the page sits inside it.
func (w *EdgeWindow) place(g cardhost.Geometry, first bool) {
	w.mu.Lock()
	ok := w.fastOK
	w.mu.Unlock()
	if !first && ok {
		w.placeFast(g)
		return
	}
	w.placeMeasured(g, first)
}

// placeFast is for resizes once the window's extras (title bar, borders) and where the card sits in it have
// been measured: it just sets the new sizes in one go, so the card doesn't lag behind its contents.
func (w *EdgeWindow) placeFast(g cardhost.Geometry) {
	w.mu.Lock()
	edge, host, dw, dh, ox, oy := w.hwnd, w.host, w.ncW, w.ncH, w.offX, w.offY
	w.geom = g
	w.mu.Unlock()
	scale := dpiScale(edge)
	wantW, wantH := int32(math.Round(g.W*scale)), int32(math.Round(g.H*scale))
	pad := int32(math.Round(g.Pad * scale))
	cardW, cardH := wantW-2*pad, wantH-2*pad
	var hr rect
	pGetWindowRect.Call(host, uintptr(unsafe.Pointer(&hr)))
	x, y := hr.left, hr.top
	if g.AnchorRight {
		x = hr.right - cardW
	}
	if !g.AnchorTop {
		y = hr.bottom - cardH
	}
	grow := cardW*cardH > hr.w()*hr.h()
	setEdge := func() {
		pSetWindowPos.Call(edge, 0, uintptr(ox), uintptr(oy), uintptr(wantW+dw), uintptr(wantH+dh), swpNoZOrder|swpNoActivate)
	}
	setHost := func() {
		pSetWindowPos.Call(host, ^uintptr(0), uintptr(x), uintptr(y), uintptr(cardW), uintptr(cardH), swpNoActivate)
		d := int32(math.Round(2 * g.Radius * scale))
		if rgn, _, _ := pCreateRoundRectRgn.Call(0, 0, uintptr(cardW+1), uintptr(cardH+1), uintptr(d), uintptr(d)); rgn != 0 {
			pSetWindowRgn.Call(host, rgn, 1)
		}
	}
	// Growing: give the page room first. Shrinking: cut the frame first. Either way nothing empty shows.
	if grow {
		setEdge()
		setHost()
	} else {
		setHost()
		setEdge()
	}
}

func (w *EdgeWindow) placeMeasured(g cardhost.Geometry, first bool) {
	w.mu.Lock()
	edge, host := w.hwnd, w.host
	w.geom = g
	w.mu.Unlock()
	if edge == 0 || host == 0 {
		return
	}
	t0 := time.Now()
	// Wait for the page to be laid out for real (not parked at -32000 as it is while minimised).
	for i := 0; i < 60; i++ {
		if pageWidget(edge) != 0 {
			if cw, _ := pageSize(edge); cw > 300 { // a minimised browser's page is tiny
				break
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	w.debug("card: page ready after %dms", time.Since(t0).Milliseconds())
	scale := dpiScale(edge)
	wantW, wantH := int32(math.Round(g.W*scale)), int32(math.Round(g.H*scale))
	pad := int32(math.Round(g.Pad * scale))
	// The page area must be exactly g.W x g.H for the card to be where we think it is.
	for pass := 0; pass < 4; pass++ {
		var er rect
		pGetWindowRect.Call(edge, uintptr(unsafe.Pointer(&er)))
		cw, ch := pageSize(edge)
		if cw == 0 || ch == 0 || (cw == wantW && ch == wantH) {
			break
		}
		pSetWindowPos.Call(edge, 0, 0, 0, uintptr(er.w()-cw+wantW), uintptr(er.h()-ch+wantH), swpNoMove|swpNoZOrder|swpNoActivate)
		time.Sleep(80 * time.Millisecond)
	}
	w.debug("card: sized after %dms", time.Since(t0).Milliseconds())
	cardW, cardH := wantW-2*pad, wantH-2*pad
	var hr rect
	pGetWindowRect.Call(host, uintptr(unsafe.Pointer(&hr)))
	var x, y int32
	if first {
		wa := workArea()
		x, y = wa.left+pad, wa.top+pad
		if g.AnchorRight {
			x = wa.right - cardW - pad
		}
		if !g.AnchorTop {
			y = wa.bottom - cardH - pad
		}
	} else {
		x, y = hr.left, hr.top
		if g.AnchorRight {
			x = hr.right - cardW
		}
		if !g.AnchorTop {
			y = hr.bottom - cardH
		}
	}
	pSetWindowPos.Call(host, ^uintptr(0), uintptr(x), uintptr(y), uintptr(cardW), uintptr(cardH), swpNoActivate)
	d := int32(math.Round(2 * g.Radius * scale))
	if rgn, _, _ := pCreateRoundRectRgn.Call(0, 0, uintptr(cardW+1), uintptr(cardH+1), uintptr(d), uintptr(d)); rgn != 0 {
		pSetWindowRgn.Call(host, rgn, 1)
	}
	w.slide(x, y, pad)
	// Remember what was measured, so later resizes can be done in one step.
	var er rect
	pGetWindowRect.Call(edge, uintptr(unsafe.Pointer(&er)))
	if cw, ch := pageSize(edge); cw > 100 && ch > 40 && er.left > -10000 {
		w.mu.Lock()
		w.ncW, w.ncH, w.offX, w.offY, w.fastOK = er.w()-cw, er.h()-ch, er.left-x, er.top-y, true
		w.mu.Unlock()
	}
	if first { // the browser may still move its window back on its own; don't show anything until it's stayed put
		stable := 0
		for i := 0; i < 10 && stable < 2; i++ {
			time.Sleep(50 * time.Millisecond)
			if dx, dy, ok := w.slideOff(pad); ok && (abs32(dx) > 1 || abs32(dy) > 1) {
				stable = 0
				w.slide(x, y, pad)
			} else {
				stable++
			}
		}
	}
	w.debug("card: settled after %dms", time.Since(t0).Milliseconds())
	w.debug("card placed: host %dx%d at %d,%d (page %dx%d, pad %d)", cardW, cardH, x, y, wantW, wantH, pad)
}

// slide moves the browser window so its page's card corner (pad pixels in) is at the host's top-left.
func (w *EdgeWindow) slide(hx, hy, pad int32) {
	w.mu.Lock()
	edge := w.hwnd
	w.mu.Unlock()
	page := pageWidget(edge)
	if page == 0 {
		return
	}
	origin := point{0, 0}
	pClientToScreen.Call(page, uintptr(unsafe.Pointer(&origin)))
	var er rect
	pGetWindowRect.Call(edge, uintptr(unsafe.Pointer(&er)))
	// Its position inside the host is its screen position minus the host's (the host has no border).
	nx := (er.left - origin.x - pad) + hx - hx
	ny := (er.top - origin.y - pad) + hy - hy
	pSetWindowPos.Call(edge, 0, uintptr(nx), uintptr(ny), 0, 0, swpNoSize|swpNoZOrder|swpNoActivate)
}

// slideOff reports how far the card corner is from where it should be (0 when placed).
func (w *EdgeWindow) slideOff(pad int32) (int32, int32, bool) {
	w.mu.Lock()
	edge, host := w.hwnd, w.host
	w.mu.Unlock()
	page := pageWidget(edge)
	if page == 0 || host == 0 {
		return 0, 0, false
	}
	origin := point{0, 0}
	pClientToScreen.Call(page, uintptr(unsafe.Pointer(&origin)))
	var hr rect
	pGetWindowRect.Call(host, uintptr(unsafe.Pointer(&hr)))
	return origin.x + pad - hr.left, origin.y + pad - hr.top, true
}

// keepPlaced puts things back if the browser moves or resizes its window on its own (it can, when the
// page resizes or the display scale changes), and closes the host when the browser window is gone.
func (w *EdgeWindow) keepPlaced(edge uintptr) {
	for n := 0; ; n++ {
		time.Sleep(150 * time.Millisecond)
		if n > 66 {
			time.Sleep(850 * time.Millisecond)
		}
		w.mu.Lock()
		cur, host, g, busy := w.hwnd, w.host, w.geom, w.anim > 0
		w.mu.Unlock()
		if cur != edge {
			return
		}
		if busy || w.isExiting() || w.isParked() {
			continue
		}
		if r, _, _ := pIsWindow.Call(edge); r == 0 {
			if host != 0 {
				pPostMessageW.Call(host, wmClose, 0, 0)
			}
			return
		}
		if p, _, _ := pGetParent.Call(edge); p != host {
			w.debug("card: browser window left its frame, putting it back")
			pSetParent.Call(edge, host)
		}
		sc := dpiScale(edge)
		pad := int32(math.Round(g.Pad * sc))
		cw, ch := pageSize(edge)
		wrongSize := cw != 0 && (abs32(cw-int32(math.Round(g.W*sc))) > 2 || abs32(ch-int32(math.Round(g.H*sc))) > 2)
		if dx, dy, ok := w.slideOff(pad); ok && (abs32(dx) > 1 || abs32(dy) > 1 || wrongSize) {
			w.debug("card: page is off by %d,%d (size %dx%d), placing again", dx, dy, cw, ch)
			w.mu.Lock()
			w.fastOK = false
			w.mu.Unlock()
			w.placeMeasured(g, false)
		}
	}
}

func abs32(v int32) int32 {
	if v < 0 {
		return -v
	}
	return v
}

// FitOver is Fit for a card that is about to animate its height over d: the frame follows it, rather than
// jumping to the end size and showing empty space while the card catches up (or lingering after it).
func (w *EdgeWindow) FitOver(g cardhost.Geometry, d time.Duration) {
	w.mu.Lock()
	edge, host, ok := w.hwnd, w.host, w.fastOK
	dw, dh, ox, oy := w.ncW, w.ncH, w.offX, w.offY
	w.geom = g
	w.animGen++
	gen := w.animGen
	w.mu.Unlock()
	if edge == 0 || host == 0 || !ok {
		w.Fit(g)
		return
	}
	scale := dpiScale(edge)
	wantW, wantH := int32(math.Round(g.W*scale)), int32(math.Round(g.H*scale))
	pad := int32(math.Round(g.Pad * scale))
	cardW, cardH := wantW-2*pad, wantH-2*pad
	var hr rect
	pGetWindowRect.Call(host, uintptr(unsafe.Pointer(&hr)))
	setEdge := func() {
		pSetWindowPos.Call(edge, 0, uintptr(ox), uintptr(oy), uintptr(wantW+dw), uintptr(wantH+dh), swpNoZOrder|swpNoActivate)
	}
	grow := cardW*cardH > hr.w()*hr.h()
	if grow {
		setEdge() // room for the page first; the frame opens up as the card does
	}
	w.mu.Lock()
	w.anim++
	w.mu.Unlock()
	go func() {
		defer func() { w.mu.Lock(); w.anim--; w.mu.Unlock() }()
		d0 := int32(math.Round(2 * g.Radius * scale))
		start := time.Now()
		for {
			t := float64(time.Since(start)) / float64(d)
			if t > 1 {
				t = 1
			}
			e := 1 - math.Pow(1-t, 3) // eases out, close enough to the card's spring
			cw := hr.w() + int32(math.Round(float64(cardW-hr.w())*e))
			ch := hr.h() + int32(math.Round(float64(cardH-hr.h())*e))
			x, y := hr.left, hr.top
			if g.AnchorRight {
				x = hr.right - cw
			}
			if !g.AnchorTop {
				y = hr.bottom - ch
			}
			w.mu.Lock()
			stale := w.animGen != gen || w.host != host
			w.mu.Unlock()
			if stale {
				return // a newer resize has taken over
			}
			pSetWindowPos.Call(host, ^uintptr(0), uintptr(x), uintptr(y), uintptr(cw), uintptr(ch), swpNoActivate)
			if rgn, _, _ := pCreateRoundRectRgn.Call(0, 0, uintptr(cw+1), uintptr(ch+1), uintptr(d0), uintptr(d0)); rgn != 0 {
				pSetWindowRgn.Call(host, rgn, 1)
			}
			if t >= 1 {
				break
			}
			time.Sleep(8 * time.Millisecond)
		}
		if !grow {
			setEdge()
		}
	}()
}

var pSetLayeredWindowAttributes = user32.NewProc("SetLayeredWindowAttributes")

func (w *EdgeWindow) isExiting() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.exiting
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

// Exit takes the card away by moving or fading its frame, so nothing is left behind while the card's own
// pixels leave it. kind is "slide" (off toward the nearer side), "up" (off the top) or "fade". It returns
// false when this window has no frame to move; the page then does its own exit.
func (w *EdgeWindow) Exit(kind string, d time.Duration) bool {
	w.mu.Lock()
	host, g := w.host, w.geom
	w.animGen++
	gen := w.animGen
	w.exiting = true
	w.mu.Unlock()
	if host == 0 || d <= 0 {
		return false
	}
	var hr rect
	pGetWindowRect.Call(host, uintptr(unsafe.Pointer(&hr)))
	w.mu.Lock()
	w.exitFrom = hr
	w.mu.Unlock()
	mon := monitorRect(hr)
	scale := dpiScale(host)
	pad := int32(math.Round(g.Pad * scale))
	rad := int32(math.Round(2 * g.Radius * scale))
	if kind == "fade" {
		ex, _, _ := pGetWindowLongPtrW.Call(host, gwlExStyleIdx)
		pSetWindowLongPtrW.Call(host, gwlExStyleIdx, ex|0x80000) // WS_EX_LAYERED
		pSetLayeredWindowAttributes.Call(host, 0, 255, 2)
	}
	go func() {
		start := time.Now()
		for {
			t := float64(time.Since(start)) / float64(d)
			if t > 1 {
				t = 1
			}
			w.mu.Lock()
			stale := w.animGen != gen || w.host != host
			w.mu.Unlock()
			if stale {
				return
			}
			switch kind {
			case "fade":
				a := 255 - int32(math.Round(255*t))
				pSetLayeredWindowAttributes.Call(host, 0, uintptr(a), 2)
			default:
				e := math.Pow(t, 2.2) // speeds up as it goes, like the card's own exit
				x, y := hr.left, hr.top
				if kind == "up" {
					y = hr.top - int32(math.Round(float64(hr.h()+pad)*e))
				} else if g.AnchorRight {
					x = hr.left + int32(math.Round(float64(hr.w()+pad)*e))
				} else {
					x = hr.left - int32(math.Round(float64(hr.w()+pad)*e))
				}
				pSetWindowPos.Call(host, ^uintptr(0), uintptr(x), uintptr(y), 0, 0, swpNoSize|swpNoActivate)
				// Never show any of it on the next monitor over: cut the frame to this one.
				l, tp, r, b := int32(0), int32(0), hr.w(), hr.h()
				if mon.left-x > l {
					l = mon.left - x
				}
				if mon.top-y > tp {
					tp = mon.top - y
				}
				if mon.right-x < r {
					r = mon.right - x
				}
				if mon.bottom-y < b {
					b = mon.bottom - y
				}
				if r > l && b > tp {
					if rgn, _, _ := pCreateRoundRectRgn.Call(uintptr(l), uintptr(tp), uintptr(r+1), uintptr(b+1), uintptr(rad), uintptr(rad)); rgn != 0 {
						pSetWindowRgn.Call(host, rgn, 1)
					}
				}
			}
			if t >= 1 {
				return
			}
			time.Sleep(8 * time.Millisecond)
		}
	}()
	return true
}

// ExitCancel puts the card back after an exit that didn't finish (a new card arrived while it was leaving).
func (w *EdgeWindow) ExitCancel() {
	w.mu.Lock()
	host, hr, was, g := w.host, w.exitFrom, w.exiting, w.geom
	w.animGen++
	w.exiting = false
	w.mu.Unlock()
	if host == 0 || !was {
		return
	}
	scale := dpiScale(host)
	rad := int32(math.Round(2 * g.Radius * scale))
	pSetLayeredWindowAttributes.Call(host, 0, 255, 2)
	pSetWindowPos.Call(host, ^uintptr(0), uintptr(hr.left), uintptr(hr.top), uintptr(hr.w()), uintptr(hr.h()), swpNoActivate)
	if rgn, _, _ := pCreateRoundRectRgn.Call(0, 0, uintptr(hr.w()+1), uintptr(hr.h()+1), uintptr(rad), uintptr(rad)); rgn != 0 {
		pSetWindowRgn.Call(host, rgn, 1)
	}
}

func (w *EdgeWindow) isParked() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.parked
}

// Park hides the card but keeps the browser running, so the next card can open at once.
func (w *EdgeWindow) Park() {
	w.mu.Lock()
	host := w.host
	w.parked = true
	w.animGen++ // stop any exit still moving the frame
	w.mu.Unlock()
	if host != 0 {
		pShowWindow.Call(host, swHide)
	}
}

// Unpark brings a parked card back: the frame goes to its corner at the size for g, and is shown.
func (w *EdgeWindow) Unpark(g cardhost.Geometry) {
	w.mu.Lock()
	edge, host, ok := w.hwnd, w.host, w.fastOK
	dw, dh, ox, oy := w.ncW, w.ncH, w.offX, w.offY
	w.parked, w.exiting, w.anim = false, false, 0
	w.animGen++
	w.geom = g
	w.mu.Unlock()
	if edge == 0 || host == 0 {
		return
	}
	pSetLayeredWindowAttributes.Call(host, 0, 255, 2) // undo a fade-out
	scale := dpiScale(edge)
	wantW, wantH := int32(math.Round(g.W*scale)), int32(math.Round(g.H*scale))
	pad := int32(math.Round(g.Pad * scale))
	cardW, cardH := wantW-2*pad, wantH-2*pad
	if !ok {
		w.placeMeasured(g, true)
		pSetWindowPos.Call(host, ^uintptr(0), 0, 0, 0, 0, swpNoMove|swpNoSize|swpNoActivate|swpShowWindow)
		return
	}
	wa := workArea()
	x, y := wa.left+pad, wa.top+pad
	if g.AnchorRight {
		x = wa.right - cardW - pad
	}
	if !g.AnchorTop {
		y = wa.bottom - cardH - pad
	}
	pSetWindowPos.Call(edge, 0, uintptr(ox), uintptr(oy), uintptr(wantW+dw), uintptr(wantH+dh), swpNoZOrder|swpNoActivate)
	d := int32(math.Round(2 * g.Radius * scale))
	if rgn, _, _ := pCreateRoundRectRgn.Call(0, 0, uintptr(cardW+1), uintptr(cardH+1), uintptr(d), uintptr(d)); rgn != 0 {
		pSetWindowRgn.Call(host, rgn, 1)
	}
	pSetWindowPos.Call(host, ^uintptr(0), uintptr(x), uintptr(y), uintptr(cardW), uintptr(cardH), swpNoActivate|swpShowWindow)
	w.debug("card unparked: host %dx%d at %d,%d", cardW, cardH, x, y)
}
