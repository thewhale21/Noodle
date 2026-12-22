//go:build windows

package win

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"
)

// WebView2 is the browser engine built into Windows, shown inside windows of our own. This file finds it,
// starts it and talks to it over COM. There is no DLL to ship: Microsoft's loader only looks the runtime up in
// the registry and calls the one function used here. Everything has to happen on one thread with a message
// loop, which is what onUI is for.
//
// The method numbers are positions in the interfaces' tables, in the order of Microsoft's WebView2.idl.

const (
	comQueryInterface = 0
	comAddRef         = 1
	comRelease        = 2

	envCreateController = 3

	ctlPutIsVisible     = 4
	ctlPutBounds        = 6
	ctlMoveFocus        = 12
	ctlNotifyMoved      = 23
	ctlClose            = 24
	ctlGetCoreWebView2  = 25
	ctl2PutBackground   = 27
	ctl3GetRasterScale  = 28
	coreGetSettings     = 3
	coreNavigate        = 5
	coreAddNavCompleted = 15
	coreAddProcFailed   = 25
	coreAddWinClose     = 59

	setPutStatusBar    = 10
	setPutDevTools     = 12
	setPutContextMenus = 14
	setPutZoomControl  = 18
	set3PutAccelerator = 24
)

var (
	iidUnknown          = guid{0x00000000, 0x0000, 0x0000, [8]byte{0xC0, 0, 0, 0, 0, 0, 0, 0x46}}
	iidEnvCompleted     = guid{0x4e8a3389, 0xc9d8, 0x4bd2, [8]byte{0xb6, 0xb5, 0x12, 0x4f, 0xee, 0x6c, 0xc1, 0x4d}}
	iidEnvOptions       = guid{0x2fde08a8, 0x1e9a, 0x4766, [8]byte{0x8c, 0x05, 0x95, 0xa9, 0xce, 0xb9, 0xd1, 0xc5}}
	iidController2      = guid{0xc979903e, 0xd4ca, 0x4228, [8]byte{0x92, 0xeb, 0x47, 0xee, 0x3f, 0xa9, 0x6e, 0xab}}
	iidController3      = guid{0xf9614724, 0x5d2b, 0x41dc, [8]byte{0xae, 0xf7, 0x73, 0xd6, 0x2b, 0x51, 0x54, 0x3b}}
	iidSettings3        = guid{0xfdb5ab74, 0xaf33, 0x4854, [8]byte{0x84, 0xf0, 0x0a, 0x63, 0x1d, 0xeb, 0x5e, 0xba}}
	pCoTaskMemAlloc     = ole32.NewProc("CoTaskMemAlloc")
	pGetCurrentThreadId = kernel32.NewProc("GetCurrentThreadId")
	shcore              = syscall.NewLazyDLL("shcore.dll")
	pGetDpiForMonitor   = shcore.NewProc("GetDpiForMonitor")
	dwmapi              = syscall.NewLazyDLL("dwmapi.dll")
	pDwmSetAttribute    = dwmapi.NewProc("DwmSetWindowAttribute")
)

const eNoInterface = 0x80004002

// ---- Calling COM objects ----

// com is a COM object: a pointer to a pointer to its table of methods.
type com uintptr

//go:uintptrescapes
func (o com) call(method int, args ...uintptr) error {
	table := **(***[64]uintptr)(unsafe.Pointer(&o))
	fn := table[method]
	r, _, _ := syscall.SyscallN(fn, append([]uintptr{uintptr(o)}, args...)...)
	if int32(uint32(r)) < 0 {
		return fmt.Errorf("error 0x%08x", uint32(r))
	}
	return nil
}

func (o com) addRef() { _ = o.call(comAddRef) }
func (o com) release() {
	if o != 0 {
		_ = o.call(comRelease)
	}
}

// as asks for another interface of the same object. 0 when this version of the runtime doesn't have it.
func (o com) as(id *guid) com {
	var out com
	if o.call(comQueryInterface, uintptr(unsafe.Pointer(id)), uintptr(unsafe.Pointer(&out))) != nil {
		return 0
	}
	return out
}

// ---- COM objects of our own ----

// handler is a callback object. All of WebView2's callbacks take two arguments.
type handler struct {
	table *[4]uintptr
	id    guid
	fn    func(a, b uintptr)
}

type envOptions struct {
	table *[11]uintptr
	args  string
}

