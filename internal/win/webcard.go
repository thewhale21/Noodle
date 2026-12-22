//go:build windows

package win

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"noodle/internal/cardhost"
)

// WebCard shows the card in a small frameless window of our own with a WebView2 page in it. The window is
// exactly the card; the page's margin hangs over the edges and is cropped. On Windows 11 the system rounds the
// corners and draws the shadow, as it does for its own notifications.
type WebCard struct {
	View          *WebView
	Screen        func() string // which screen cards go on, see screenArea
	AnimationsOff func() bool

	mu     sync.Mutex
	page   *page
	geom   cardhost.Geometry
	scale  float64 // page pixels to screen pixels
	gen    int     // bumped by anything that moves the window, so an older movement stops
	rest   rect    // where the card sits when it isn't moving
	leave  bool
	parked bool
	system bool  // Windows is rounding the corners
	at     rect  // where the whole card is right now, including any part past the screen's edge
	fit    rect  // the page's place in the window when all of the card shows
	shift  point // how much of the card's left and top is cut off at the screen's edge
}

const (
	dwmDark    = 20
	dwmCorners = 33
)

// systemCorners reports whether this Windows can round a window's corners itself (Windows 11).
var systemCorners = sync.OnceValue(func() bool {
	f := syscall.NewLazyDLL("ntdll.dll").NewProc("RtlGetNtVersionNumbers")
	if f.Find() != nil {
		return false
	}
	var major, minor, build uint32
	f.Call(uintptr(unsafe.Pointer(&major)), uintptr(unsafe.Pointer(&minor)), uintptr(unsafe.Pointer(&build)))
	return build&0xFFFF >= 22000
})

// CornerRadius is what the page should round the card to, to match its window.
func (w *WebCard) CornerRadius() float64 {
	if systemCorners() {
		return 8
	}
	return 18
}

// SlidesIn says the window makes the card's entrance, so the page doesn't have to.
func (w *WebCard) SlidesIn() bool { return true }

func (w *WebCard) Open(url, title string, g cardhost.Geometry) error {
	var hwnd uintptr
	onUI(func() {
		hinst, _, _ := pGetModuleHandleW.Call(0)
		hwnd, _, _ = pCreateWindowExW.Call(wsExToolWindow|wsExNoActivate|wsExTopmost, uintptr(unsafe.Pointer(u16("NoodleCard"))),
			uintptr(unsafe.Pointer(u16("Noodle card"))), wsPopup, 0, 0, 200, 100, 0, 0, hinst, 0)
	})
	if hwnd == 0 {
		return errors.New("couldn't make the card's window")
	}
	t0 := time.Now()
	p, err := w.View.openPage(hwnd, url, true)
	if err != nil {
		return err
	}
	sys := systemCorners() && dwmSet(hwnd, dwmCorners, 2) // DWMWCP_ROUND
	w.mu.Lock()
	w.page, w.system, w.geom = p, sys, g
	w.gen++
	w.mu.Unlock()
	w.arrange(g) // give the page its size now, so it is laid out before it is seen
	select {
	case <-p.loaded:
	case <-time.After(8 * time.Second):
		p.close()
		return errors.New("the card's page didn't load")
	}
	w.View.debug("webview card ready after %dms (system corners %v)", time.Since(t0).Milliseconds(), sys)
	return nil
}

func px(v, scale float64) int32 { return int32(math.Round(v * scale)) }

// arrange works out where the card goes on its screen, and sizes the page for it.
func (w *WebCard) arrange(g cardhost.Geometry) rect {
	id := "main"
	if w.Screen != nil {
		id = w.Screen()
	}
	wa := screenArea(id)
	scale, _ := monitorAt(wa)
	w.mu.Lock()
	p := w.page
	scale *= p.text
	w.scale, w.geom, w.shift = scale, g, point{}
	w.mu.Unlock()
	pad := px(g.Pad, scale)
	cw, ch := px(g.W-2*g.Pad, scale), px(g.H-2*g.Pad, scale)
	x, y := wa.left+pad, wa.top+pad
	if g.AnchorRight {
		x = wa.right - pad - cw
	}
	if !g.AnchorTop {
		y = wa.bottom - pad - ch
	}
	r := rect{x, y, x + cw, y + ch}
	w.mu.Lock()
	w.rest = r
	w.mu.Unlock()
	w.fitPage(p, g, scale)
	return r
}

func (w *WebCard) fitPage(p *page, g cardhost.Geometry, scale float64) {
	pad := px(g.Pad, scale)
	w.mu.Lock()
	w.fit = rect{-pad, -pad, -pad + px(g.W, scale), -pad + px(g.H, scale)}
	r := w.fit.less(w.shift)
	w.mu.Unlock()
	p.bounds(r)
}

