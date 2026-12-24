package engine

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"noodle/internal/store"
)

type fakeCard struct {
	mu        sync.Mutex
	shows     []map[string]any
	functions []string
	hides     []string
	subtitles []string
	progress  []string
}

func (f *fakeCard) Show(p map[string]any, pos string, inset float64, fn string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.shows = append(f.shows, p)
	f.functions = append(f.functions, fn)
}
func (f *fakeCard) SetSubtitle(s string) {
	f.mu.Lock()
	f.subtitles = append(f.subtitles, s)
	f.mu.Unlock()
}
func (f *fakeCard) SetProgress(part float64, s string) {
	f.mu.Lock()
	f.progress = append(f.progress, s)
	f.mu.Unlock()
}
func (f *fakeCard) Hide(r string) { f.mu.Lock(); f.hides = append(f.hides, r); f.mu.Unlock() }
func (f *fakeCard) nShows() int   { f.mu.Lock(); defer f.mu.Unlock(); return len(f.shows) }
func (f *fakeCard) lastShow() map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.shows) == 0 {
		return map[string]any{}
	}
	return f.shows[len(f.shows)-1]
}
func (f *fakeCard) lastHide() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.hides) == 0 {
		return ""
	}
	return f.hides[len(f.hides)-1]
}

const exJSON = `[
 {"id":"a","name":"Alpha","instruction":"i","spec":"s","durationSeconds":30,"figure":"figures/a.svg","steps":["one"],"tip":"t"},
 {"id":"b","name":"Beta","instruction":"i","spec":"s","durationSeconds":20,"figure":"figures/b.svg"},
 {"id":"c","name":"Gamma","instruction":"i","spec":"s","durationSeconds":10,"figure":"figures/c.svg"}]`