var (
	keepMu sync.Mutex
	keep   []any // handlers live as long as the program: the browser holds pointers to them

	cbAddRef = syscall.NewCallback(func(this uintptr) uintptr { return 1 })
	cbNoSet  = syscall.NewCallback(func(this, v uintptr) uintptr { return 1 }) // S_FALSE

	handlerTable = [4]uintptr{
		syscall.NewCallback(func(this, id, out uintptr) uintptr {
			h := *(**handler)(unsafe.Pointer(&this))
			return answerQuery(this, id, out, &h.id)
		}),
		cbAddRef, cbAddRef,
		syscall.NewCallback(func(this, a, b uintptr) uintptr {
			(*(**handler)(unsafe.Pointer(&this))).fn(a, b)
			return 0
		}),
	}
	optionsTable = [11]uintptr{
		syscall.NewCallback(func(this, id, out uintptr) uintptr { return answerQuery(this, id, out, &iidEnvOptions) }),
		cbAddRef, cbAddRef,
		syscall.NewCallback(func(this, out uintptr) uintptr { // AdditionalBrowserArguments
			return giveString(out, (*(**envOptions)(unsafe.Pointer(&this))).args)
		}), cbNoSet,
		syscall.NewCallback(func(this, out uintptr) uintptr { return giveString(out, "") }), cbNoSet, // Language
		syscall.NewCallback(func(this, out uintptr) uintptr { return giveString(out, "86.0.616.0") }), cbNoSet, // oldest version that will do
		syscall.NewCallback(func(this, out uintptr) uintptr { // AllowSingleSignOnUsingOSPrimaryAccount
			**(**int32)(unsafe.Pointer(&out)) = 0
			return 0
		}), cbNoSet,
	}
)

func answerQuery(this, id, out uintptr, own *guid) uintptr {
	want, to := *(**guid)(unsafe.Pointer(&id)), *(**uintptr)(unsafe.Pointer(&out))
	if *want == iidUnknown || *want == *own {
		*to = this
		return 0
	}
	*to = 0
	return eNoInterface
}

func giveString(out uintptr, s string) uintptr {
	w := append(utf16.Encode([]rune(s)), 0)
	p, _, _ := pCoTaskMemAlloc.Call(uintptr(2 * len(w)))
	if p == 0 {
		return 0x8007000E // E_OUTOFMEMORY
	}
	copy(unsafe.Slice(*(**uint16)(unsafe.Pointer(&p)), len(w)), w)
	**(**uintptr)(unsafe.Pointer(&out)) = p
	return 0
}

func newHandler(id guid, fn func(a, b uintptr)) uintptr {
	h := &handler{table: &handlerTable, id: id, fn: fn}
	keepMu.Lock()
	keep = append(keep, h)
	keepMu.Unlock()
	return uintptr(unsafe.Pointer(h))
}

// ---- The window thread ----

var (
	uiOnce   sync.Once
	uiErr    error
	uiThread uintptr
	uiWindow uintptr
	uiMu     sync.Mutex
	uiTasks  []func()
)

const wmTask = wmApp + 7

func uiProc(hwnd, message, wparam, lparam uintptr) uintptr {
	if message == wmTask {
		for {
			uiMu.Lock()
			if len(uiTasks) == 0 {
				uiMu.Unlock()
				return 0
			}
			f := uiTasks[0]
			uiTasks = uiTasks[1:]
			uiMu.Unlock()
			f()
		}
	}
	r, _, _ := pDefWindowProcW.Call(hwnd, message, wparam, lparam)
	return r
}

func registerClass(name string, proc any) error {
	hinst, _, _ := pGetModuleHandleW.Call(0)
	cursor, _, _ := user32.NewProc("LoadCursorW").Call(0, 32512) // IDC_ARROW
	wc := wndClassEx{cbSize: uint32(unsafe.Sizeof(wndClassEx{})), lpfnWndProc: syscall.NewCallback(proc), hInstance: hinst, hCursor: cursor, lpszClassName: u16(name)}
	if r, _, err := pRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc))); r == 0 {
		return fmt.Errorf("window class %s: %w", name, err)
	}
	return nil
}