func (r rect) less(d point) rect {
	return rect{r.left - d.x, r.top - d.y, r.right - d.x, r.bottom - d.y}
}

// put moves the card to r. The window itself only ever covers the part of r on the card's own screen, mon: a
// card sliding in or out opens or closes at the edge, and never crosses onto a screen next to it.
func (w *WebCard) put(p *page, r, mon rect) {
	vis := rect{max(r.left, mon.left), max(r.top, mon.top), min(r.right, mon.right), min(r.bottom, mon.bottom)}
	if vis.right <= vis.left { // all of it is past a side: a sliver just inside
		vis.left = min(max(r.left, mon.left), mon.right-1)
		vis.right = vis.left + 1
	}
	if vis.bottom <= vis.top {
		vis.top = min(max(r.top, mon.top), mon.bottom-1)
		vis.bottom = vis.top + 1
	}
	shift := point{max(0, mon.left-r.left), max(0, mon.top-r.top)}
	w.mu.Lock()
	sys, scale := w.system, w.scale
	turned := shift != w.shift
	w.shift, w.at = shift, r
	page := w.fit.less(shift)
	w.mu.Unlock()
	if turned {
		p.bounds(page)
	}
	pSetWindowPos.Call(p.hwnd, ^uintptr(0), uintptr(vis.left), uintptr(vis.top), uintptr(vis.w()), uintptr(vis.h()), swpNoActivate)
	if sys {
		return // Windows rounds it
	}
	d := px(2*w.CornerRadius(), scale)
	if rgn, _, _ := pCreateRoundRectRgn.Call(uintptr(-shift.x), uintptr(-shift.y), uintptr(r.w()-shift.x+1), uintptr(r.h()-shift.y+1), uintptr(d), uintptr(d)); rgn != 0 {
		pSetWindowRgn.Call(p.hwnd, rgn, 1)
	}
}

// animate calls step with 0 to 1 over d, until it's done or something newer moves the window. It reports
// whether it got to the end.
func (w *WebCard) animate(gen int, d time.Duration, step func(t float64)) bool {
	for start := time.Now(); ; time.Sleep(8 * time.Millisecond) {
		t := 1.0
		if d > 0 {
			t = min(1, float64(time.Since(start))/float64(d))
		}
		w.mu.Lock()
		stale := w.gen != gen
		w.mu.Unlock()
		if stale {
			return false
		}
		step(t)
		if t >= 1 {
			return true
		}
	}
}

func (w *WebCard) begin() (*page, int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.gen++
	return w.page, w.gen
}

// off is r moved out past the screen edge the card belongs to.
func off(r, mon rect, g cardhost.Geometry, up bool) rect {
	switch {
	case up:
		d := r.bottom - mon.top
		return rect{r.left, r.top - d, r.right, r.bottom - d}
	case g.AnchorRight:
		d := mon.right - r.left
		return rect{r.left + d, r.top, r.right + d, r.bottom}
	}
	d := r.right - mon.left
	return rect{r.left - d, r.top, r.right - d, r.bottom}
}

func between(a, b rect, e float64) rect {
	m := func(x, y int32) int32 { return x + int32(math.Round(float64(y-x)*e)) }
	return rect{m(a.left, b.left), m(a.top, b.top), m(a.right, b.right), m(a.bottom, b.bottom)}
}

// Unpark shows the card at its corner: after Open, and again each time a kept window is reused.
func (w *WebCard) Unpark(g cardhost.Geometry) {
	p, _ := w.begin()
	if p == nil || p.gone.Load() {
		return
	}
	w.mu.Lock()
	w.leave, w.parked = false, false
	w.mu.Unlock()
	pSetLayeredWindowAttributes.Call(p.hwnd, 0, 255, 2) // undo a fade-out
	w.arrange(g)
	p.visible(true)
	time.Sleep(70 * time.Millisecond) // let it draw the new card before anyone sees it

	w.mu.Lock() // in that moment it may have been resized, or sent away again
	if w.leave || w.parked || w.page != p {
		w.mu.Unlock()
		return
	}
	w.gen++
	gen, to, scale := w.gen, w.rest, w.scale
	w.mu.Unlock()
	_, mon := monitorAt(to)
	from, d := off(to, mon, g, false), 420*time.Millisecond
	if w.AnimationsOff != nil && w.AnimationsOff() {
		from, d = to, 0
	}
	w.put(p, from, mon)
	pShowWindow.Call(p.hwnd, swShowNoActivate)
	w.animate(gen, d, func(t float64) { w.put(p, between(from, to, 1-math.Pow(1-t, 4)), mon) })
	p.moved()
	w.View.debug("webview card shown at %d,%d, %dx%d, scale %.2f", to.left, to.top, to.w(), to.h(), scale)
	w.shot(p)
}

