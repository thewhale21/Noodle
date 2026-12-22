package achievements

import (
	"testing"
	"time"

	"noodle/internal/store"
)

func at(day, hour int) time.Time { return time.Date(2026, 3, day, hour, 30, 0, 0, time.Local) }

func de(t time.Time, id string) store.DoneEvent { return store.DoneEvent{T: t, Exercise: id} }

func ids(defs []Def) map[string]bool {
	m := map[string]bool{}
	for _, d := range defs {
		m[d.ID] = true
	}
	return m
}

func TestDefsAreUnique(t *testing.T) {
	seen := map[string]bool{}
	for _, d := range Defs {
		if d.ID == "" || d.Title == "" || d.Desc == "" || d.Icon == "" || seen[d.ID] {
			t.Errorf("bad or duplicate def %+v", d)
		}
		seen[d.ID] = true
	}
}

func TestStreakAndTimes(t *testing.T) {
	ev := []store.DoneEvent{de(at(1, 7), "chin-tuck"), de(at(2, 12), "squat"), de(at(3, 22), "wrist"), de(at(3, 22), store.NudgeDrink)}
	s := Compute(ev, at(3, 23), 37)
	if s.Stretches != 3 || s.Drinks != 1 || s.BestStreak != 3 || s.Streak != 3 || s.Days != 3 {
		t.Fatalf("stats %+v", s)
	}
	if !s.EarlyBird || !s.Lunch || !s.NightOwl {
		t.Errorf("time badges %+v", s)
	}
	got := ids(Reached(s))
	for _, id := range []string{"first", "streak3", "early", "lunch", "night"} {
		if !got[id] {
			t.Errorf("%s not reached", id)
		}
	}
	if got["s10"] || got["drink10"] {
		t.Errorf("reached too much: %v", got)
	}
}

func TestStreakBreaksAndComeBack(t *testing.T) {
	ev := []store.DoneEvent{de(at(1, 9), "a"), de(at(2, 9), "a"), de(at(3, 9), "a"), de(at(15, 9), "a")}
	s := Compute(ev, at(15, 10), 37)
	if s.BestStreak != 3 || s.Streak != 1 || !s.ComeBack {
		t.Fatalf("stats %+v", s)
	}
	// a streak that ended days ago isn't current
	s = Compute(ev[:3], at(9, 10), 37)
	if s.Streak != 0 || s.BestStreak != 3 {
		t.Fatalf("stale streak %+v", s)
	}
	// yesterday still counts
	s = Compute(ev[:3], at(4, 8), 37)
	if s.Streak != 3 {
		t.Fatalf("yesterday %+v", s)
	}
}

func TestAreasAndVariety(t *testing.T) {
	var ev []store.DoneEvent
	for i, f := range areaFocuses {
		for id := range f.IDs() {
			ev = append(ev, de(at(1+i, 9), id))
			break
		}
	}
	s := Compute(ev, at(8, 9), 37)
	if s.Areas != len(areaFocuses) || !ids(Reached(s))["areas"] {
		t.Fatalf("areas %+v", s)
	}
}

func TestStatusesProgress(t *testing.T) {
	st := Statuses(Stats{Stretches: 4}, map[string]time.Time{"first": at(1, 9)})
	for _, s := range st {
		if s.ID == "first" && !s.Unlocked {
			t.Error("first should be unlocked")
		}
		if s.ID == "s10" && (s.Value != 4 || s.Goal != 10 || s.Unlocked) {
			t.Errorf("s10 %+v", s)
		}
	}
}

func TestSmallHoursAreLateNotEarly(t *testing.T) {
	s := Compute([]store.DoneEvent{de(at(5, 1), "a")}, at(5, 2), 37)
	if s.EarlyBird || !s.NightOwl {
		t.Fatalf("1am: %+v", s)
	}
}