func startUI() error {
	uiOnce.Do(func() {
		ready := make(chan error, 1)
		go func() {
			runtime.LockOSThread()
			pCoInitializeEx.Call(0, 2) // COINIT_APARTMENTTHREADED, which WebView2 insists on
			uiThread, _, _ = pGetCurrentThreadId.Call()
			for _, c := range []struct {
				name string
				proc any
			}{{"NoodleTasks", uiProc}, {"NoodleCard", webProc}, {"NoodleApp", webProc}} {
				if err := registerClass(c.name, c.proc); err != nil {
					ready <- err
					return
				}
			}
			h, _, err := pCreateWindowExW.Call(0, uintptr(unsafe.Pointer(u16("NoodleTasks"))), 0, 0, 0, 0, 0, 0, ^uintptr(2), 0, 0, 0) // HWND_MESSAGE
			if h == 0 {
				ready <- fmt.Errorf("task window: %w", err)
				return
			}
			uiWindow = h
			ready <- nil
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
		uiErr = <-ready
	})
	return uiErr
}

// onUI runs f on the window thread and waits for it.
func onUI(f func()) {
	if t, _, _ := pGetCurrentThreadId.Call(); t == uiThread {
		f()
		return
	}
	done := make(chan struct{})
	uiMu.Lock()
	uiTasks = append(uiTasks, func() { defer close(done); f() })
	uiMu.Unlock()
	pPostMessageW.Call(uiWindow, wmTask, 0, 0)
	<-done
}

// ---- Finding and starting the runtime ----

// ErrNoWebView means Microsoft's WebView2 runtime isn't on this PC.
var ErrNoWebView = errors.New("WebView2 isn't installed")

// AskForWebView explains what's missing and offers Microsoft's download.
func AskForWebView() {
	if Confirm("Noodle", "Noodle needs Microsoft's WebView2 to show its cards and settings, and it isn't on this PC. "+
		"It's free, comes from Microsoft, and is already part of Windows 11.\n\nOpen the download now? Noodle will work as soon as it's installed.") {
		OpenFile("https://go.microsoft.com/fwlink/p/?LinkId=2124703")
	}
}

// webViewDLL is the installed runtime's own library.
func webViewDLL() (string, error) {
	arch := map[string]string{"amd64": "x64", "arm64": "arm64"}[runtime.GOARCH]
	for _, root := range []syscall.Handle{syscall.HKEY_LOCAL_MACHINE, syscall.HKEY_CURRENT_USER} {
		var h syscall.Handle
		const key = `Software\Microsoft\EdgeUpdate\ClientState\{F3017226-FE2A-4295-8BDF-00C3A9A7E4C5}`
		if syscall.RegOpenKeyEx(root, u16(key), 0, syscall.KEY_READ|0x0200, &h) != nil { // KEY_WOW64_32KEY
			continue
		}
		dir := readString(h, "EBWebView")
		syscall.RegCloseKey(h)
		if dir == "" || !filepath.IsAbs(dir) {
			continue
		}
		p := filepath.Join(dir, "EBWebView", arch, "EmbeddedBrowserWebView.dll")
		if _, err := os.Stat(p); err == nil {
			return p, nil
		}
	}
	return "", ErrNoWebView
}

func readString(h syscall.Handle, name string) string {
	var typ uint32
	buf := make([]uint16, 1024)
	n := uint32(len(buf) * 2)
	if syscall.RegQueryValueEx(h, u16(name), nil, &typ, (*byte)(unsafe.Pointer(&buf[0])), &n) != nil || typ != regSZ {
		return ""
	}
	return syscall.UTF16ToString(buf)
}

// WebView is the running engine, with its own data folder.
type WebView struct {
	dir   string
	Debug func(string)

	mu  sync.Mutex
	env com
}

// NewWebView prepares WebView2 with its data in dir. It starts with the first window, or with Start.
func NewWebView(dir string, debug func(string)) *WebView {
	if debug == nil {
		debug = func(string) {}
	}
	return &WebView{dir: dir, Debug: debug}
}

// Start gets the engine ready, to find out early whether this PC can run it.
func (v *WebView) Start() error {
	if err := startUI(); err != nil {
		return err
	}
	_, err := v.environment()
	return err
}

func (v *WebView) debug(f string, a ...any) { v.Debug(fmt.Sprintf(f, a...)) }

func (v *WebView) environment() (com, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.env != 0 {
		return v.env, nil
	}
	path, err := webViewDLL()
	if err != nil {
		return 0, err
	}
	if err := os.MkdirAll(v.dir, 0o755); err != nil {
		return 0, err
	}
	for _, k := range []string{"WEBVIEW2_PIPE_FOR_SCRIPT_DEBUGGER", "WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS", "WEBVIEW2_BROWSER_EXECUTABLE_FOLDER", "WEBVIEW2_USER_DATA_FOLDER"} {
		os.Setenv(k, "") // set but empty: another program's settings can't change ours
	}
	os.Setenv("WEBVIEW2_RELEASE_CHANNEL_PREFERENCE", "0")

	type result struct {
		env com
		err error
	}
	got := make(chan result, 2)
	done := newHandler(iidEnvCompleted, func(hr, env uintptr) {
		if int32(uint32(hr)) < 0 || env == 0 {
			got <- result{0, fmt.Errorf("starting WebView2: error 0x%08x", uint32(hr))}
			return
		}
		com(env).addRef()
		got <- result{com(env), nil}
	})
	// Drawn in software: the pages are simple, some graphics drivers show blank
	// windows, and it saves a process.
	opts := &envOptions{table: &optionsTable, args: "--disable-gpu"}
	keepMu.Lock()
	keep = append(keep, opts)
	keepMu.Unlock()
	onUI(func() {
		dll, err := syscall.LoadDLL(path)
		if err != nil {
			got <- result{0, err}
			return
		}
		create, err := dll.FindProc("CreateWebViewEnvironmentWithOptionsInternal")
		if err != nil {
			got <- result{0, err}
			return
		}
		hr, _, _ := create.Call(1, 0, uintptr(unsafe.Pointer(u16(v.dir))), uintptr(unsafe.Pointer(opts)), done)
		if int32(uint32(hr)) < 0 {
			got <- result{0, fmt.Errorf("starting WebView2: error 0x%08x", uint32(hr))}
		}
	})
	select {
	case r := <-got:
		v.env = r.env
		return r.env, r.err
	case <-time.After(15 * time.Second):
		return 0, errors.New("WebView2 didn't start in time")
	}
}

// ---- A page in a window ----

// page is one web page filling (or, for the card, overfilling) a window of ours.
type page struct {
	view    *WebView
	hwnd    uintptr
	ctl     com
	core    com
	card    bool
	text    float64 // Windows' "text size" setting, which WebView2 scales pages by on top of the display's scale
	gone    atomic.Bool
	loaded  chan struct{}
	resized func() // the window changed size (app windows)
}

var (
	pagesMu sync.Mutex
	pages   = map[uintptr]*page{}
)

func pageOf(hwnd uintptr) *page {
	pagesMu.Lock()
	defer pagesMu.Unlock()
	return pages[hwnd]
}

// openPage puts url into hwnd, which must have been made on the window thread. The page starts loading; loaded
// is closed when it's in. On failure the window is destroyed.
func (v *WebView) openPage(hwnd uintptr, url string, card bool) (*page, error) {
	var err error
	for try := 0; try < 3; try++ {
		if try > 0 { // right after an update, the old Noodle's browser may still be closing with the same files
			v.debug("webview: %v, trying again", err)
			time.Sleep(700 * time.Millisecond)
		}
		var p *page
		if p, err = v.tryPage(hwnd, url, card); err == nil {
			pagesMu.Lock()
			pages[hwnd] = p
			pagesMu.Unlock()
			return p, nil
		}
		if errors.Is(err, ErrNoWebView) {
			break
		}
		v.mu.Lock()
		v.env = 0 // start afresh
		v.mu.Unlock()
	}
	onUI(func() { pDestroyWindow.Call(hwnd) })
	return nil, err
}

func (v *WebView) tryPage(hwnd uintptr, url string, card bool) (*page, error) {
	env, err := v.environment()
	if err != nil {
		return nil, err
	}
	p := &page{view: v, hwnd: hwnd, card: card, text: 1, loaded: make(chan struct{})}
	made := make(chan error, 2)
	done := newHandler(guid{0x6c4819f3, 0xc9b7, 0x4260, [8]byte{0x81, 0x27, 0xc9, 0xf5, 0xbd, 0xe7, 0xf6, 0x8c}}, func(hr, ctl uintptr) {
		if int32(uint32(hr)) < 0 || ctl == 0 {
			made <- fmt.Errorf("making the page: error 0x%08x", uint32(hr))
			return
		}
		c := com(ctl)
		c.addRef()
		if p.gone.Load() { // gave up waiting
			_ = c.call(ctlClose)
			c.release()
			return
		}
		p.ctl = c
		made <- p.start(url)
	})
	onUI(func() {
		if err := env.call(envCreateController, hwnd, done); err != nil {
			made <- fmt.Errorf("making the page: %w", err)
		}
	})
	select {
	case err = <-made:
	case <-time.After(10 * time.Second):
		err = errors.New("making the page took too long")
	}
	if err != nil {
		onUI(p.drop)
		return nil, err
	}
	return p, nil
}

// start sets the page up and sends it to url. On the window thread.
func (p *page) start(url string) error {
	if err := p.ctl.call(ctlGetCoreWebView2, uintptr(unsafe.Pointer(&p.core))); err != nil {
		return fmt.Errorf("reaching the page: %w", err)
	}
	var set com
	if p.core.call(coreGetSettings, uintptr(unsafe.Pointer(&set))) == nil && set != 0 {
		for _, m := range []int{setPutStatusBar, setPutDevTools, setPutContextMenus, setPutZoomControl} {
			_ = set.call(m, 0)
		}
		if s3 := set.as(&iidSettings3); s3 != 0 {
			_ = s3.call(set3PutAccelerator, 0) // no F5, Ctrl+P and the like
			s3.release()
		}
		set.release()
	}
	if c2 := p.ctl.as(&iidController2); c2 != 0 { // the colour before the page has drawn
		light, dark := uint32(0xEAF1F6), uint32(0x16171A) // blue, green, red
		if p.card {
			light, dark = 0xFFFFFF, 0x1C1E22
		}
		bgr := light
		if darkMode() {
			bgr = dark
		}
		r, g, b := bgr&0xFF, bgr>>8&0xFF, bgr>>16&0xFF
		_ = c2.call(ctl2PutBackground, uintptr(0xFF|r<<8|g<<16|b<<24)) // bytes are A, R, G, B
		c2.release()
	}
	if c3 := p.ctl.as(&iidController3); c3 != 0 {
		var scale float64
		if c3.call(ctl3GetRasterScale, uintptr(unsafe.Pointer(&scale))) == nil {
			if t := scale / dpiScale(p.hwnd); t >= 1 && t <= 2.25 {
				p.text = t
			}
		}
		c3.release()
	}
	var token int64
	var once sync.Once
	_ = p.core.call(coreAddNavCompleted, newHandler(guid{0xd33a35bf, 0x1c49, 0x4f98, [8]byte{0x93, 0xab, 0x00, 0x6e, 0x05, 0x33, 0xfe, 0x1c}},
		func(_, _ uintptr) { once.Do(func() { close(p.loaded) }) }), uintptr(unsafe.Pointer(&token)))
	_ = p.core.call(coreAddProcFailed, newHandler(guid{0x79e0aea4, 0x990b, 0x42d9, [8]byte{0xaa, 0x1d, 0x0f, 0xcc, 0x2e, 0x5b, 0xc7, 0xf1}},
		func(_, args uintptr) {
			var kind int32 = -1
			_ = com(args).call(3, uintptr(unsafe.Pointer(&kind))) // get_ProcessFailedKind
			p.view.debug("webview: a browser process ended (kind %d)", kind)
			if kind == 0 { // the whole engine: start it afresh for the next window
				go func() { p.view.mu.Lock(); p.view.env = 0; p.view.mu.Unlock() }()
			}
			if kind == 0 || kind == 1 { // or this page: take the window down rather than leave a blank one
				pPostMessageW.Call(p.hwnd, wmClose, 0, 0)
			}
		}), uintptr(unsafe.Pointer(&token)))
	_ = p.core.call(coreAddWinClose, newHandler(guid{0x5c19e9e0, 0x092f, 0x486b, [8]byte{0xaf, 0xfa, 0xca, 0x82, 0x31, 0x91, 0x30, 0x39}},
		func(_, _ uintptr) { pPostMessageW.Call(p.hwnd, wmClose, 0, 0) }), uintptr(unsafe.Pointer(&token))) // window.close()
	_ = p.ctl.call(ctlPutIsVisible, 1)
	return p.core.call(coreNavigate, uintptr(unsafe.Pointer(u16(url))))
}

// bounds places the page inside its window, in the window's pixels.
func (p *page) bounds(r rect) {
	onUI(func() {
		if p.ctl == 0 || p.gone.Load() {
			return
		}
		if runtime.GOARCH == "arm64" { // passed in two registers there, by address on x64
			w := *(*[2]uintptr)(unsafe.Pointer(&r))
			_ = p.ctl.call(ctlPutBounds, w[0], w[1])
			return
		}
		_ = p.ctl.call(ctlPutBounds, uintptr(unsafe.Pointer(&r)))
	})
}

func (p *page) visible(on bool) {
	v := uintptr(0)
	if on {
		v = 1
	}
	onUI(func() {
		if p.ctl != 0 && !p.gone.Load() {
			_ = p.ctl.call(ctlPutIsVisible, v)
		}
	})
}

func (p *page) moved() {
	onUI(func() {
		if p.ctl != 0 && !p.gone.Load() {
			_ = p.ctl.call(ctlNotifyMoved)
		}
	})
}

// drop lets go of the page. On the window thread.
func (p *page) drop() {
	p.gone.Store(true)
	if p.ctl != 0 {
		_ = p.ctl.call(ctlClose)
		p.core.release()
		p.ctl.release()
		p.ctl, p.core = 0, 0
	}
}

// close ends the page and its window.
func (p *page) close() {
	onUI(func() {
		p.drop()
		pagesMu.Lock()
		delete(pages, p.hwnd)
		pagesMu.Unlock()
		pDestroyWindow.Call(p.hwnd)
	})
}

// webProc is the window procedure for both kinds of window.
func webProc(hwnd, message, wparam, lparam uintptr) uintptr {
	p := pageOf(hwnd)
	if p != nil {
		switch message {
		case wmClose:
			p.close()
			return 0
		case 0x0021: // WM_MOUSEACTIVATE: clicking the card must not take the keyboard from your editor
			if p.card {
				return 3 // MA_NOACTIVATE
			}
		case 0x0014: // WM_ERASEBKGND: the page covers it all
			return 1
		case 0x0005: // WM_SIZE
			if wparam != 1 && p.resized != nil { // not minimised
				p.resized()
			}
		case 0x0003: // WM_MOVE
			if !p.card {
				p.moved()
			}
		case 0x0007: // WM_SETFOCUS
			if !p.card && p.ctl != 0 {
				_ = p.ctl.call(ctlMoveFocus, 0)
			}
			return 0
		case 0x02E0: // WM_DPICHANGED: moved to a screen with another scale
			if !p.card {
				r := *(**rect)(unsafe.Pointer(&lparam))
				pSetWindowPos.Call(hwnd, 0, uintptr(r.left), uintptr(r.top), uintptr(r.w()), uintptr(r.h()), swpNoZOrder|swpNoActivate)
			}
			return 0
		}
	}
	r, _, _ := pDefWindowProcW.Call(hwnd, message, wparam, lparam)
	return r
}

// ---- Bits shared by the windows ----

// darkMode reports whether Windows' apps are set to dark.
func darkMode() bool {
	h, ok := openKey(`Software\Microsoft\Windows\CurrentVersion\Themes\Personalize`, syscall.KEY_READ)
	if !ok {
		return false
	}
	defer syscall.RegCloseKey(h)
	var typ, v uint32
	n := uint32(4)
	return syscall.RegQueryValueEx(h, u16("AppsUseLightTheme"), nil, &typ, (*byte)(unsafe.Pointer(&v)), &n) == nil && typ == regDWORD && v == 0
}

func dwmSet(hwnd uintptr, attr uintptr, v uint32) bool {
	if pDwmSetAttribute.Find() != nil {
		return false
	}
	r, _, _ := pDwmSetAttribute.Call(hwnd, attr, uintptr(unsafe.Pointer(&v)), 4)
	return r == 0
}

// monitorAt is the monitor holding the middle of r: its handle's scale and whole area.
func monitorAt(r rect) (float64, rect) {
	cx, cy := (r.left+r.right)/2, (r.top+r.bottom)/2
	mon, _, _ := pMonitorFromPoint.Call(uintptr(uint64(uint32(cy))<<32|uint64(uint32(cx))), 2)
	scale := 1.0
	if pGetDpiForMonitor.Find() == nil {
		var x, y uint32
		if hr, _, _ := pGetDpiForMonitor.Call(mon, 0, uintptr(unsafe.Pointer(&x)), uintptr(unsafe.Pointer(&y))); hr == 0 && x != 0 {
			scale = float64(x) / 96
		}
	}
	return scale, monitorRect(r)
}