// shot saves a picture of the card when a file called "debugshot" sits in Noodle's data folder.
func (w *WebCard) shot(p *page) {
	dir := filepath.Dir(w.View.dir)
	if _, err := os.Stat(filepath.Join(dir, "debugshot")); err != nil {
		return
	}
	go func() {
		time.Sleep(1200 * time.Millisecond)
		if !p.gone.Load() {
			w.View.debug("shot: %v", ShotWindow(p.hwnd, filepath.Join(dir, "card-shot.bmp")))
		}
	}()
}

func (w *WebCard) Fit(g cardhost.Geometry) { w.FitOver(g, 0) }

// FitOver resizes the card over d, keeping the edges nearest the screen corner where they are.
func (w *WebCard) FitOver(g cardhost.Geometry, d time.Duration) {
	p, gen := w.begin()
	if p == nil || p.gone.Load() {
		return
	}
	w.mu.Lock()
	scale, from, leaving := w.scale, w.rest, w.leave
	w.geom = g
	to := from
	cw, ch := px(g.W-2*g.Pad, scale), px(g.H-2*g.Pad, scale)
	if g.AnchorRight {
		to.left = to.right - cw
	} else {
		to.right = to.left + cw
	}
	if g.AnchorTop {
		to.bottom = to.top + ch
	} else {
		to.top = to.bottom - ch
	}
	w.rest = to
	w.mu.Unlock()
	if leaving {
		return
	}
	// From wherever it really is: an earlier resize or the entrance may still have been going.
	if v, _, _ := pIsWindowVisible.Call(p.hwnd); v != 0 {
		w.mu.Lock()
		from = w.at
		w.mu.Unlock()
	}
	_, mon := monitorAt(to)
	grow := to.h() >= from.h()
	if grow { // room for the page first; the frame opens up as the card does
		w.fitPage(p, g, scale)
	}
	run := func() {
		if w.animate(gen, d, func(t float64) { w.put(p, between(from, to, 1-math.Pow(1-t, 3)), mon) }) && !grow {
			w.fitPage(p, g, scale)
		}
		p.moved()
	}
	if d <= 0 {
		run()
	} else {
		go run()
	}
}

// Exit takes the card away by moving or fading its window. kind is "slide", "up" or "fade".
func (w *WebCard) Exit(kind string, d time.Duration) bool {
	p, gen := w.begin()
	if p == nil || p.gone.Load() || d <= 0 {
		return false
	}
	w.mu.Lock()
	from, g := w.rest, w.geom
	w.leave = true
	w.mu.Unlock()
	_, mon := monitorAt(from)
	if kind == "fade" {
		ex, _, _ := pGetWindowLongPtrW.Call(p.hwnd, gwlExStyleIdx)
		pSetWindowLongPtrW.Call(p.hwnd, gwlExStyleIdx, ex|0x80000) // WS_EX_LAYERED
	}
	to := off(from, mon, g, kind == "up")
	go func() {
		if w.animate(gen, d, func(t float64) {
			if kind == "fade" {
				pSetLayeredWindowAttributes.Call(p.hwnd, 0, uintptr(255-int32(math.Round(255*t))), 2)
				return
			}
			w.put(p, between(from, to, math.Pow(t, 2.2)), mon)
		}) {
			pShowWindow.Call(p.hwnd, swHide)
		}
	}()
	return true
}

// ExitCancel puts the card back after an exit that didn't finish (a new card arrived while it was leaving).
func (w *WebCard) ExitCancel() {
	w.mu.Lock()
	was := w.leave
	w.leave = false
	w.mu.Unlock()
	if !was {
		return
	}
	p, _ := w.begin()
	if p == nil || p.gone.Load() {
		return
	}
	w.mu.Lock()
	r := w.rest
	w.mu.Unlock()
	pSetLayeredWindowAttributes.Call(p.hwnd, 0, 255, 2)
	_, mon := monitorAt(r)
	w.put(p, r, mon)
	pShowWindow.Call(p.hwnd, swShowNoActivate)
}

// Park hides the card but keeps its page, so the next one can open at once.
func (w *WebCard) Park() {
	if p, _ := w.begin(); p != nil {
		w.mu.Lock()
		w.parked = true
		w.mu.Unlock()
		pShowWindow.Call(p.hwnd, swHide)
		p.visible(false) // no drawing while nobody can see it
	}
}

func (w *WebCard) Alive() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.page != nil && !w.page.gone.Load()
}

