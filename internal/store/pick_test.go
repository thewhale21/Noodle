package store

import (
	"testing"
	"time"

	"noodle/internal/assets"
)

func real(t *testing.T) *Store {
	t.Helper()
	s, err := New(t.TempDir(), assets.Resources())
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestPickMixesAreasAndUsesEverything(t *testing.T) {
	list := real(t).Exercises
	var recent []string
	seen := map[string]int{}
	for i := 0; i < 2*len(list); i++ {
		id := list[Pick(list, recent)].ID
		if n := len(recent); n > 0 && AreaOf(recent[n-1]) == AreaOf(id) {
			t.Errorf("%s straight after %s", id, recent[n-1])
		}
		recent = append(recent, id)
		seen[id]++
	}
	first := map[Focus]bool{}
	for _, id := range recent[:len(Areas)] {
		first[AreaOf(id)] = true
	}
	if len(first) != len(Areas) {
		t.Errorf("the first %d covered only %d areas: %v", len(Areas), len(first), recent[:len(Areas)])
	}
	for _, e := range list {
		if AreaOf(e.ID) == "" {
			t.Errorf("%s has no area", e.ID)
		}
		if seen[e.ID] == 0 {
			t.Errorf("%s never came up in two rounds", e.ID)
		}
	}
}

func TestPickInOneAreaGoesRound(t *testing.T) {
	var list []Exercise
	for id := range FocusWrists.IDs() {
		list = append(list, Exercise{ID: id})
	}
	var recent []string
	seen := map[string]bool{}
	for range list {
		id := list[Pick(list, recent)].ID
		if seen[id] {
			t.Fatalf("%s twice in one round", id)
		}
		seen[id] = true
		recent = append(recent, id)
	}
	if one := list[:1]; Pick(one, []string{one[0].ID}) != 0 {
		t.Fatal("a single exercise")
	}
}

func TestSkipAndBringBack(t *testing.T) {
	s := real(t)
	s.Skip("squat")
	s.ApplyFocus(FocusLegs)
	if n := len(s.EnabledExercises(s.Config())); n != 5 {
		t.Fatalf("%d on", n)
	}
	c, err := s.Patch([]byte(`{"enabledExercises":["squat","quad"]}`))
	if err != nil || len(c.SkipExercises) != 0 || len(s.EnabledExercises(c)) != 2 {
		t.Fatalf("%+v %v", c.SkipExercises, err)
	}
	for id := range FocusEyes.IDs() {
		s.Skip(id)
	}
	s.ApplyFocus(FocusEyes) // picked on purpose, so it wins
	if n := len(s.EnabledExercises(s.Config())); n != 6 {
		t.Fatalf("%d eyes", n)
	}
}

func TestHolidayDaysAreOff(t *testing.T) {
	s := logStore(t)
	at := func(d int) time.Time { return time.Date(2026, 12, d, 11, 0, 0, 0, time.Local) } // the 21st is a Monday
	s.StartHoliday(at(22), time.Date(2026, 12, 29, 0, 0, 0, 0, time.Local))
	work := s.WorkDays()
	if !work(at(21)) || work(at(22)) || work(at(28)) || !work(at(29)) {
		t.Fatal("wrong days")
	}
	s.Resume(at(24)) // home early
	work = s.WorkDays()
	if work(at(23)) || !work(at(24)) || s.State().PausedUntil != nil {
		t.Fatalf("%+v", s.State())
	}
}

func TestPickDoesntOverworkASmallArea(t *testing.T) {
	list := []Exercise{{ID: "squat"}}
	for id := range FocusWrists.IDs() {
		list = append(list, Exercise{ID: id})
	}
	var recent []string
	n := 0
	for i := 0; i < 28; i++ {
		id := list[Pick(list, recent)].ID
		if id == "squat" {
			n++
		}
		recent = append(recent, id)
	}
	if n < 3 || n > 8 {
		t.Fatalf("the one leg exercise came up %d times in 28", n)
	}
	t.Logf("%d of 28", n)
}
