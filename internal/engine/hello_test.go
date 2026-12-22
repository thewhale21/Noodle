package engine

import (
	"strings"
	"testing"
	"time"

	"noodle/internal/store"
)

func TestHelloWhenItStarts(t *testing.T) {
	timer := func(c *store.Config) { c.Mode, c.CooldownMinutes, c.CardSeconds = "timer", 20, 0 }
	e, fc, st := setup(t, timer)
	e.Hello()
	p := fc.lastShow()
	if p["id"] != HelloID || p["name"] != "Noodle is running" || p["area"] != "" || p["doneToday"] != 0 ||
		p["spec"] != "Next stretch about "+e.TimerDue().Format("15:04") {
		t.Fatalf("%v", p)
	}
	if e.dismissDeadline.IsZero() {
		t.Fatal("it should close by itself, whatever the other cards do")
	}
	due := e.TimerDue()
	e.HandleAction("done")
	if !e.TimerDue().Equal(due) || len(st.DoneEvents()) != 0 {
		t.Fatal("saying hello isn't a stretch")
	}

	dayOff := 2
	if time.Now().Weekday() == time.Tuesday {
		dayOff = 4
	}
	for name, cfg := range map[string]func(*store.Config){
		"off": func(c *store.Config) { c.SayHello = false },
		"outside hours": func(c *store.Config) {
			c.WorkHours = store.WorkHours{Enabled: true, Days: []int{dayOff}, Start: "09:00", End: "17:00"}
		},
	} {
		e, fc, _ := setup(t, func(c *store.Config) { timer(c); cfg(c) })
		if e.Hello(); fc.nShows() != 0 {
			t.Errorf("%s: said hello", name)
		}
	}
	e, fc, _ = setup(t, nil) // Claude Code mode has no next time to give
	if e.Hello(); !strings.Contains(fc.lastShow()["instruction"].(string), "Claude") {
		t.Fatal(fc.lastShow())
	}
}

func TestHelloWhenYouAreBack(t *testing.T) {
	locked := false
	fresh := func() (*Engine, *fakeCard) {
		e, fc, _ := setup(t, func(c *store.Config) { c.Mode, c.CooldownMinutes = "timer", 20 })
		e.Env.Locked = func() bool { return locked }
		return e, fc
	}
	e, fc := fresh()
	locked = true
	e.TimerTick()
	locked = false
	if e.TimerTick(); fc.nShows() != 0 {
		t.Fatal("a quick lock doesn't need a hello")
	}
	locked = true
	e.TimerTick()
	e.lockedAt = e.lockedAt.Add(-6 * time.Minute)
	if e.TimerTick(); fc.nShows() != 0 {
		t.Fatal("said hello to a locked screen")
	}
	locked = false
	e.TimerTick()
	if fc.nShows() != 1 || fc.lastShow()["name"] != "Welcome back" {
		t.Fatal("no hello after a long lock")
	}
	e.HandleAction("done")
	if e.TimerTick(); fc.nShows() != 1 {
		t.Fatal("said it twice")
	}

	// Asleep, and still locked at first when it wakes.
	e, fc = fresh()
	locked = true
	e.lastTick = time.Now().Round(0).Add(-time.Hour)
	if e.TimerTick(); fc.nShows() != 0 {
		t.Fatal("said hello to a locked screen")
	}
	locked = false
	if e.TimerTick(); fc.nShows() != 1 {
		t.Fatal("no hello after sleep")
	}
	if d := time.Until(e.TimerDue()); d < 19*time.Minute {
		t.Fatalf("next stretch in %v", d)
	}
}