func (w *WebCard) Close() {
	p, _ := w.begin()
	w.mu.Lock()
	w.page = nil
	w.mu.Unlock()
	if p != nil && !p.gone.Load() {
		p.close()
	}
}

var _ cardhost.Window = (*WebCard)(nil)

// ---- The settings window and the installer ----

// openWebApp opens url in an ordinary window, its page area w x h, centred on the screen the mouse is on.
func openWebApp(v *WebView, url, title string, w, h int) (*AppWindow, error) {
	if err := startUI(); err != nil {
		return nil, err
	}
	wa := workArea()
	scale, _ := monitorAt(wa)
	var hwnd uintptr
	onUI(func() {
		hinst, _, _ := pGetModuleHandleW.Call(0)
		hwnd, _, _ = pCreateWindowExW.Call(0, uintptr(unsafe.Pointer(u16("NoodleApp"))), uintptr(unsafe.Pointer(u16(title))),
			0x00CF0000|0x02000000, uintptr(wa.left+50), uintptr(wa.top+50), 400, 300, 0, 0, hinst, 0) // WS_OVERLAPPEDWINDOW, WS_CLIPCHILDREN
	})
	if hwnd == 0 {
		return nil, errors.New("couldn't make the window")
	}
	if exe, err := os.Executable(); err == nil {
		var big, small uintptr
		shell32.NewProc("ExtractIconExW").Call(uintptr(unsafe.Pointer(u16(exe))), 0, uintptr(unsafe.Pointer(&big)), uintptr(unsafe.Pointer(&small)), 1)
		pPostMessageW.Call(hwnd, 0x0080, 1, big) // WM_SETICON
		pPostMessageW.Call(hwnd, 0x0080, 0, small)
	}
	if darkMode() {
		dwmSet(hwnd, dwmDark, 1)
	}
	t0 := time.Now()
	p, err := v.openPage(hwnd, url, false)
	if err != nil {
		return nil, err
	}
	fill := func() {
		var c rect
		pGetClientRect.Call(hwnd, uintptr(unsafe.Pointer(&c)))
		p.bounds(c)
	}
	onUI(func() { p.resized = fill })

	// The title bar and borders are measured, not guessed.
	var wr, cr rect
	pGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&wr)))
	pGetClientRect.Call(hwnd, uintptr(unsafe.Pointer(&cr)))
	ww := min(px(float64(w), scale*p.text)+wr.w()-cr.w(), wa.w()-20)
	hh := min(px(float64(h), scale*p.text)+wr.h()-cr.h(), wa.h()-20)
	pSetWindowPos.Call(hwnd, 0, uintptr(wa.left+(wa.w()-ww)/2), uintptr(wa.top+(wa.h()-hh)/2), uintptr(ww), uintptr(hh), swpNoZOrder|swpNoActivate)
	fill()
	select { // shown once there's something to see
	case <-p.loaded:
	case <-time.After(8 * time.Second):
		p.close()
		return nil, errors.New("the page didn't load")
	}
	a := &AppWindow{hwnd: hwnd}
	pShowWindow.Call(hwnd, 5) // SW_SHOW
	a.Focus()
	p.moved()
	v.debug("webview window %q up after %dms", title, time.Since(t0).Milliseconds())
	return a, nil
}

// Pages is how Noodle shows its pages on this PC: in WebView2 windows, or the browser's own when that isn't
// there or doesn't work.
type Pages struct {
	View    *WebView // nil when WebView2 can't be used
	Browser string   // "" when neither Edge nor Chrome was found
}

// FindPages works out what this PC can use. dir is where WebView2 keeps its data; edgeOnly skips it.
func FindPages(dir string, edgeOnly bool, debug func(string)) Pages {
	var p Pages
	p.Browser, _ = FindBrowser()
	if !edgeOnly {
		v, err := NewWebView(dir, debug)
		if err == nil {
			p.View = v
		} else if debug != nil {
			debug(fmt.Sprintf("using Edge windows: %v", err))
		}
	}
	return p
}

// OK is false when there is nothing to show a page with.
func (p Pages) OK() bool { return p.View != nil || p.Browser != "" }

// OpenApp opens an ordinary window at url. profile is the browser's data folder, for the fallback.
func (p Pages) OpenApp(profile, url, title string, w, h int) (*AppWindow, error) {
	if p.View != nil {
		a, err := openWebApp(p.View, url, title, w, h)
		if err == nil {
			return a, nil
		}
		p.View.debug("webview window failed, trying the browser: %v", err)
		if p.Browser == "" {
			return nil, err
		}
	}
	return OpenApp(p.Browser, profile, url, title, w, h)
}
