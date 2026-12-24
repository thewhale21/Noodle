//go:build windows

package main

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"noodle/internal/assets"
	"noodle/internal/engine"
	"noodle/internal/settingsapi"
	"noodle/internal/store"
	"noodle/internal/update"
	"noodle/internal/webui"
	"noodle/internal/win"
)

// appSys is the settings window's view of the running app.
type appSys struct{ a *app }

func (s appSys) DoneToday() int          { return s.a.st.DoneToday() }
func (s appSys) NextDue() time.Time      { return s.a.eng.TimerDue() }
func (s appSys) PausedUntil() *time.Time { return s.a.eng.PausedUntil() }
func (s appSys) Blocked() string {
	if r := s.a.eng.BlockedReason(time.Now()); r == engine.OnCall || r == engine.FullScreen {
		return r
	}
	return ""
}
func (s appSys) Pause(t *time.Time)     { s.a.eng.Pause(t) }
func (s appSys) ShowNow()               { s.a.eng.HandleEvent("show") }
func (s appSys) ShowNudge(kind string)  { s.a.eng.ShowNudge(kind) }
func (s appSys) ShowSummary()           { s.a.eng.HandleEvent("show-summary") }
func (s appSys) ShowExercise(id string) { s.a.eng.HandleEvent("show:" + id) }
func (s appSys) Holiday(back time.Time) { s.a.eng.Holiday(back) }
func (s appSys) Intro()                 { s.a.eng.ShowWelcome() }
func (s appSys) RestartTimer()          { s.a.eng.RestartTimer() }
func (s appSys) Login() bool            { return win.RunAtLogin() }
func (s appSys) SetLogin(on bool) error {
	return win.SetRunAtLogin(on, s.a.exe)
}
func (s appSys) Open(path string)              { win.OpenFile(path) }
func (s appSys) Screens() []settingsapi.Screen { return win.Screens() }

// openSettings shows the settings window, or brings it forward if it's already open. pane may be "".
func (a *app) openSettings(pane string) {
	a.setMu.Lock()
	if a.setWin.Alive() {
		a.setWin.Focus()
		a.setMu.Unlock()
		return
	}
	if a.setOpening {
		a.setMu.Unlock()
		return
	}
	a.setOpening = true
	a.setMu.Unlock()

	go func() {
		done := func(w *win.AppWindow) {
			a.setMu.Lock()
			a.setWin, a.setOpening = w, false
			a.setMu.Unlock()
		}
		srv := webui.New(assets.Resources(), "settings.html", "Noodle Settings", assets.Icon)
		(&settingsapi.API{
			Store: a.st, Sys: appSys{a}, Hooks: a.settings, Exe: a.exe, Version: version,
			DataDir: dataDir(), Updates: a.upd, OnChange: a.refresh,
		}).Register(srv)
		url, err := srv.Start()
		if err != nil {
			done(nil)
			win.Error("Noodle", "Couldn't open settings:\n\n"+err.Error())
			return
		}
		if pane != "" {
			url += "#pane=" + pane
		}
		w, err := a.view.OpenApp(url, "Noodle Settings", 800, 640)
		if err != nil {
			srv.Close()
			done(nil)
			a.log.Log("settings window: " + err.Error())
			if errors.Is(err, win.ErrNoWebView) {
				win.AskForWebView()
				return
			}
			win.Error("Noodle", "Couldn't open settings:\n\n"+err.Error())
			return
		}
		done(w)
		w.Wait()
		srv.Close()
		done(nil)
	}()
}

// ---- Updates ----

func (a *app) newUpdater() *update.Service {
	return &update.Service{
		Repo: update.Repo, Current: version, Arch: goarch(), Dir: filepath.Join(dataDir(), "updates"),
		Skipped:    func() string { return a.st.State().SkippedVersion },
		SetSkipped: func(v string) { a.st.UpdateState(func(s *store.State) { s.SkippedVersion = v }) },
		Checked:    func(t time.Time) { a.st.UpdateState(func(s *store.State) { s.LastUpdateCheck = &t }) },
		Install: func(path string) error {
			// /S: no windows. /KEEP: leave settings, start-up choice and hooks as they are.
			if err := win.StartDetached(path, "/S", "/KEEP"); err != nil {
				return err
			}
			a.log.Log("update installer started: " + path)
			time.AfterFunc(800*time.Millisecond, a.tray.Quit) // the installer waits for us to go
			return nil
		},
	}
}

