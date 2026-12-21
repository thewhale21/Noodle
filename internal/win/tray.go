//go:build windows

package win

import (
	"os"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"unsafe"
)

// MenuItem is one row of the tray menu. Rebuilt on every click, so it always reflects current state.
type MenuItem struct {
	Text      string
	Checked   bool
	Disabled  bool
	Separator bool
	Sub       []MenuItem
	OnClick   func()
}

const (
	wmRunQueued = wmApp + 1
	wmTrayIcon  = wmApp + 2
	trayID      = 1
)

// Tray is the notification-area icon, its menu and the app's message loop.
type Tray struct {
	OnMenu func() []MenuItem

	hwnd        uintptr
	icon        uintptr
	tip         string
	taskbarMsg  uint32
	mu          sync.Mutex
	queue       []func()
	menuActions map[uintptr]func()
}

var theTray *Tray

// NewTray creates the hidden window that receives the tray's messages. Call from the goroutine that
// will call Run (it is locked to its OS thread).
func NewTray(ico []byte, tip string, onMenu func() []MenuItem) (*Tray, error) {
	runtime.LockOSThread()
	t := &Tray{OnMenu: onMenu, tip: tip}
	theTray = t

	// LoadImage reads icons from a file, so the embedded .ico goes to a temp file first.
	if f, err := os.CreateTemp("", "noodle-*.ico"); err == nil {
		f.Write(ico)
		f.Close()
		defer os.Remove(f.Name())
		size, _, _ := pGetSystemMetrics.Call(49) // SM_CXSMICON
		t.icon, _, _ = pLoadImageW.Call(0, uintptr(unsafe.Pointer(u16(f.Name()))), imageIcon, size, size, lrLoadFromFile)
	}

	hinst, _, _ := pGetModuleHandleW.Call(0)
	class := u16("NoodleTrayWindow")
	wc := wndClassEx{
		cbSize: uint32(unsafe.Sizeof(wndClassEx{})), lpfnWndProc: syscall.NewCallback(trayProc),
		hInstance: hinst, lpszClassName: class,
	}
	if r, _, err := pRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc))); r == 0 {
		return nil, err
	}
	// A real (never shown) top-level window, not a message-only one: only those get the
	// "TaskbarCreated" broadcast that tells us Explorer restarted and the icon needs re-adding.
	h, _, err := pCreateWindowExW.Call(0, uintptr(unsafe.Pointer(class)), uintptr(unsafe.Pointer(u16("Noodle"))), 0, 0, 0, 0, 0, 0, 0, hinst, 0)
	if h == 0 {
		return nil, err
	}
	t.hwnd = h
	m, _, _ := pRegisterWindowMessageW.Call(uintptr(unsafe.Pointer(u16("TaskbarCreated"))))
	t.taskbarMsg = uint32(m)
	t.notify(nimAdd)
	return t, nil
}

func (t *Tray) notify(op uintptr) {
	nid := notifyIconData{
		cbSize: uint32(unsafe.Sizeof(notifyIconData{})), hWnd: t.hwnd, uID: trayID,
		uFlags: nifMessage | nifIcon | nifTip, uCallbackMessage: wmTrayIcon, hIcon: t.icon,
	}
	copy(nid.szTip[:], syscall.StringToUTF16(t.tip))
	pShellNotifyIconW.Call(op, uintptr(unsafe.Pointer(&nid)))
}

// SetTip changes the hover text. Safe from any goroutine.
func (t *Tray) SetTip(tip string) {
	t.Do(func() {
		if tip != t.tip {
			t.tip = tip
			t.notify(nimModify)
		}
	})
}

// Do runs fn on the UI thread. Safe from any goroutine.
func (t *Tray) Do(fn func()) {
	t.mu.Lock()
	t.queue = append(t.queue, fn)
	t.mu.Unlock()
	pPostMessageW.Call(t.hwnd, wmRunQueued, 0, 0)
}

// Quit ends the message loop. Safe from any goroutine.
func (t *Tray) Quit() { pPostMessageW.Call(t.hwnd, wmClose, 0, 0) }

// Run is the message loop. It returns after Quit.
func (t *Tray) Run() {
	var m msg
	for {
		r, _, _ := pGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(r) <= 0 { // WM_QUIT (0) or an error (-1)
			break
		}
		pTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		pDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}
}

func trayProc(hwnd, message, wparam, lparam uintptr) uintptr {
	t := theTray
	if t == nil {
		r, _, _ := pDefWindowProcW.Call(hwnd, message, wparam, lparam)
		return r
	}
	switch uint32(message) {
	case wmRunQueued:
		t.mu.Lock()
		q := t.queue
		t.queue = nil
		t.mu.Unlock()
		for _, fn := range q {
			fn()
		}
		return 0
	case wmTrayIcon:
		switch uint32(lparam) {
		case wmLButtonUp, wmRButtonUp, wmContextMenu:
			t.showMenu()
		}
		return 0
	case wmClose:
		t.notify(nimDelete)
		pDestroyWindow.Call(hwnd)
		return 0
	case wmDestroy:
		pPostQuitMessage.Call(0)
		return 0
	}
	if t.taskbarMsg != 0 && uint32(message) == t.taskbarMsg {
		t.notify(nimAdd) // Explorer restarted: put the icon back
		return 0
	}
	r, _, _ := pDefWindowProcW.Call(hwnd, message, wparam, lparam)
	return r
}

func (t *Tray) showMenu() {
	if t.OnMenu == nil {
		return
	}
	items := t.OnMenu()
	t.menuActions = map[uintptr]func(){}
	var next uintptr = 1
	var build func(items []MenuItem) uintptr
	build = func(items []MenuItem) uintptr {
		menu, _, _ := pCreatePopupMenu.Call()
		for _, it := range items {
			text := u16(strings.ReplaceAll(it.Text, "&", "&&")) // kept as a pointer so it stays alive until the calls below
			switch {
			case it.Separator:
				pAppendMenuW.Call(menu, mfSeparator, 0, 0)
			case len(it.Sub) > 0:
				pAppendMenuW.Call(menu, mfPopup|mfString, build(it.Sub), uintptr(unsafe.Pointer(text)))
			default:
				flags := uintptr(mfString)
				if it.Checked {
					flags |= mfChecked
				}
				if it.Disabled || it.OnClick == nil {
					flags |= mfGrayed
				}
				id := next
				next++
				if it.OnClick != nil {
					t.menuActions[id] = it.OnClick
				}
				pAppendMenuW.Call(menu, flags, id, uintptr(unsafe.Pointer(text)))
			}
		}
		return menu
	}
	menu := build(items)
	defer pDestroyMenu.Call(menu)

	var pt point
	pGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	// The documented dance: the window must be foreground for the menu to close when you click away.
	pSetForegroundWindow.Call(t.hwnd)
	cmd, _, _ := pTrackPopupMenu.Call(menu, tpmRightButton|tpmReturnCmd, uintptr(pt.x), uintptr(pt.y), 0, t.hwnd, 0)
	pPostMessageW.Call(t.hwnd, wmNull, 0, 0)
	if fn := t.menuActions[cmd]; cmd != 0 && fn != nil {
		fn()
	}
}
