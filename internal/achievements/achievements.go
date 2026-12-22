// Package achievements turns the stretch log into badges. Everything is worked out from the log, so nothing
// is stored except which badges were already shown (State.Achievements).
package achievements

import (
	"sort"
	"time"

	"noodle/internal/store"
)

// Stats is what the badges are judged on.
type Stats struct {
	Stretches, Drinks, Postures int
	Distinct, TotalExercises    int
	Days, Streak, BestStreak    int
	MaxDay, Areas               int
	EarlyBird, Lunch, NightOwl  bool
	ComeBack                    bool
}

// Def is one badge. It is earned when Value reaches the goal.
type Def struct {
	ID, Title, Desc, Icon string
	Goal                  func(Stats) int
	Value                 func(Stats) int
}

func fixed(n int) func(Stats) int { return func(Stats) int { return n } }
func flag(b func(Stats) bool) func(Stats) int {
	return func(s Stats) int {
		if b(s) {
			return 1
		}
		return 0
	}
}

// Defs is the full list, in the order they are shown.
var Defs = []Def{
	{"first", "First stretch", "Finish your first stretch.", "star", fixed(1), func(s Stats) int { return s.Stretches }},
	{"s10", "Getting loose", "Finish 10 stretches.", "star", fixed(10), func(s Stats) int { return s.Stretches }},
	{"s25", "Warmed up", "Finish 25 stretches.", "star", fixed(25), func(s Stats) int { return s.Stretches }},
	{"s50", "Half a hundred", "Finish 50 stretches.", "trophy", fixed(50), func(s Stats) int { return s.Stretches }},
	{"s100", "Centurion", "Finish 100 stretches.", "trophy", fixed(100), func(s Stats) int { return s.Stretches }},
	{"s250", "Stretch veteran", "Finish 250 stretches.", "trophy", fixed(250), func(s Stats) int { return s.Stretches }},
	{"s500", "Noodle master", "Finish 500 stretches.", "trophy", fixed(500), func(s Stats) int { return s.Stretches }},

	{"streak3", "On a roll", "Stretch 3 days in a row. Days off don't break it.", "flame", fixed(3), func(s Stats) int { return s.BestStreak }},
	{"streak7", "Week warrior", "Stretch 7 days in a row. Days off don't break it.", "flame", fixed(7), func(s Stats) int { return s.BestStreak }},
	{"streak14", "Fortnight flexer", "Stretch 14 days in a row. Days off don't break it.", "flame", fixed(14), func(s Stats) int { return s.BestStreak }},
	{"streak30", "Unbreakable", "Stretch 30 days in a row. Days off don't break it.", "flame", fixed(30), func(s Stats) int { return s.BestStreak }},

	{"day5", "High five", "Finish 5 stretches in one day.", "spark", fixed(5), func(s Stats) int { return s.MaxDay }},
	{"day10", "Stretch marathon", "Finish 10 stretches in one day.", "spark", fixed(10), func(s Stats) int { return s.MaxDay }},

	{"var10", "Trying things", "Try 10 different exercises.", "compass", fixed(10), func(s Stats) int { return s.Distinct }},
	{"var25", "Well rounded", "Try 25 different exercises.", "compass", fixed(25), func(s Stats) int { return s.Distinct }},
	{"varall", "Completionist", "Try every exercise at least once.", "compass",
		func(s Stats) int { return max(s.TotalExercises, 1) }, func(s Stats) int { return s.Distinct }},
	{"areas", "Head to toe", "Stretch every area: neck, shoulders, back, wrists, eyes, hips and legs.", "body",
		fixed(len(areaFocuses)), func(s Stats) int { return s.Areas }},

	{"drink10", "Hydrated", "Mark 10 drinks.", "drop", fixed(10), func(s Stats) int { return s.Drinks }},
	{"drink50", "Water fountain", "Mark 50 drinks.", "drop", fixed(50), func(s Stats) int { return s.Drinks }},
	{"post10", "Sitting tall", "Finish 10 posture checks.", "chair", fixed(10), func(s Stats) int { return s.Postures }},
	{"post50", "Posture pro", "Finish 50 posture checks.", "chair", fixed(50), func(s Stats) int { return s.Postures }},

	{"early", "Early bird", "Finish a stretch before 8 in the morning.", "sun", fixed(1), flag(func(s Stats) bool { return s.EarlyBird })},
	{"lunch", "Lunch break", "Finish a stretch between 12 and 2.", "clock", fixed(1), flag(func(s Stats) bool { return s.Lunch })},
	{"night", "Night owl", "Finish a stretch after 9 in the evening.", "moon", fixed(1), flag(func(s Stats) bool { return s.NightOwl })},
	{"back", "Welcome back", "Stretch again after a week away.", "door", fixed(1), flag(func(s Stats) bool { return s.ComeBack })},
}

var areaFocuses = []store.Focus{store.FocusNeck, store.FocusShoulders, store.FocusBack, store.FocusWrists, store.FocusEyes, store.FocusHips, store.FocusLegs}

// areaOf says which areas each exercise works.
var areaOf = func() map[string][]store.Focus {
	m := map[string][]store.Focus{}
	for _, f := range areaFocuses {
		for id := range f.IDs() {
			m[id] = append(m[id], f)
		}
	}
	return m
}()

