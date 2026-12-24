//go:build windows

// Noodle for Windows: desk-stretch reminders while Claude Code runs a long prompt.
//
//	noodle.exe                    run the tray app
//	noodle.exe settings           open the settings window
//	noodle.exe hook <event>       what the Claude Code hooks run: hands prompt/stop to the running app
//	noodle.exe uninstall [/S]     remove Noodle and its hooks
package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"noodle/internal/assets"
	"noodle/internal/cardhost"
	"noodle/internal/cardsrv"
	"noodle/internal/engine"
	"noodle/internal/hooks"
	"noodle/internal/store"
	"noodle/internal/update"
	"noodle/internal/win"
)

var version = "0.13.0-dev"

func goarch() string { return runtime.GOARCH }

func main() {
	win.InitDPI()
	openSettings, justUpdated := false, false
	if len(os.Args) > 1 {
		switch strings.ToLower(os.Args[1]) {
		case "settings", "/settings", "--settings":
			win.LetOthersComeForward() // the Noodle that's already running
			if cardsrv.SendEvent(cardsrv.DefaultAddr, "settings", time.Second) {
				return // already running: it opens the window
			}
			openSettings = true
		case "updated": // the installer starts us this way after an update
			openSettings, justUpdated = true, true
		case "hook":
			runHook(os.Args[2:])
			return
		case "uninstall", "/uninstall", "--uninstall":
			runUninstall(os.Args[2:])
			return
		case "show", "intro":
			cardsrv.SendEvent(cardsrv.DefaultAddr, strings.ToLower(os.Args[1]), time.Second)
			return
		case "version", "--version", "/version":
			win.Info("Noodle", "Noodle for Windows "+version)
			return
		}
	}
	runApp(openSettings, justUpdated)
}

func dataDir() string { return store.DefaultDir() }

// ---- Logging: a GUI app has no console, so debug lines go to noodle.log ----

type logger struct {
	mu sync.Mutex
	f  *os.File
}

func newLogger(dir string) *logger {
	_ = os.MkdirAll(dir, 0o755)
	p := filepath.Join(dir, "noodle.log")
	if st, err := os.Stat(p); err == nil && st.Size() > 512<<10 {
		os.Remove(p)
	}
	f, _ := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	return &logger{f: f}
}

func (l *logger) Log(msg string) {
	if l == nil || l.f == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	fmt.Fprintf(l.f, "%s %s\n", time.Now().Format("2006-01-02 15:04:05"), msg)
}

// ---- The tray app ----

type app struct {
	st       *store.Store
	eng      *engine.Engine
	tray     *win.Tray
	settings hooks.Settings
	exe      string
	log      *logger
	upd      *update.Service
	view     *win.WebView

	setMu      sync.Mutex
	setWin     *win.AppWindow
	setOpening bool
	offered    string // the update version already asked about this run
}

func runApp(openSettings, justUpdated bool) {
	runtime.LockOSThread() // the tray's message loop must stay on this thread
	if !win.SingleInstance(`Local\NoodleStretchApp`) {
		win.LetOthersComeForward()
		cardsrv.SendEvent(cardsrv.DefaultAddr, "settings", time.Second) // opening it again opens its settings
		return
	}
	dir := dataDir()
	log := newLogger(dir)
	log.Log("starting Noodle " + version)

	st, err := store.New(dir, assets.Resources())
	if err != nil {
		win.Error("Noodle", "Noodle couldn't start:\n\n"+err.Error())
		return
	}
	st.Debug = log.Log
	srv, err := cardsrv.New(assets.Resources(), cardsrv.DefaultAddr)
	if err == nil {
		err = srv.Start()
	}
	if err != nil {
		win.Error("Noodle", "Noodle couldn't start its local listener on "+cardsrv.DefaultAddr+
			".\nAnother program may be using that port.\n\n"+err.Error())
		return
	}

	view := win.NewWebView(filepath.Join(dir, "webview"), log.Log)
	if err := view.Start(); err != nil {
		log.Log("webview: " + err.Error())
		if errors.Is(err, win.ErrNoWebView) {
			go win.AskForWebView()
		} else {
			go win.Error("Noodle", "Noodle couldn't start WebView2, which shows its cards and settings:\n\n"+err.Error())
		}
	}
	host := cardhost.New(assets.Resources(), srv, &win.WebCard{View: view,
		Screen: func() string { return st.Config().Screen }, AnimationsOff: func() bool { return !win.AnimationsOn() }})
	host.Debug = log.Log
	host.AnimationsOff = func() bool { return !win.AnimationsOn() }
	eng := engine.New(st, host, engine.Env{IdleSeconds: win.IdleSeconds, OnCall: win.CallInProgress, FullScreen: win.FullScreen, Locked: win.Locked, Debug: log.Log})
	host.OnAction = eng.HandleAction

	exe, _ := os.Executable()
	a := &app{st: st, eng: eng, view: view, settings: hooks.Settings{Path: hooks.DefaultPath()}, exe: exe, log: log}
	a.upd = a.newUpdater()
	a.tray, err = win.NewTray(assets.Icon, "Noodle", a.menu)
	if err != nil {
		win.Error("Noodle", "Noodle couldn't create its tray icon:\n\n"+err.Error())
		return
	}
	eng.OnChange = a.refresh
	srv.OnEvent = func(name string) {
		switch name {
		case "quit":
			a.tray.Quit()
		case "ping":
		case "settings":
			a.openSettings("")
		default:
			eng.HandleEvent(name)
		}
	}
	eng.Start()
	a.refresh()

	// An update from the card ends with a card, one from Settings with Settings.
	fromCard := justUpdated && st.State().QuietUpdate
	if st.State().QuietUpdate {
		st.UpdateState(func(s *store.State) { s.QuietUpdate = false })
	}
	if fromCard {
		openSettings = false
	}
	// First launch: say hi.
	if s := st.State(); fromCard {
		time.AfterFunc(3*time.Second, func() { eng.Updated(version) })
	} else if s.Onboarded == nil || !*s.Onboarded {
		time.AfterFunc(1500*time.Millisecond, eng.ShowWelcome)
	} else if !openSettings { // a window of its own says it's running just as well
		time.AfterFunc(3*time.Second, eng.Hello)
	}
	if openSettings {
		wait, pane := 300*time.Millisecond, ""
		if justUpdated {
			// The old settings window's browser may still be closing. It shares a profile with the new one,
			// and starting while it shuts down can lose the window.
			wait, pane = 2*time.Second, "overview&updated=1"
		}
		time.AfterFunc(wait, func() { a.openSettings(pane) })
	}
	// Installers from updates that are done, and the browser data older versions kept.
	for _, d := range []string{"updates", "edge-profile", "ui-profile"} {
		os.RemoveAll(filepath.Join(dir, d))
	}
	go a.updateLoop()
	// Keeps the done count honest across midnight and the tooltip in sync when a pause expires.
	go func() {
		for range time.Tick(time.Minute) {
			a.refresh()
		}
	}()

	a.tray.Run()

	log.Log("quitting")
	// An update (or Quit) must not leave the settings window behind, still showing "Installing…".
	a.setMu.Lock()
	sw := a.setWin
	a.setMu.Unlock()
	if sw.Alive() {
		sw.Close()
	}
	eng.Stop()
	host.Close()
	time.Sleep(300 * time.Millisecond) // let the card window close
	srv.Close()
}

