package engine

import (
	"time"

	"noodle/internal/store"
)

// Drink and posture reminders. They reuse the stretch card (a name, a line, a figure and an optional "How to"),
// but have no countdown: the main button just says you've done it. Each one runs on its own interval and
// never blocks, or is blocked by, the stretch cooldown.

// MinCardGap is how long after any card closes before a drink or posture reminder may open.
var MinCardGap = 2 * time.Minute

type nudgeText struct{ name, line, spec string }

var drinkTexts = []nudgeText{
	{"Time for a drink", "Grab some water. Your brain will thank you.", "A few sips"},
	{"Water break", "Top up your glass and take a proper sip.", "A glass of water"},
	{"Stay topped up", "Dry mouth, foggy head? Have a drink.", "A few sips"},
	{"Sip, sip", "Quick one: water, tea or squash, your pick.", "Something to drink"},
}

var postureTexts = []nudgeText{
	{"Posture check", "Sit tall, drop your shoulders, unclench your jaw.", "10 seconds"},
	{"How are you sitting?", "Feet flat, hips back in the chair, ears over shoulders.", "10 seconds"},
	{"Reset your posture", "Let your shoulders fall and lift the top of your head.", "10 seconds"},
}

var posturePoints = []string{
	"Slide your hips right back in the chair and put both feet flat on the floor.",
	"Lift the top of your head toward the ceiling, as if a string were pulling it up. Your ears should sit over your shoulders.",
	"Let your shoulders drop away from your ears, then gently draw them back.",
	"Bring the screen up so the top edge is at eye level, and keep your elbows near 90 degrees.",
}

// nudgeExercise is the card content for one reminder, with the wording rotated by how many have been shown.
func nudgeExercise(kind string, n int) store.Exercise {
	if kind == store.NudgeDrink {
		t := drinkTexts[n%len(drinkTexts)]
		return store.Exercise{ID: store.NudgeDrink, Name: t.name, Instruction: t.line, Spec: t.spec, Figure: "figures/drink.svg"}
	}
	t := postureTexts[n%len(postureTexts)]
	return store.Exercise{ID: store.NudgePosture, Name: t.name, Instruction: t.line, Spec: t.spec, Figure: "figures/posture.svg",
		Steps: posturePoints, Tip: "Small and often beats one big correction. Change position every so often, too."}
}

// nudgeExtras are the payload fields the card page needs to draw a reminder instead of a stretch.
func nudgeExtras(kind string) map[string]any {
	if kind == store.NudgeDrink {
		return map[string]any{"kind": kind, "primaryLabel": "Had a drink", "tag": "Drink"}
	}
	return map[string]any{"kind": kind, "primaryLabel": "Sat up", "tag": "Posture"}
}

// nudgeBlocked is why a reminder can't pop up right now, or "".
func (e *Engine) nudgeBlocked(now time.Time) string {
	c, s := e.Store.Config(), e.Store.State()
	switch {
	case s.PausedUntil != nil && s.PausedUntil.After(now):
		return "paused"
	case c.QuietHours.Contains(now):
		return "quiet hours"
	case c.HoldDuringCalls && e.Env.OnCall != nil && e.Env.OnCall():
		return "on a call"
	case now.Sub(e.lastCard) < MinCardGap:
		return "another card was just up"
	}
	return ""
}

// nudgeTick shows a reminder when one is due. At most one per tick, drink first.
func (e *Engine) nudgeTick(idle float64) {
	c, now := e.Store.Config(), time.Now()
	for _, kind := range []string{store.NudgeDrink, store.NudgePosture} {
		n := c.NudgeFor(kind)
		if !n.Enabled {
			e.nudgeSince[kind] = now // switching it on starts a fresh interval
			continue
		}
		if now.Before(e.nudgeSince[kind].Add(secs(n.EveryMinutes * 60))) {
			continue
		}
		if e.current != nil || e.welcomeShowing || e.delayTimer != nil || idle >= IdleSkipSeconds {
			return
		}
		if reason := e.nudgeBlocked(now); reason != "" {
			e.debug("%s reminder not showing: %s", kind, reason)
			return
		}
		e.showNudge(kind)
		return
	}
}

// showNudge opens a reminder card now. Used by the timer and by "Try it now".
func (e *Engine) showNudge(kind string) {
	if e.current != nil || e.welcomeShowing {
		e.enqueue(kind)
		return
	}
	e.cancelDelay()
	n := e.nudgeCount[kind]
	e.nudgeCount[kind] = n + 1
	e.nudgeSince[kind] = time.Now()
	e.present(nudgeExercise(kind, n), 0, 0, "")
}

// nudgeFinished restarts the interval. Snooze brings it back after the snooze time instead.
func (e *Engine) nudgeFinished(kind, outcome string) {
	c, now := e.Store.Config(), time.Now()
	e.nudgeSince[kind] = now
	if outcome == "snoozed" {
		every := secs(c.NudgeFor(kind).EveryMinutes * 60)
		e.nudgeSince[kind] = now.Add(secs(c.SnoozeMinutes*60) - every)
	}
}

// ShowNudge opens a drink or posture reminder on request.
func (e *Engine) ShowNudge(kind string) { e.HandleEvent("show-" + kind) }