func day(t time.Time) time.Time {
	y, m, d := t.Date()
	return time.Date(y, m, d, 12, 0, 0, 0, t.Location())
}

// missed reports whether a working day lies between two days (at noon) with nothing done in between.
func missed(from, to time.Time, workDay func(time.Weekday) bool) bool {
	for d, i := day(from.AddDate(0, 0, 1)), 0; d.Before(to); d, i = day(d.AddDate(0, 0, 1)), i+1 {
		if workDay(d.Weekday()) || i > 7 {
			return true
		}
	}
	return false
}

// Compute works the stats out from finished events (oldest first). totalExercises is how many exercises exist.
// workDay says which weekdays count: a streak runs on over the others.
func Compute(ev []store.DoneEvent, now time.Time, totalExercises int, workDay func(time.Weekday) bool) Stats {
	st := Stats{TotalExercises: totalExercises}
	loc := now.Location()
	distinct, areas := map[string]bool{}, map[store.Focus]bool{}
	perDay := map[time.Time]int{}
	var last time.Time
	for _, e := range ev {
		t := e.T.In(loc)
		switch e.Exercise {
		case store.NudgeDrink:
			st.Drinks++
			continue
		case store.NudgePosture:
			st.Postures++
			continue
		}
		st.Stretches++
		distinct[e.Exercise] = true
		for _, f := range areaOf[e.Exercise] {
			areas[f] = true
		}
		perDay[day(t)]++
		switch h := t.Hour(); {
		case h >= 21 || h < 4: // one in the morning is a late night, not an early start
			st.NightOwl = true
		case h < 8:
			st.EarlyBird = true
		case h >= 12 && h < 14:
			st.Lunch = true
		}
		if !last.IsZero() && t.Sub(last) >= 7*24*time.Hour {
			st.ComeBack = true
		}
		last = t
	}
	st.Distinct, st.Areas, st.Days = len(distinct), len(areas), len(perDay)
	var days []time.Time
	for d, n := range perDay {
		days = append(days, d)
		st.MaxDay = max(st.MaxDay, n)
	}
	sort.Slice(days, func(i, j int) bool { return days[i].Before(days[j]) })
	run := 0
	for i, d := range days {
		if i > 0 && !missed(days[i-1], d, workDay) {
			run++
		} else {
			run = 1
		}
		st.BestStreak = max(st.BestStreak, run)
	}
	if n := len(days); n > 0 && !missed(days[n-1], day(now), workDay) { // today may still be to come
		st.Streak = run
	}
	return st
}

// Reached lists the badges whose goal the stats meet.
func Reached(s Stats) []Def {
	var out []Def
	for _, d := range Defs {
		if d.Value(s) >= d.Goal(s) {
			out = append(out, d)
		}
	}
	return out
}

// Status is one badge as the settings page draws it.
type Status struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Desc     string `json:"desc"`
	Icon     string `json:"icon"`
	Value    int    `json:"value"`
	Goal     int    `json:"goal"`
	Unlocked bool   `json:"unlocked"`
	At       string `json:"at,omitempty"`
}

// Statuses lists every badge with its progress and when it was earned.
func Statuses(s Stats, unlocked map[string]time.Time) []Status {
	out := make([]Status, 0, len(Defs))
	for _, d := range Defs {
		st := Status{ID: d.ID, Title: d.Title, Desc: d.Desc, Icon: d.Icon, Value: min(d.Value(s), d.Goal(s)), Goal: d.Goal(s)}
		if at, ok := unlocked[d.ID]; ok {
			st.Unlocked, st.At = true, at.Format(time.RFC3339)
		}
		out = append(out, st)
	}
	return out
}

// Week is what happened in one week, for the summary card.
type Week struct {
	Stretches, LastWeek, Days, Drinks, Postures int
	Top                                         string // the exercise done most, if any was done more than once
	TopCount                                    int
}

// WeekOf sums up the week now falls in, from Monday.
func WeekOf(ev []store.DoneEvent, now time.Time) Week {
	var w Week
	mon := store.WeekStart(now)
	prev := mon.AddDate(0, 0, -7)
	days, per := map[time.Time]bool{}, map[string]int{}
	for i := len(ev) - 1; i >= 0; i-- { // newest first, so years of history don't matter
		t := ev[i].T.In(now.Location())
		if t.Before(prev) {
			break
		}
		nudge := store.IsNudge(ev[i].Exercise)
		switch {
		case t.Before(mon):
			if !nudge {
				w.LastWeek++
			}
		case ev[i].Exercise == store.NudgeDrink:
			w.Drinks++
		case nudge:
			w.Postures++
		default:
			w.Stretches++
			days[day(t)] = true
			id := ev[i].Exercise
			per[id]++
			if per[id] > 1 && per[id] > w.TopCount {
				w.Top, w.TopCount = id, per[id]
			}
		}
	}
	w.Days = len(days)
	return w
}

// Next is the badge closest to being earned.
func Next(s Stats, unlocked map[string]time.Time) (Def, bool) {
	var best Def
	share := 0.0
	for _, d := range Defs {
		v, g := d.Value(s), d.Goal(s)
		if _, ok := unlocked[d.ID]; ok || v >= g {
			continue
		}
		if f := float64(v) / float64(g); f > share {
			best, share = d, f
		}
	}
	return best, share > 0
}
