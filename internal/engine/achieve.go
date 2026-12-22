package engine

import (
	"fmt"
	"time"

	"noodle/internal/achievements"
	"noodle/internal/store"
)

func (e *Engine) stats(ev []store.DoneEvent, now time.Time) achievements.Stats {
	return achievements.Compute(ev, now, len(e.Store.Exercises), e.Store.Config().WorkDay)
}

// seedAchievements credits what the log already earned, once, so someone who has been using Noodle for weeks
// isn't greeted with a pile of badges. Later unlocks are celebrated.
func (e *Engine) seedAchievements() {
	if e.Store.State().AchievementsSeeded {
		return
	}
	got := achievements.Reached(e.stats(e.Store.DoneEvents(), time.Now()))
	now := time.Now().Truncate(time.Second)
	e.Store.UpdateState(func(s *store.State) {
		if s.Achievements == nil {
			s.Achievements = map[string]time.Time{}
		}
		for _, d := range got {
			if _, ok := s.Achievements[d.ID]; !ok {
				s.Achievements[d.ID] = now
			}
		}
		s.AchievementsSeeded = true
	})
}

// newlyEarned lists badges the log earns that haven't been recorded yet. With extra set, it counts one more
// finished item, which is how a card knows ahead of time what finishing it will unlock.
func (e *Engine) newlyEarned(extra *store.DoneEvent) []achievements.Def {
	ev := e.Store.DoneEvents()
	if extra != nil {
		ev = append(ev, *extra)
	}
	have := e.Store.State().Achievements
	var out []achievements.Def
	for _, d := range achievements.Reached(e.stats(ev, time.Now())) {
		if _, ok := have[d.ID]; !ok {
			out = append(out, d)
		}
	}
	return out
}

// unlockText is what a card says for the badges it is about to earn ("" when none).
func unlockText(defs []achievements.Def) string {
	switch len(defs) {
	case 0:
		return ""
	case 1:
		return defs[0].Title
	}
	return fmt.Sprintf("%s and %d more", defs[0].Title, len(defs)-1)
}

// recordAchievements stores whatever the log has now earned. Called after a finished item is logged.
func (e *Engine) recordAchievements() {
	got := e.newlyEarned(nil)
	if len(got) == 0 {
		return
	}
	now := time.Now().Truncate(time.Second)
	e.Store.UpdateState(func(s *store.State) {
		if s.Achievements == nil {
			s.Achievements = map[string]time.Time{}
		}
		for _, d := range got {
			s.Achievements[d.ID] = now
		}
	})
	for _, d := range got {
		e.debug("achievement %s", d.ID)
	}
}
