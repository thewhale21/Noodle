//go:build windows

package main

import (
	"context"
	"fmt"
	"path/filepath"
	"time"

	"noodle/internal/assets"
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
	if r := s.a.eng.BlockedReason(time.Now()); r == "on a call" {
		return r
	}
	return ""
}
func (s appSys) Pause(t *time.Time)    { s.a.eng.Pause(t) }
func (s appSys) ShowNow()              { s.a.eng.HandleEvent("show") }
func (s appSys) ShowNudge(kind string) { s.a.eng.ShowNudge(kind) }
func (s appSys) Intro()                { s.a.eng.ShowWelcome() }
func (s appSys) RestartTimer()         { s.a.eng.RestartTimer() }
func (s appSys) Login() bool           { return win.RunAtLogin() }
func (s appSys) SetLogin(on bool) error {
	return win.SetRunAtLogin(on, s.a.exe)
}
func (s appSys) Open(path string) { win.OpenFile(path) }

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
		browser, err := win.FindBrowser()
		if err != nil {
			done(nil)
			win.Error("Noodle", "Noodle's settings open in Microsoft Edge or Google Chrome, and neither was found.")
			return
		}
		// Nothing of ours is open (checked above), so any "Noodle Settings" window is a stray, for
		// example one left over from before an update. Clear it so there's only ever one.
		if win.CloseTitled("Noodle Settings") {
			a.log.Log("closed a stray settings window")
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
		w, err := win.OpenApp(browser, filepath.Join(dataDir(), "ui-profile"), url, "Noodle Settings", 800, 640)
		if err != nil {
			srv.Close()
			done(nil)
			a.log.Log("settings window: " + err.Error())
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

// offerUpdate asks once per new version: Yes installs it, No ignores that version.
func (a *app) offerUpdate(r *update.Release) {
	if a.offered == r.Version {
		return
	}
	a.offered = r.Version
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
