package store

import (
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"
	"time"
)

func logStore(t *testing.T) *Store {
	t.Helper()
	s, err := New(t.TempDir(), fstest.MapFS{"exercises.json": {Data: []byte(`[{"id":"a","name":"A"}]`)}})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestDoneEventsFollowTheLog(t *testing.T) {
	s := logStore(t)
	p := filepath.Join(s.Dir, "log.jsonl")
	s.Log("a", "done")
	s.Log("a", "snoozed")
	s.Log(NudgeDrink, "done")
	if n := len(s.DoneEvents()); n != 2 || s.DoneToday() != 1 || s.CountToday(NudgeDrink) != 1 {
		t.Fatalf("events %d, today %d, drinks %d", n, s.DoneToday(), s.CountToday(NudgeDrink))
	}
	_ = append(s.DoneEvents(), DoneEvent{time.Now(), "pretend"}) // must not leak into the cache
	s.Log("a", "done")
	if ev := s.DoneEvents(); len(ev) != 3 || ev[2].Exercise != "a" {
		t.Fatalf("%v", ev)
	}
	// a half-written line waits until it's whole
	f, _ := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0o644)
	f.WriteString(`{"ts":"2026-01-02T10:00:00Z","exercise":"a",`)
	if len(s.DoneEvents()) != 3 {
		t.Fatal("counted half a line")
	}
	f.WriteString("\"outcome\":\"done\"}\n")
	f.Close()
	if len(s.DoneEvents()) != 4 || s.DoneToday() != 2 {
		t.Fatal("finished line not picked up")
	}
	// cleared by hand
	os.Remove(p)
	if len(s.DoneEvents()) != 0 || s.DoneToday() != 0 {
		t.Fatal("deleted log still counted")
	}
	s.Log("a", "done")
	if s.DoneToday() != 1 {
		t.Fatal("log didn't start again")
	}
}

func TestUnreadableStateKeepsBadges(t *testing.T) {
	s := logStore(t)
	s.UpdateState(func(st *State) { st.Achievements = map[string]time.Time{"first": time.Now()} })
	os.WriteFile(filepath.Join(s.Dir, "state.json"), []byte("{ broken"), 0o644)
	s.UpdateState(func(st *State) { st.RotationIndex = 3 })
	if st := s.State(); len(st.Achievements) != 1 || st.RotationIndex != 3 {
		t.Fatalf("badges lost: %+v", st)
	}
}