// updateLoop checks GitHub shortly after start and then about once a day, if the user hasn't turned it off.
func (a *app) updateLoop() {
	time.Sleep(90 * time.Second)
	for {
		c := a.st.Config()
		last := a.st.State().LastUpdateCheck
		if c.CheckUpdates && a.upd.Status().Enabled && (last == nil || time.Since(*last) > 23*time.Hour) {
			st := a.upd.Check(context.Background(), false)
			a.log.Log(fmt.Sprintf("update check: %s %v", st.State, st.Error))
			if st.State == "available" && st.Latest != nil {
				a.offerUpdate(st.Latest)
			}
		}
		time.Sleep(time.Hour)
	}
}

// How long Snooze on the update card holds it back, and how soon to try again when it couldn't be shown
// (paused, quiet hours, on a call).
var offerMu sync.Mutex // guards app.offered, which timers and the card callbacks both touch

var (
	updateSnooze = 4 * time.Hour
	updateRetry  = 15 * time.Minute
)

// offerUpdate lets the character say a new version is out: Update now installs it, Snooze asks again in a
// few hours. Closing it or letting it time out asks again at the next daily check. If the card
// can't be drawn it falls back to a plain Yes/No box.
func (a *app) offerUpdate(r *update.Release) {
	offerMu.Lock()
	if a.offered == r.Version {
		offerMu.Unlock()
		return
	}
	offerMu.Unlock()
	if a.st.State().SkippedVersion == r.Version {
		return
	}
	if a.view.Start() != nil {
		a.offerUpdateDialog(r)
		return
	}
	shown := a.eng.ShowUpdate(engine.UpdateOffer{
		Version: r.Version, Current: version, Notes: releaseNotes(r.Notes),
		Install: func() error {
			err := a.updateFromCard()
			if err != nil {
				a.log.Log("update failed: " + err.Error())
				offerMu.Lock()
				a.offered = "" // the next daily check asks again
				offerMu.Unlock()
				go win.Error("Noodle", "Couldn't update:\n\n"+err.Error())
			}
			return err
		},
		Later: func(outcome string) {
			offerMu.Lock()
			a.offered = "" // the next daily check asks again
			offerMu.Unlock()
			if outcome == "snoozed" {
				time.AfterFunc(updateSnooze, func() { a.offerUpdate(r) })
			}
		},
	})
	if !shown {
		time.AfterFunc(updateRetry, func() { a.offerUpdate(r) })
		return
	}
	offerMu.Lock()
	a.offered = r.Version
	offerMu.Unlock()
}

// updateFromCard downloads and installs the update with its progress on the card, and leaves a note for the new
// version to come back with a card as well, rather than with Settings.
func (a *app) updateFromCard() error {
	for joined := false; ; joined = true { // already started from Settings: follow that one
		st := a.upd.Status()
		if st.State != "downloading" && st.State != "installing" {
			if joined {
				return errors.New(st.Error)
			}
			break
		}
		a.eng.UpdateProgress(st.Progress, st.State == "installing")
		time.Sleep(200 * time.Millisecond)
	}
	quiet := func(on bool) { a.st.UpdateState(func(s *store.State) { s.QuietUpdate = on }) }
	quiet(true)
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		t := time.NewTicker(200 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				if st := a.upd.Status(); st.State == "downloading" {
					a.eng.UpdateProgress(st.Progress, false)
				}
			}
		}
	}()
	if err := a.upd.InstallLatest(context.Background()); err != nil {
		quiet(false)
		return err
	}
	a.eng.UpdateProgress(1, true)
	return nil
}

// releaseNotes turns a release's markdown bullets into a few short lines for the card.
func releaseNotes(md string) []string {
	var out []string
	for _, l := range strings.Split(md, "\n") {
		l = strings.TrimSpace(l)
		if !strings.HasPrefix(l, "- ") && !strings.HasPrefix(l, "* ") {
			continue
		}
		l = strings.TrimSpace(l[2:])
		if r := []rune(l); len(r) > 150 {
			l = string(r[:147]) + "…"
		}
		if l != "" {
			out = append(out, l)
		}
		if len(out) == 4 {
			break
		}
	}
	return out
}

// offerUpdateDialog is the plain fallback: Yes installs it, No ignores that version.
func (a *app) offerUpdateDialog(r *update.Release) {
	offerMu.Lock()
	a.offered = r.Version
	offerMu.Unlock()
	if win.Confirm("Noodle update",
		fmt.Sprintf("Noodle %s is available. You have %s.\n\nUpdate now? Your settings are kept and it only takes a few seconds.\n\n"+
			"Choose No to ignore this version. You can still update any time from Settings > General.", r.Version, version)) {
		if err := a.upd.InstallLatest(context.Background()); err != nil {
			win.Error("Noodle", "Couldn't update:\n\n"+err.Error())
		}
		return
	}
	a.upd.Skip()
}
