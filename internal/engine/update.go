package engine

import (
	"time"

	"noodle/internal/store"
)

// UpdateID is the card id for "a new version is out". It reuses the stretch card like the drink and posture
// reminders do, but is never logged and never counts as a stretch.
const UpdateID = "update"

// UpdateInstallDelay lets the card finish its goodbye before the installer takes the app away.
var UpdateInstallDelay = 1500 * time.Millisecond

// UpdateOffer is a new version to ask about. Install runs when the user taps Update now; Later runs on its
// own goroutine when the card goes away without that, with the outcome ("snoozed", "ignored", "closed").
type UpdateOffer struct {
	Version string
	Current string
	Notes   []string // a few lines of what's new, shown under "What's new"
	Install func()
	Later   func(outcome string)
}

// updateBlocked is why the update card shouldn't pop up right now, or "". Unlike the reminders it doesn't
// mind a card that has only just closed: it queues behind one that is still up.
func (e *Engine) updateBlocked(now time.Time) string {
	c, s := e.Store.Config(), e.Store.State()
	switch {
	case s.PausedUntil != nil && s.PausedUntil.After(now):
		return "paused"
	case c.QuietHours.Contains(now):
		return "quiet hours"
	case c.HoldDuringCalls && e.Env.OnCall != nil && e.Env.OnCall():
		return "on a call"
	}
	return ""
}

// ShowUpdate asks whether to update. It returns false when it can't ask right now (paused, quiet hours, on a
// call) so the caller can try again later; true means the offer was taken, shown now or queued behind a card.
func (e *Engine) ShowUpdate(o UpdateOffer) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if reason := e.updateBlocked(time.Now()); reason != "" {
		e.debug("update card not showing: %s", reason)
		return false
	}
	e.update = &o
	if e.current != nil || e.welcomeShowing {
		e.enqueue("update")
		return true
	}
	e.showUpdate()
	return true
}

func (e *Engine) showUpdate() {
	o := e.update
	if o == nil {
		return
	}
	e.cancelDelay()
	e.present(store.Exercise{
		ID: UpdateID, Name: "Update ready",
		Instruction: "Noodle " + o.Version + " is out. Your settings are kept.",
		Spec:        o.Current + " to " + o.Version, Figure: "figures/wave.svg", Steps: o.Notes,
	}, 0, 0, "")
}

// updateExtras are the payload fields the card page needs to draw the update card.
func updateExtras(o *UpdateOffer) map[string]any {
	m := map[string]any{"kind": UpdateID, "primaryLabel": "Update now", "tag": "Update", "byeText": "I'll remind you later.", "howLabel": "What's new"}
	if o != nil && len(o.Notes) == 0 {
		m["howLabel"] = ""
	}
	return m
}

// updateFinished runs when the update card goes away.
func (e *Engine) updateFinished(outcome string) {
	o := e.update
	e.update = nil
	if o == nil {
		return
	}
	if outcome == "done" {
		e.debug("update to %s accepted", o.Version)
		if o.Install != nil {
			time.AfterFunc(UpdateInstallDelay, o.Install)
		}
		return
	}
	e.debug("update to %s not now (%s)", o.Version, outcome)
	if o.Later != nil {
		go o.Later(outcome)
	}
}
