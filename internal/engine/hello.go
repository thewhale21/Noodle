package engine

import (
	"time"

	"noodle/internal/store"
)

// HelloID is the card that says Noodle is running, when it starts and when you're back after a while away.
// Like the other notices it is never logged.
const HelloID = "hello"

// HelloSeconds is how long it stays. It only needs a glance, so it doesn't follow the setting for other cards.
var HelloSeconds = 12.0

// Hello asks for the hello card. If it can't show just now because the PC is still locked, it waits for that.
func (e *Engine) Hello() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.hello = "Noodle is running"
	e.helloTick()
}

// noticeReturn asks for a hello when a PC that was locked or asleep for a real break is back. now is the wall clock.
func (e *Engine) noticeReturn(now time.Time, asleep bool) {
	locked := e.Env.Locked != nil && e.Env.Locked()
	if locked && e.lockedAt.IsZero() {
		e.lockedAt = now
	}
	if asleep || (!locked && !e.lockedAt.IsZero() && now.Sub(e.lockedAt) >= secs(IdleBreakSeconds)) {
		e.hello = "Welcome back"
	}
	if !locked {
		e.lockedAt = time.Time{}
	}
}

// helloTick shows the hello card if one is due. It reports whether it did.
func (e *Engine) helloTick() bool {
	title := e.hello
	if title == "" {
		return false
	}
	now := time.Now()
	reason := e.holding(now)
	if reason == Locked {
		return false // it's for whoever unlocks it
	}
	e.hello = ""
	if !e.Store.Config().SayHello || e.current != nil || e.welcomeShowing || e.delayTimer != nil {
		return false
	}
	if reason != "" {
		e.debug("not saying hello: %s", reason)
		return false
	}
	e.present(e.helloCard(title), 0, 0, "")
	return true
}

func (e *Engine) helloCard(title string) store.Exercise {
	c, due := e.Store.Config(), e.timerDue()
	line, spec := "I'm in the background, and I'll pop up while Claude is working.", "Ready when you are"
	if c.OnTimer() {
		line = "I'm in the background, and I'll pop up when it's time to stretch."
		if len(e.Store.EnabledExercises(c)) > 0 && c.WorkHours.Contains(due) && !c.QuietHours.Contains(due) {
			spec = "Next stretch about " + due.Format("15:04")
		}
	}
	return store.Exercise{ID: HelloID, Name: title, Instruction: line, Spec: spec, Figure: "figures/wave.svg"}
}

func helloExtras() map[string]any {
	return map[string]any{"kind": HelloID, "primaryLabel": "Got it", "noSnooze": true, "doneText": "See you soon."}
}
