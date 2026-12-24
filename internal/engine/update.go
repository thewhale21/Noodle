package engine

import (
	"fmt"
	"time"

	"noodle/internal/store"
)

// UpdateID is the card id for "a new version is out". It reuses the stretch card like the drink and posture
// reminders do, but is never logged and never counts as a stretch.
const UpdateID = "update"

// UpdateOffer is a new version to ask about. Install runs when the user taps Update now; Later runs on its
// own goroutine when the card goes away without that, with the outcome ("snoozed", "ignored", "closed").
type UpdateOffer struct {
	Version string
	Current string
	Notes   []string     // a few lines of what's new, shown under "What's new"
	Install func() error // downloads and starts the installer; returns once that has worked or failed
	Later   func(outcome string)
}

// ShowUpdate asks whether to update. It returns false when it can't ask right now (paused, quiet hours, on a
// call) so the caller can try again later; true means the offer was taken, shown now or queued behind a card.
func (e *Engine) ShowUpdate(o UpdateOffer) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if reason := e.holding(time.Now()); reason != "" {
		e.debug("update card not showing: %s", reason)
		return false
	}
	e.update = &o
	if e.current != nil || e.welcomeShowing {
		e.enqueue(UpdateID)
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
	if e.updating { // closed by hand on the way, or it failed
		e.updating = false
		return
	}
	e.debug("update to %s not now (%s)", o.Version, outcome)
	if o.Later != nil {
		go o.Later(outcome)
	}
}

// startUpdate: Update now was pressed. The card stays up, showing the download, until the installer restarts Noodle.
func (e *Engine) startUpdate() {
	o := e.update
	if o == nil || o.Install == nil {
		e.finish("done")
		return
	}
	e.debug("update to %s accepted", o.Version)
	e.cancelDismiss()
	e.updating, e.started = true, true
	go func() {
		if err := o.Install(); err != nil {
			e.mu.Lock()
			defer e.mu.Unlock()
			if e.updating {
				e.finish("closed")
			}
		}
	}()
}

// UpdateProgress shows how the download is getting on, if the update card is up for it.
func (e *Engine) UpdateProgress(part float64, installing bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.updating {
		return
	}
	text := fmt.Sprintf("Downloading, %d%%", int(part*100))
	if installing {
		part, text = 1, "Installing. Back in a moment."
	}
	e.Card.SetProgress(part, text)
}