func (a *app) refresh() {
	if a.tray == nil {
		return
	}
	n := a.st.DoneToday()
	tip := fmt.Sprintf("Noodle: %d %s today", n, plural(n, "stretch", "stretches"))
	if p := a.eng.PausedUntil(); p != nil {
		tip += " (paused)"
	}
	a.tray.SetTip(tip)
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// ---- The hook client ----

// runHook is what the Claude Code hooks run. It passes the event to the running app, and starts the app
// first if it isn't running (like `open -g` does on macOS). It must stay quick: Claude waits on it.
func runHook(args []string) {
	if len(args) == 0 {
		return
	}
	event := strings.ToLower(args[0])
	if cardsrv.SendEvent(cardsrv.DefaultAddr, event, 700*time.Millisecond) {
		return
	}
	if event != "prompt" {
		return // nothing to stop, and not worth starting the app for
	}
	exe, err := os.Executable()
	if err != nil || win.StartDetached(exe) != nil {
		return
	}
	for i := 0; i < 25; i++ {
		time.Sleep(100 * time.Millisecond)
		if cardsrv.SendEvent(cardsrv.DefaultAddr, event, 300*time.Millisecond) {
			return
		}
	}
}

// ---- Uninstall ----

func runUninstall(args []string) {
	silent := false
	for _, a := range args {
		if strings.EqualFold(a, "/S") || strings.EqualFold(a, "-S") {
			silent = true
		}
	}
	exe, _ := os.Executable()
	dir := filepath.Dir(exe)
	if !silent && !win.Confirm("Uninstall Noodle",
		"Remove Noodle, and take its hooks out of your Claude Code settings if you linked it?\n\nYour settings, achievements and stretch log in "+
			hooks.Tilde(dataDir())+" are kept.") {
		return
	}
	// Quit the running app so its files can go.
	cardsrv.SendEvent(cardsrv.DefaultAddr, "quit", time.Second)
	for i := 0; i < 30 && cardsrv.SendEvent(cardsrv.DefaultAddr, "ping", 200*time.Millisecond); i++ {
		time.Sleep(100 * time.Millisecond)
	}
	time.Sleep(500 * time.Millisecond)

	var problems []string
	s := hooks.Settings{Path: hooks.DefaultPath()}
	if plan, err := s.Plan(false, ""); err != nil {
		problems = append(problems, err.Error())
	} else if plan.Changed {
		if _, err := s.Apply(plan); err != nil {
			problems = append(problems, "Couldn't update "+hooks.Tilde(s.Path)+": "+err.Error())
		}
	}
	// The browser profiles and downloads are only caches, and can be hundreds of MB. The settings, badges and
	// stretch log stay, so installing again picks up where this left off.
	for _, d := range []string{"webview", "edge-profile", "ui-profile", "updates"} {
		for i := 0; i < 8 && os.RemoveAll(filepath.Join(dataDir(), d)) != nil; i++ {
			time.Sleep(250 * time.Millisecond) // the browser lets go of its files a moment after we quit
		}
	}
	win.SetRunAtLogin(false, "")
	win.UnregisterUninstall()
	os.Remove(startMenuShortcut())

	// The running exe can't delete itself: a hidden cmd waits a moment, then removes the folder.
	win.StartHidden(`cmd.exe /d /s /c "ping -n 3 127.0.0.1 >nul & rmdir /s /q "` + dir + `""`)
	if !silent {
		msg := "Noodle was removed."
		if len(problems) > 0 {
			msg += "\n\nBut:\n" + strings.Join(problems, "\n")
		}
		win.Info("Uninstall Noodle", msg)
	}
}

func startMenuShortcut() string {
	return filepath.Join(os.Getenv("APPDATA"), `Microsoft\Windows\Start Menu\Programs\Noodle.lnk`)
}