func setup(t *testing.T, cfg func(*store.Config)) (*Engine, *fakeCard, *store.Store) {
	t.Helper()
	res := fstest.MapFS{
		"exercises.json":      {Data: []byte(exJSON)},
		"figures/a.svg":       {Data: []byte("<svg id=a/>")},
		"figures/wave.svg":    {Data: []byte("<svg id=wave/>")},
		"figures/peek.svg":    {Data: []byte("<svg id=peek/>")},
		"figures/penne/a.svg": {Data: []byte("<svg id=penneA/>")},
	}
	st, err := store.New(filepath.Join(t.TempDir(), "home"), res)
	if err != nil {
		t.Fatal(err)
	}
	st.Update(func(c *store.Config) {
		c.Mode = "claude" // these tests cover the Claude Code path; timer mode sets its own
		c.DelaySeconds = 0.05
		c.CooldownMinutes = 20
		if cfg != nil {
			cfg(c)
		}
	})
	fc := &fakeCard{}
	e := New(st, fc, Env{})
	return e, fc, st
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestPromptShowsAfterDelayThenCooldownBlocks(t *testing.T) {
	e, fc, st := setup(t, nil)
	e.HandleEvent("prompt")
	if fc.nShows() != 0 {
		t.Fatal("card shown before the delay")
	}
	waitFor(t, "card", func() bool { return fc.nShows() == 1 })
	p := fc.shows[0]
	if p["id"] != "a" || p["subtitle"] != WorkingSubtitle || p["index"] != 1 || p["total"] != 3 {
		t.Fatalf("payload wrong: %v", p)
	}
	if p["figureSVG"] != "<svg id=a/>" || p["waveSVG"] != "<svg id=wave/>" {
		t.Fatalf("figures missing: %v", p)
	}
	if st.State().NextAllowed == nil {
		t.Fatal("cooldown not set")
	}
	e.HandleAction("done")
	if fc.lastHide() != "done" || st.DoneToday() != 1 {
		t.Fatalf("done not recorded: hide=%q done=%d", fc.lastHide(), st.DoneToday())
	}
	e.HandleEvent("prompt") // inside the cooldown
	time.Sleep(150 * time.Millisecond)
	if fc.nShows() != 1 {
		t.Fatal("cooldown ignored")
	}
}

func TestRotationAdvances(t *testing.T) {
	e, fc, st := setup(t, nil)
	var ids []string
	for i := 0; i < 4; i++ {
		e.HandleEvent("show")
		ids = append(ids, fc.shows[len(fc.shows)-1]["id"].(string))
		e.HandleAction("done")
	}
	if got := ids; got[0] != "a" || got[1] != "b" || got[2] != "c" || got[3] != "a" {
		t.Fatalf("rotation %v", got)
	}
	_ = st
}

func TestStopBeforeDelayCancels(t *testing.T) {
	e, fc, _ := setup(t, func(c *store.Config) { c.DelaySeconds = 0.2 })
	e.HandleEvent("prompt")
	e.HandleEvent("stop")
	time.Sleep(400 * time.Millisecond)
	if fc.nShows() != 0 {
		t.Fatal("card appeared after Claude finished")
	}
}

func TestStopWhileCardUpChangesSubtitleOnce(t *testing.T) {
	e, fc, _ := setup(t, nil)
	e.HandleEvent("show")
	e.HandleEvent("stop")
	e.HandleEvent("stop")
	if len(fc.subtitles) != 1 || fc.subtitles[0] != StoppedSubtitle {
		t.Fatalf("subtitles %v", fc.subtitles)
	}
}

func TestSnoozeComesBackAfterTheSnoozeTime(t *testing.T) {
	e, fc, st := setup(t, func(c *store.Config) { c.Mode, c.SnoozeMinutes, c.CooldownMinutes = "timer", 10, 25 })
	e.HandleEvent("show")
	e.HandleAction("snooze")
	for what, at := range map[string]time.Time{"next allowed": *st.State().NextAllowed, "timer": e.TimerDue()} {
		if d := time.Until(at); d < 9*time.Minute+50*time.Second || d > 10*time.Minute+time.Second {
			t.Errorf("%s in %v, want 10 min", what, d)
		}
	}
	if fc.lastHide() != "snoozed" {
		t.Fatal(fc.lastHide())
	}
}

func TestAutoDismissAndHoverHold(t *testing.T) {
	quick := func(c *store.Config) { c.CardSeconds = 0.15 }
	e, fc, _ := setup(t, quick)
	e.HandleEvent("show")
	e.HandleAction("hover:on")
	time.Sleep(350 * time.Millisecond)
	if fc.lastHide() != "" {
		t.Fatal("dismissed while the pointer was on the card")
	}
	e.HandleAction("hover:off") // gets at least 6 seconds of grace
	time.Sleep(150 * time.Millisecond)
	if fc.lastHide() != "" {
		t.Fatal("no grace after the pointer left")
	}
	// Without hover, an untouched card bows out as "ignored".
	e2, fc2, _ := setup(t, quick)
	e2.HandleEvent("show")
	waitFor(t, "auto dismiss", func() bool { return fc2.lastHide() == "ignored" })
}

func TestStartedSetFinishesItself(t *testing.T) {
	old, oldG := SetGraceSeconds, SetGraceSeconds
	SetGraceSeconds = 0
	defer func() { SetGraceSeconds = old; _ = oldG }()
	e, fc, st := setup(t, nil)
	st.Update(func(c *store.Config) { c.EnabledExercises = []string{"c"} }) // 10 s set
	e.HandleEvent("show")
	e.HandleAction("start")
	e.mu.Lock()
	rem := time.Until(e.dismissDeadline)
	outcome := e.dismissOutcome
	e.mu.Unlock()
	if outcome != "done" || rem < 9*time.Second || rem > 11*time.Second {
		t.Fatalf("backstop wrong: %s in %v", outcome, rem)
	}
	_ = fc
}

func TestBlockedReasons(t *testing.T) {
	onCall := false
	e, fc, st := setup(t, nil)
	e.Env.OnCall = func() bool { return onCall }

	onCall = true
	if r := e.BlockedReason(time.Now()); r != "on a call" {
		t.Fatalf("got %q", r)
	}
	st.Update(func(c *store.Config) { c.HoldDuringCalls = false })
	if r := e.BlockedReason(time.Now()); r != "" {
		t.Fatalf("calls not ignored when disabled: %q", r)
	}

	until := time.Now().Add(time.Hour)
	e.Pause(&until)
	if r := e.BlockedReason(time.Now()); r != "paused" {
		t.Fatalf("got %q", r)
	}
	e.Pause(nil)

	now := time.Date(2026, 12, 21, 23, 30, 0, 0, time.Local)
	st.Update(func(c *store.Config) { c.QuietHours.Enabled = true }) // 22:00 to 07:00
	if r := e.BlockedReason(now); r != "quiet hours" {
		t.Fatalf("got %q", r)
	}
	if r := e.BlockedReason(now.Add(-8 * time.Hour)); r != "" { // 15:30
		t.Fatalf("afternoon blocked: %q", r)
	}

	st.Update(func(c *store.Config) { c.QuietHours.Enabled = false; c.EnabledExercises = []string{} })
	if r := e.BlockedReason(time.Now()); r != "no exercises enabled" {
		t.Fatalf("got %q", r)
	}
	_ = fc
}

func TestPausedPromptDoesNotShow(t *testing.T) {
	e, fc, _ := setup(t, nil)
	until := time.Now().Add(time.Hour)
	e.Pause(&until)
	e.HandleEvent("prompt")
	time.Sleep(200 * time.Millisecond)
	if fc.nShows() != 0 {
		t.Fatal("showed while paused")
	}
}

func TestTimerMode(t *testing.T) {
	idle := 0.0
	e, fc, st := setup(t, func(c *store.Config) { c.Mode = "timer"; c.CooldownMinutes = 0.001; c.IdleBreak = true }) // 60 ms
	e.Env.IdleSeconds = func() float64 { return idle }

	e.HandleEvent("prompt") // the hooks are ignored in timer mode
	time.Sleep(120 * time.Millisecond)
	if fc.nShows() != 0 {
		t.Fatal("hook prompt acted in timer mode")
	}

	e.TimerTick()
	if fc.nShows() != 1 || fc.shows[0]["subtitle"] != TimerSubtitle {
		t.Fatalf("timer card missing: %d", fc.nShows())
	}
	e.HandleAction("done")

	// Away from the keyboard past the break threshold restarts the interval instead of showing.
	st.UpdateState(func(s *store.State) { s.NextAllowed = nil })
	idle = IdleBreakSeconds + 1
	time.Sleep(80 * time.Millisecond)
	e.TimerTick()
	if fc.nShows() != 1 {
		t.Fatal("showed while away")
	}
	idle = 0
	e.TimerTick() // interval just restarted, so not due yet
	if fc.nShows() != 1 {
		t.Fatal("showed straight after a break")
	}
	time.Sleep(80 * time.Millisecond)
	idle = IdleSkipSeconds + 1 // at the desk but not touching it: holds the card
	e.TimerTick()
	if fc.nShows() != 1 {
		t.Fatal("showed while idle")
	}
	idle = 1
	e.TimerTick()
	if fc.nShows() != 2 {
		t.Fatal("timer card didn't come back")
	}
}

func TestWelcomeFlow(t *testing.T) {
	e, fc, st := setup(t, func(c *store.Config) { c.Character = "penne" })
	e.ShowWelcome()
	if fc.functions[0] != "showWelcome" || fc.shows[0]["fullName"] != "Patty the Penne" {
		t.Fatalf("welcome payload: %v %v", fc.functions, fc.shows[0])
	}
	if st.State().Onboarded == nil || !*st.State().Onboarded {
		t.Fatal("onboarded not recorded")
	}
	e.HandleAction("focus:hips")
	if st.Config().Focus != "hips" {
		t.Fatal("focus not applied")
	}
	e.HandleAction("welcome-try") // the intro turns into a stretch
	if fc.functions[len(fc.functions)-1] != "showCard" {
		t.Fatal("no stretch after Try")
	}
	if got := fc.shows[1]["figureSVG"]; got != "<svg id=penneA/>" {
		t.Fatalf("character variant not used: %v", got)
	}
	e.HandleAction("done")
	e.ShowWelcome()
	e.HandleAction("welcome-close")
	if fc.lastHide() != "closed" {
		t.Fatal("welcome didn't close")
	}
}

func TestWindowClosedByHand(t *testing.T) {
	e, fc, st := setup(t, nil)
	e.HandleEvent("show")
	e.HandleAction("window-closed")
	if fc.lastHide() != "closed" {
		t.Fatalf("hide %q", fc.lastHide())
	}
	e.HandleEvent("show") // and a new one can come up afterwards
	if fc.nShows() != 2 {
		t.Fatal("can't show again after closing by hand")
	}
	_ = st
}

func TestConfigFileEditsApplyAndBrokenFileKeepsLastGood(t *testing.T) {
	e, _, st := setup(t, func(c *store.Config) { c.Position = "bottom-left" })
	if st.Config().Position != "bottom-left" {
		t.Fatal("setup")
	}
	os.WriteFile(st.ConfigPath(), []byte(`{"snoozeMinutes": 3}`), 0o644) // partial file: the rest default
	c := st.Config()
	if c.SnoozeMinutes != 3 || c.Position != "top-right" || c.DelaySeconds != 15 || !c.HoldDuringCalls {
		t.Fatalf("defaults not applied: %+v", c)
	}
	os.WriteFile(st.ConfigPath(), []byte(`{broken`), 0o644)
	if got := st.Config().SnoozeMinutes; got != 3 {
		t.Fatalf("lost last good config: %v", got)
	}
	_ = e
}

func TestDoneTodayCountsOnlyToday(t *testing.T) {
	_, _, st := setup(t, nil)
	yesterday := time.Now().Add(-26 * time.Hour).Format(time.RFC3339)
	f, _ := os.OpenFile(filepath.Join(st.Dir, "log.jsonl"), os.O_CREATE|os.O_WRONLY, 0o644)
	f.WriteString(`{"ts":"` + yesterday + `","exercise":"a","outcome":"done"}` + "\n")
	f.Close()
	st.Log("a", "done")
	st.Log("b", "ignored")
	st.Log("c", "done")
	if n := st.DoneToday(); n != 2 {
		t.Fatalf("DoneToday = %d", n)
	}
}

func TestNudgeShowsWhenDueAndRestartsOnDone(t *testing.T) {
	e, fc, st := setup(t, func(c *store.Config) {
		c.Mode = "claude"
		c.Drink = store.Nudge{Enabled: true, EveryMinutes: 30}
	})
	MinCardGap = 0
	e.mu.Lock()
	e.nudgeSince[store.NudgeDrink] = time.Now().Add(-31 * time.Minute)
	e.mu.Unlock()
	e.TimerTick()
	if fc.nShows() != 1 {
		t.Fatalf("shows = %d", fc.nShows())
	}
	p := fc.shows[0]
	if p["kind"] != "drink" || p["announce"] != false || p["primaryLabel"] == "" {
		t.Fatalf("payload %v", p)
	}
	if p["doneToday"] != 0 {
		t.Fatalf("doneToday %v", p["doneToday"])
	}
	e.HandleAction("done")
	if fc.lastHide() != "done" {
		t.Fatal("not hidden")
	}
	if st.CountToday("drink") != 1 {
		t.Fatal("drink not counted")
	}
	e.TimerTick()
	if fc.nShows() != 1 {
		t.Fatal("came straight back")
	}
	if st.DoneToday() != 0 {
		t.Fatal("a drink counted as a stretch")
	}
}

func TestNudgeOffOrNotDueStaysQuiet(t *testing.T) {
	e, fc, _ := setup(t, func(c *store.Config) { c.Posture = store.Nudge{Enabled: false, EveryMinutes: 1} })
	MinCardGap = 0
	e.mu.Lock()
	e.nudgeSince[store.NudgePosture] = time.Now().Add(-time.Hour)
	e.mu.Unlock()
	e.TimerTick()
	if fc.nShows() != 0 {
		t.Fatal("shown while off")
	}
}

func TestNudgeSnoozeBringsItBackAfterSnoozeTime(t *testing.T) {
	e, fc, _ := setup(t, func(c *store.Config) {
		c.Posture = store.Nudge{Enabled: true, EveryMinutes: 30}
		c.SnoozeMinutes = 10
	})
	MinCardGap = 0
	e.HandleEvent("show-posture")
	if fc.nShows() != 1 {
		t.Fatal("not shown on request")
	}
	e.HandleAction("snooze")
	e.mu.Lock()
	due := e.nudgeSince[store.NudgePosture].Add(30 * time.Minute)
	e.mu.Unlock()
	if d := time.Until(due); d < 9*time.Minute || d > 11*time.Minute {
		t.Fatalf("back in %v, want about 10m", d)
	}
}

func TestNudgeWaitsForQuietHoursPauseAndOtherCards(t *testing.T) {
	e, fc, _ := setup(t, func(c *store.Config) { c.Drink = store.Nudge{Enabled: true, EveryMinutes: 1} })
	MinCardGap = time.Hour
	e.mu.Lock()
	e.nudgeSince[store.NudgeDrink] = time.Now().Add(-time.Hour)
	e.lastCard = time.Now()
	e.mu.Unlock()
	e.TimerTick()
	if fc.nShows() != 0 {
		t.Fatal("stacked on a card that just closed")
	}
	MinCardGap = 0
	until := time.Now().Add(time.Hour)
	e.Pause(&until)
	e.TimerTick()
	if fc.nShows() != 0 {
		t.Fatal("shown while paused")
	}
}

func TestCardsAskedForWhileOneIsUpQueueBehindIt(t *testing.T) {
	e, fc, _ := setup(t, func(c *store.Config) { c.Mode = "claude" })
	MinCardGap, QueueGap = 0, 20*time.Millisecond
	e.HandleEvent("show-posture")
	e.HandleEvent("show-drink")
	e.HandleEvent("show-drink") // asking twice doesn't queue twice
	e.HandleEvent("show")
	if fc.nShows() != 1 || fc.shows[0]["kind"] != "posture" {
		t.Fatalf("shows %d, want just the posture card", fc.nShows())
	}
	e.HandleAction("done")
	waitFor(t, "the drink card", func() bool { return fc.nShows() == 2 })
	if fc.shows[1]["kind"] != "drink" {
		t.Fatalf("second card %v", fc.shows[1]["kind"])
	}
	e.HandleAction("done")
	waitFor(t, "the stretch card", func() bool { return fc.nShows() == 3 })
	if _, isNudge := fc.shows[2]["kind"]; isNudge {
		t.Fatal("third card should be a stretch")
	}
	e.HandleAction("done")
	time.Sleep(100 * time.Millisecond)
	if fc.nShows() != 3 {
		t.Fatalf("queue should be empty, got %d shows", fc.nShows())
	}
}

func TestUpdateCardInstallsOnUpdateNow(t *testing.T) {
	e, fc, st := setup(t, nil)
	installed := make(chan bool, 1)
	if !e.ShowUpdate(UpdateOffer{Version: "9.9.9", Current: "1.0.0", Notes: []string{"Shiny"}, Install: func() error { installed <- true; return nil }}) {
		t.Fatal("update card refused")
	}
	if fc.nShows() != 1 {
		t.Fatalf("shows %d", fc.nShows())
	}
	p := fc.shows[0]
	if p["kind"] != "update" || p["primaryLabel"] != "Update now" || p["name"] != "Update ready" || p["figureSVG"] != "<svg id=wave/>" {
		t.Fatalf("payload %v", p)
	}
	e.HandleAction("done")
	select {
	case <-installed:
	case <-time.After(time.Second):
		t.Fatal("Update now didn't install")
	}
	if st.DoneToday() != 0 {
		t.Fatal("the update card counted as a stretch")
	}
}

func TestUpdateCardSnoozeAndIgnoreCallLater(t *testing.T) {
	for _, tc := range []struct{ action, want string }{{"snooze", "snoozed"}, {"window-closed", "closed"}} {
		e, _, st := setup(t, nil)
		got := make(chan string, 1)
		installed := false
		e.ShowUpdate(UpdateOffer{Version: "9.9.9", Current: "1.0.0", Install: func() error { installed = true; return nil }, Later: func(o string) { got <- o }})
		e.HandleAction(tc.action)
		select {
		case o := <-got:
			if o != tc.want {
				t.Fatalf("%s: outcome %q, want %q", tc.action, o, tc.want)
			}
		case <-time.After(time.Second):
			t.Fatalf("%s: Later not called", tc.action)
		}
		if installed || st.State().NextAllowed != nil {
			t.Fatalf("%s: installed=%v, or it pushed the stretch cooldown", tc.action, installed)
		}
	}
}

func TestUpdateCardQueuesBehindACardAndWaitsOutPause(t *testing.T) {
	e, fc, _ := setup(t, nil)
	QueueGap = 20 * time.Millisecond
	e.HandleEvent("show")
	if !e.ShowUpdate(UpdateOffer{Version: "9.9.9", Current: "1.0.0"}) || fc.nShows() != 1 {
		t.Fatalf("should queue behind the stretch, shows=%d", fc.nShows())
	}
	e.HandleAction("done")
	waitFor(t, "the update card", func() bool { return fc.nShows() == 2 })
	if fc.shows[1]["kind"] != "update" {
		t.Fatalf("second card %v", fc.shows[1]["kind"])
	}
	e.HandleAction("snooze")
	until := time.Now().Add(time.Hour)
	e.Pause(&until)
	if e.ShowUpdate(UpdateOffer{Version: "9.9.9", Current: "1.0.0"}) {
		t.Fatal("shown while paused")
	}
}

func TestAchievementUnlockedOnDone(t *testing.T) {
	e, fc, st := setup(t, nil)
	e.HandleEvent("show")
	if fc.nShows() != 1 {
		t.Fatal("no card")
	}
	if got, _ := fc.shows[0]["unlock"].(string); !strings.HasPrefix(got, "First stretch") {
		t.Fatalf("card should announce the unlock, got %q", got)
	}
	e.HandleAction("done")
	if _, ok := st.State().Achievements["first"]; !ok {
		t.Fatal("first stretch not recorded")
	}
	// the next card has nothing new to announce
	waitFor(t, "queue", func() bool { return true })
	e.HandleEvent("show")
	if fc.nShows() < 2 {
		t.Fatal("no second card")
	}
	if got, _ := fc.shows[1]["unlock"].(string); got != "" {
		t.Fatalf("second card announced %q", got)
	}
}

func TestExistingHistoryIsCreditedQuietly(t *testing.T) {
	e, _, st := setup(t, nil)
	for i := 0; i < 12; i++ {
		st.Log("a", "done")
	}
	st.UpdateState(func(s *store.State) { s.AchievementsSeeded = false; s.Achievements = nil })
	e.seedAchievements()
	got := st.State().Achievements
	if _, ok := got["s10"]; !ok || !st.State().AchievementsSeeded {
		t.Fatalf("history not credited: %v", got)
	}
	e.HandleEvent("show")
	if u, _ := e.Card.(*fakeCard).shows[0]["unlock"].(string); u != "" {
		t.Fatalf("old badge announced again: %q", u)
	}
}

func TestSwapShowsAnotherStretch(t *testing.T) {
	e, fc, st := setup(t, nil)
	e.HandleEvent("show")
	e.HandleAction("hover:on")
	e.HandleAction("swap")
	if fc.nShows() != 2 || fc.shows[1]["id"] == fc.shows[0]["id"] || fc.lastHide() != "" {
		t.Fatalf("shows %d, hide %q", fc.nShows(), fc.lastHide())
	}
	if st.DoneToday() != 0 {
		t.Fatal("a swap counted as a stretch")
	}
	e.HandleAction("start")
	e.HandleAction("swap") // too late once it's running
	if fc.nShows() != 2 {
		t.Fatal("swapped a running set")
	}
	e.HandleAction("done")
	if st.DoneToday() != 1 {
		t.Fatal("the swapped-in stretch didn't count")
	}
}

func TestNoSwapWithOneExercise(t *testing.T) {
	e, fc, _ := setup(t, func(c *store.Config) { c.EnabledExercises = []string{"a"} })
	e.HandleEvent("show")
	e.HandleAction("swap")
	if fc.nShows() != 1 || fc.shows[0]["canSwap"] != false {
		t.Fatalf("shows %d canSwap %v", fc.nShows(), fc.shows[0]["canSwap"])
	}
}

func TestOffTheClock(t *testing.T) {
	tomorrow := int(time.Now().AddDate(0, 0, 1).Weekday())
	e, fc, _ := setup(t, func(c *store.Config) {
		c.Mode, c.CooldownMinutes = "timer", 20
		c.WorkHours = store.WorkHours{Enabled: true, Days: []int{tomorrow}, Start: "09:00", End: "17:00"}
	})
	e.timerSince = time.Now().Add(-time.Hour)
	e.TimerTick()
	if fc.nShows() != 0 || e.BlockedReason(time.Now()) != OutsideHours {
		t.Fatalf("shows %d, reason %q", fc.nShows(), e.BlockedReason(time.Now()))
	}
	if d := time.Until(e.TimerDue()); d < 19*time.Minute {
		t.Fatalf("the interval should start with the working day, due in %v", d)
	}
	e.HandleEvent("show") // asking for one always works
	if fc.nShows() != 1 {
		t.Fatal("manual card blocked")
	}
}

func TestSummaryCard(t *testing.T) {
	e, fc, st := setup(t, nil)
	st.Log("a", "done")
	st.Log("a", "done")
	e.HandleEvent("show-summary")
	p := fc.shows[0]
	if p["id"] != SummaryID || p["instruction"] != "2 stretches on 1 day." || p["noSnooze"] != true {
		t.Fatalf("%v", p)
	}
	e.HandleAction("done")
	if n := len(st.DoneEvents()); n != 2 {
		t.Fatalf("the summary was logged: %d", n)
	}
}

func TestSummaryShowsOnceOnTheLastDay(t *testing.T) {
	now := time.Now()
	if now.Hour() == 0 || now.Hour() == 23 {
		t.Skip("too close to midnight")
	}
	at := now.Add(30 * time.Minute).Format("15:04") // an hour before the end is half an hour ago
	e, fc, st := setup(t, func(c *store.Config) {
		c.Mode = "claude"
		c.WorkHours = store.WorkHours{Enabled: true, Days: []int{int(now.Weekday())}, Start: "00:00", End: at}
	})
	e.TimerTick()
	if fc.nShows() != 0 {
		t.Fatal("summed up an empty week")
	}
	st.Log("a", "done")
	e.TimerTick()
	if fc.nShows() != 1 || fc.shows[0]["id"] != SummaryID {
		t.Fatalf("no summary: %d", fc.nShows())
	}
	e.HandleAction("done")
	e.lastCard = time.Time{}
	e.TimerTick()
	if fc.nShows() != 1 {
		t.Fatal("shown twice in a week")
	}
}

func TestNeverShowsItAgain(t *testing.T) {
	e, fc, st := setup(t, nil)
	e.HandleEvent("show")
	first := fc.shows[0]["id"]
	e.HandleAction("never")
	if fc.nShows() != 2 || fc.shows[1]["id"] == first {
		t.Fatalf("not replaced: %d", fc.nShows())
	}
	st.ApplyFocus(store.FocusAll) // choosing a focus doesn't bring it back
	for i := 0; i < 6; i++ {
		e.HandleAction("swap")
	}
	for _, p := range fc.shows[1:] {
		if p["id"] == first {
			t.Fatal("shown again")
		}
	}
	e.HandleAction("never")
	e.HandleAction("never") // the last one can't be hidden
	if n := len(st.EnabledExercises(st.Config())); n != 1 {
		t.Fatalf("%d left", n)
	}
}

func TestTryItShowsThatOne(t *testing.T) {
	e, fc, _ := setup(t, func(c *store.Config) { c.EnabledExercises = []string{"a"} })
	e.HandleEvent("show:c")
	if fc.nShows() != 1 || fc.shows[0]["id"] != "c" {
		t.Fatalf("%v", fc.shows)
	}
	e.HandleEvent("show:b") // waits its turn
	e.HandleAction("done")
	waitFor(t, "the queued one", func() bool { return fc.nShows() == 2 })
	if fc.shows[1]["id"] != "b" {
		t.Fatal(fc.shows[1]["id"])
	}
	e.HandleEvent("show:nonsense")
}

func TestFullScreenHolds(t *testing.T) {
	full := true
	e, fc, _ := setup(t, func(c *store.Config) { c.Mode = "timer" })
	e.Env.FullScreen = func() bool { return full }
	e.timerSince = time.Now().Add(-time.Hour)
	e.TimerTick()
	if fc.nShows() != 0 || e.BlockedReason(time.Now()) != FullScreen {
		t.Fatalf("shows %d, %q", fc.nShows(), e.BlockedReason(time.Now()))
	}
	full = false
	e.TimerTick()
	if fc.nShows() != 1 {
		t.Fatal("not shown afterwards")
	}
}

func TestHolidayPausesAndResumes(t *testing.T) {
	e, _, st := setup(t, nil)
	n := time.Now()
	back := time.Date(n.Year(), n.Month(), n.Day()+5, 0, 0, 0, 0, n.Location())
	e.Holiday(back)
	if e.BlockedReason(n) != "paused" || st.State().OnHoliday(n) != back.Format("2006-01-02") {
		t.Fatalf("%q %q", e.BlockedReason(n), st.State().OnHoliday(n))
	}
	e.Pause(nil)
	if e.PausedUntil() != nil || st.State().OnHoliday(n) != "" || len(st.State().Holidays) != 0 {
		t.Fatalf("still away: %+v", st.State().Holidays)
	}
}

func TestTimersCarryOnAfterARestart(t *testing.T) {
	e, _, st := setup(t, func(c *store.Config) { c.Mode, c.CooldownMinutes = "timer", 20 })
	e.timerSince = time.Now().Add(-15 * time.Minute)
	e.nudgeSince[store.NudgeDrink] = time.Now().Add(-40 * time.Minute)
	e.Stop()
	again := New(st, &fakeCard{}, Env{})
	if d := time.Until(again.TimerDue()); d < 4*time.Minute || d > 5*time.Minute+time.Second {
		t.Fatalf("due in %v, want 5 min", d)
	}
	if d := time.Since(again.nudgeSince[store.NudgeDrink]); d < 39*time.Minute {
		t.Fatalf("drink restarted: %v", d)
	}
	// gone for longer than a break: a fresh start
	st.SaveTimers(store.Timers{Seen: time.Now().Add(-10 * time.Minute), Stretch: time.Now().Add(-25 * time.Minute)})
	if d := time.Until(New(st, &fakeCard{}, Env{}).TimerDue()); d < 19*time.Minute {
		t.Fatalf("due in %v after a long gap", d)
	}
}

func TestSnoozeSurvivesARestart(t *testing.T) {
	e, _, st := setup(t, func(c *store.Config) { c.Mode, c.CooldownMinutes, c.SnoozeMinutes = "timer", 60, 10 })
	e.HandleEvent("show")
	e.HandleAction("snooze")
	e.Stop()
	if d := time.Until(New(st, &fakeCard{}, Env{}).TimerDue()); d < 9*time.Minute || d > 10*time.Minute+time.Second {
		t.Fatalf("due in %v, want 10 min", d)
	}
}

func TestLockedHoldsAndSleepIsABreak(t *testing.T) {
	locked := true
	e, fc, _ := setup(t, func(c *store.Config) { c.Mode, c.CooldownMinutes, c.SayHello = "timer", 20, false })
	e.Env.Locked = func() bool { return locked }
	e.timerSince = time.Now().Add(-time.Hour)
	e.TimerTick()
	if fc.nShows() != 0 {
		t.Fatal("card shown behind the lock screen")
	}
	locked = false
	e.lastTick = time.Now().Add(-30 * time.Minute) // the lid was shut
	e.TimerTick()
	if d := time.Until(e.TimerDue()); fc.nShows() != 0 || d < 19*time.Minute {
		t.Fatalf("shows %d, due in %v: waking up should start a new interval", fc.nShows(), d)
	}
	e.timerSince = time.Now().Add(-time.Hour)
	e.TimerTick()
	if fc.nShows() != 1 {
		t.Fatal("never came back")
	}
}

func TestLockingIsABreak(t *testing.T) {
	idle, locked := 1200.0, false
	e, fc, st := setup(t, func(c *store.Config) { c.Mode, c.CooldownMinutes, c.Drink.Enabled = "timer", 20, true })
	e.Env.IdleSeconds = func() float64 { return idle }
	e.Env.Locked = func() bool { return locked }
	resets := func() bool {
		e.timerSince = time.Now().Add(-10 * time.Minute)
		e.nudgeSince[store.NudgeDrink] = e.timerSince
		e.TimerTick()
		stretch, drink := time.Since(e.timerSince) < time.Minute, time.Since(e.nudgeSince[store.NudgeDrink]) < time.Minute
		if stretch != drink {
			t.Fatalf("stretch restarted: %v, drink restarted: %v", stretch, drink)
		}
		return stretch
	}
	if resets() {
		t.Fatal("20 minutes of video counted as a break")
	}
	locked, idle = true, 5
	if !resets() {
		t.Fatal("a locked PC is a break straight away")
	}
	locked, idle = false, 1200
	st.Update(func(c *store.Config) { c.IdleBreak = true })
	if !resets() {
		t.Fatal("idle should count when it's switched on")
	}
	st.Update(func(c *store.Config) { c.IdleBreak = false })
	e.timerSince = time.Now().Add(-21 * time.Minute)
	e.TimerTick()
	if fc.nShows() != 1 {
		t.Fatal("no card while watching a video")
	}
}

func TestCardCanStayUntilClosed(t *testing.T) {
	e, fc, st := setup(t, func(c *store.Config) { c.Mode, c.CooldownMinutes, c.CardSeconds = "timer", 20, 0 })
	e.HandleEvent("show")
	for _, a := range []string{"hover:on", "hover:off", "expand"} {
		e.HandleAction(a)
	}
	e.mu.Lock()
	if e.current == nil || e.dismissTimer != nil || !e.dismissDeadline.IsZero() {
		t.Error("something would close it")
	}
	e.lastCard = time.Now().Add(-40 * time.Minute) // it has been up all this time
	e.timerSince = time.Now().Add(-40 * time.Minute)
	past := time.Now().Add(-20 * time.Minute)
	e.mu.Unlock()
	st.UpdateState(func(s *store.State) { s.NextAllowed = &past })
	e.HandleAction("done")
	if d := time.Until(e.TimerDue()); d < 19*time.Minute {
		t.Fatalf("next one in %v, want a full interval", d)
	}
	if fc.lastHide() != "done" {
		t.Fatal(fc.lastHide())
	}
	for raw, ok := range map[string]bool{`{"cardSeconds":0}`: true, `{"cardSeconds":300}`: true, `{"cardSeconds":3}`: false, `{"cardSeconds":-1}`: false} {
		if _, err := st.Patch([]byte(raw)); (err == nil) != ok {
			t.Errorf("%s: %v", raw, err)
		}
	}
}

func TestUpdateStaysOnTheCard(t *testing.T) {
	e, fc, st := setup(t, func(c *store.Config) { c.CardSeconds = 0.05 })
	fail, later := make(chan error), false
	offer := UpdateOffer{Version: "9.9.9", Current: "1.0.0", Notes: []string{"Shiny"}, Install: func() error { return <-fail }, Later: func(string) { later = true }}
	e.ShowUpdate(offer)
	e.UpdateProgress(0.5, false) // not started, so nothing to show
	e.HandleAction("done")
	e.UpdateProgress(0.42, false)
	for _, a := range []string{"done", "snooze", "howto", "hover:on", "hover:off"} {
		e.HandleAction(a)
	}
	e.HandleEvent("show")
	time.Sleep(100 * time.Millisecond)
	e.UpdateProgress(1, true)
	if fc.lastHide() != "" || fc.nShows() != 1 || strings.Join(fc.progress, "|") != "Downloading, 42%|Installing. Back in a moment." {
		t.Fatalf("hides %v, shows %d, progress %q", fc.hides, fc.nShows(), fc.progress)
	}
	fail <- os.ErrDeadlineExceeded
	waitFor(t, "the card to go when it fails", func() bool { return fc.lastHide() == "closed" })
	if later || len(st.DoneEvents()) != 0 {
		t.Fatal("a failed update isn't a snooze or a stretch")
	}

	e, fc, _ = setup(t, func(c *store.Config) { c.SayHello = false })
	e.Updated("9.9.9")
	if p := fc.lastShow(); p["id"] != HelloID || !strings.Contains(p["instruction"].(string), "9.9.9") {
		t.Fatalf("%v", p)
	}
}
