package engine

import (
	"time"

	"noodle/internal/store"
)

// The timers carry on over a restart (an update, a reboot, quitting and opening it again), as long as Noodle
// was only gone for a moment. Longer than IdleBreakSeconds and it counts as a break, like being away does.

func (e *Engine) saveTimers(now time.Time) {
	e.lastSave = now
	e.Store.SaveTimers(store.Timers{Seen: now, Stretch: e.timerSince,
		Drink: e.nudgeSince[store.NudgeDrink], Posture: e.nudgeSince[store.NudgePosture]})
}

func (e *Engine) restoreTimers(now time.Time) {
	t, ok := e.Store.LoadTimers()
	gone := now.Sub(t.Seen)
	if !ok || gone < 0 || gone >= secs(IdleBreakSeconds) {
		return
	}
	// A snoozed reminder's start can lie a little ahead, but anything further off is a clock that was changed.
	sane := func(at, fallback time.Time) time.Time {
		if at.IsZero() || at.Sub(now) > 24*time.Hour {
			return fallback
		}
		return at
	}
	e.timerSince = sane(t.Stretch, now)
	// Not the very second it starts: leave a minute for signing in, or for the update to finish.
	if soonest := now.Add(time.Minute - secs(e.Store.Config().CooldownMinutes*60)); e.timerSince.Before(soonest) {
		e.timerSince = soonest
	}
	e.nudgeSince[store.NudgeDrink] = sane(t.Drink, now)
	e.nudgeSince[store.NudgePosture] = sane(t.Posture, now)
	e.debug("back after %s, timers carry on", gone.Round(time.Second))
}
