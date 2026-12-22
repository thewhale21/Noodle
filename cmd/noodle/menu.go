//go:build windows

package main

import (
	"fmt"
	"time"

	"noodle/internal/engine"
	"noodle/internal/store"
	"noodle/internal/win"
)

func item(text string, do func()) win.MenuItem { return win.MenuItem{Text: text, OnClick: do} }
func info(text string) win.MenuItem            { return win.MenuItem{Text: text, Disabled: true} }
func sep() win.MenuItem                        { return win.MenuItem{Separator: true} }

func clock(t time.Time) string {
	now := time.Now()
	switch days := int(time.Date(t.Year(), t.Month(), t.Day(), 12, 0, 0, 0, time.UTC).Sub(time.Date(now.Year(), now.Month(), now.Day(), 12, 0, 0, 0, time.UTC)).Hours() / 24); {
	case days == 0:
		return t.Format("15:04")
	case t.Hour() == 0 && t.Minute() == 0 && days == 1:
		return "tomorrow"
	case t.Hour() == 0 && t.Minute() == 0:
		return t.Format("Mon 2 Jan")
	case days == 1:
		return t.Format("15:04") + " tomorrow"
	}
	return t.Format("Mon 2 Jan 15:04")
}

// menu is rebuilt on every click, so it always reflects the current state. Everything adjustable lives in
// the settings window; the menu is just the quick things.
func (a *app) menu() []win.MenuItem {
	c := a.st.Config()
	n := a.st.DoneToday()

	items := []win.MenuItem{info(fmt.Sprintf("%d %s today", n, plural(n, "stretch", "stretches")))}
	if u := a.upd.Status(); u.State == "available" && u.Latest != nil {
		items = append(items, item("Update to "+u.Latest.Version+" available…", func() { a.openSettings("overview") }))
	}
	if !c.OnTimer() && !a.connected() {
		items = append(items, info("Not connected to Claude Code"), item("Connect to Claude Code…", func() { a.openSettings("claude") }))
	}
	items = append(items, sep())

	now := time.Now()
	if p := a.eng.PausedUntil(); p != nil {
		text := "Paused until "
		if a.st.State().OnHoliday(now) != "" {
			text = "On holiday until "
		}
		items = append(items, info(text+clock(*p)), item("Resume", func() { a.eng.Pause(nil) }), sep())
	} else if c.QuietHours.Contains(now) {
		items = append(items, info("Quiet hours"), sep())
	} else if !c.WorkHours.Contains(now) {
		text := "Outside your hours"
		if t := c.WorkHours.Next(now); !t.IsZero() {
			text += ". Back " + t.Format("Mon 15:04")
		}
		items = append(items, info(text), sep())
	} else if r := a.eng.BlockedReason(now); r == engine.OnCall {
		items = append(items, info("Holding cards: you're on a call"), sep())
	} else if r == engine.FullScreen {
		items = append(items, info("Holding cards: something is full screen"), sep())
	} else if due := a.eng.TimerDue(); !due.IsZero() {
		if due.Before(now) {
			due = now
		}
		items = append(items, info("Next stretch around "+clock(due)), sep())
	}
	items = append(items,
		item("Show one now", func() { a.eng.HandleEvent("show") }),
		item("Pause for 1 hour", func() { t := time.Now().Add(time.Hour).Truncate(time.Second); a.eng.Pause(&t) }),
		item("Pause until tomorrow", func() {
			n := time.Now()
			t := time.Date(n.Year(), n.Month(), n.Day()+1, 0, 0, 0, 0, n.Location())
			a.eng.Pause(&t)
		}),
		item("Going on holiday…", func() { a.openSettings("overview&holiday=1") }),
		sep(),
		item("Say hi to "+store.CastFrom(c.Character).Name(), a.eng.ShowWelcome),
		item("Settings…", func() { a.openSettings("") }),
		sep(),
		item("Quit", a.tray.Quit),
	)
	return items
}

func (a *app) connected() bool {
	ok, _ := a.settings.IsConnected(a.exe)
	return ok
}
