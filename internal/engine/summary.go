package engine

import (
	"fmt"
	"time"

	"noodle/internal/achievements"
	"noodle/internal/store"
)

// SummaryID is the card id for the weekly summary. Like the update card it is never logged.
const SummaryID = "summary"

// isNotice reports whether a card only tells you something, so it isn't logged or counted.
func isNotice(id string) bool { return id == UpdateID || id == SummaryID || id == HelloID }

func count(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

// summaryTick shows the weekly summary once, on the last working day of the week. A week with no stretches
// in it is left alone.
func (e *Engine) summaryTick(idle float64) bool {
	c, now := e.Store.Config(), time.Now()
	due := c.SummaryTime(now)
	if !c.WeeklySummary || now.Before(due) || now.YearDay() != due.YearDay() || idle >= IdleSkipSeconds ||
		e.current != nil || e.welcomeShowing || e.delayTimer != nil || e.nudgeBlocked(now) != "" {
		return false
	}
	week := store.WeekStart(now).Format("2006-01-02")
	if e.Store.State().LastSummary == week || achievements.WeekOf(e.Store.DoneEvents(), now).Stretches == 0 {
		return false
	}
	e.Store.UpdateState(func(s *store.State) { s.LastSummary = week })
	e.showSummary()
	return true
}

func (e *Engine) showSummary() {
	if e.current != nil || e.welcomeShowing {
		e.enqueue(SummaryID)
		return
	}
	e.cancelDelay()
	e.present(e.summaryCard(time.Now()), 0, 0, "")
}

func (e *Engine) summaryCard(now time.Time) store.Exercise {
	ev, have := e.Store.DoneEvents(), e.Store.State().Achievements
	w, st := achievements.WeekOf(ev, now), e.stats(ev, now)

	line := "No stretches yet this week. There's still time for one."
	if w.Stretches > 0 {
		line = count(w.Stretches, "stretch", "stretches") + " on " + count(w.Days, "day", "days")
		switch {
		case w.LastWeek > 0 && w.Stretches > w.LastWeek:
			line += fmt.Sprintf(", up from %d last week", w.LastWeek)
		case w.LastWeek > 0 && w.Stretches == w.LastWeek:
			line += ", the same as last week"
		}
		line += "."
	}
	spec := "Keep it up"
	if st.Streak > 1 {
		spec = fmt.Sprintf("%d day streak", st.Streak)
	}

	var steps []string
	if w.Top != "" {
		for _, x := range e.Store.Exercises {
			if x.ID == w.Top {
				steps = append(steps, fmt.Sprintf("Your favourite: %s, %s.", x.Name, count(w.TopCount, "time", "times")))
			}
		}
	}
	if w.Drinks > 0 || w.Postures > 0 {
		t := ""
		if w.Drinks > 0 {
			t = count(w.Drinks, "drink", "drinks")
		}
		if w.Postures > 0 {
			if t != "" {
				t += " and "
			}
			t += count(w.Postures, "posture check", "posture checks")
		}
		steps = append(steps, t+" along the way.")
	}
	earned := 0
	for _, at := range have {
		if !at.Before(store.WeekStart(now)) {
			earned++
		}
	}
	if earned > 0 {
		steps = append(steps, count(earned, "badge", "badges")+" earned this week.")
	}
	if d, ok := achievements.Next(st, have); ok {
		steps = append(steps, fmt.Sprintf("Next badge: %s, %d of %d.", d.Title, d.Value(st), d.Goal(st)))
	}
	return store.Exercise{ID: SummaryID, Name: "Your week", Instruction: line, Spec: spec, Figure: "figures/wave.svg", Steps: steps}
}

func summaryExtras() map[string]any {
	return map[string]any{"kind": SummaryID, "primaryLabel": "Nice one", "tag": "Summary", "howLabel": "Details",
		"stepsHead": "This week", "noSnooze": true, "doneText": "See you next week."}
}
