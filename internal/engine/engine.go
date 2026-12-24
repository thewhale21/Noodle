// Package engine is all the scheduling logic, ported from Posture.swift. It lives in the single app
// process, so concurrent Claude sessions just send events here and can never produce two cards.
package engine

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"noodle/internal/store"
)

// Card is whatever shows the card on screen. Implementations must not call back into the Engine
// synchronously from these methods (page actions arrive later, on their own goroutine).
type Card interface {
	Show(payload map[string]any, position string, inset float64, function string)
	SetSubtitle(text string)
	SetProgress(part float64, text string) // on the update card, 0 to 1
	Hide(reason string)
}

// Env is what the engine needs from the operating system.
type Env struct {
	IdleSeconds func() float64 // seconds since the last keyboard or mouse input
	OnCall      func() bool    // some app is using the mic or camera
	FullScreen  func() bool    // a full-screen window or a presentation is up
	Locked      func() bool    // the PC is locked or showing its screen saver
	Debug       func(string)
}

// Timings. Variables, not constants, so tests can shrink them.
var LongWait = 2 * time.Minute        // a card up for longer than this times the next stretch from when it's closed
var QueueGap = 700 * time.Millisecond // between one card leaving and the next queued one arriving

var (
	ReadingSeconds    = 180.0 // at least this long with How to open, or for the intro
	SetGraceSeconds   = 20.0  // a started set finishes itself; this is only a backstop
	IdleBreakSeconds  = 300.0 // this long away from the keyboard counts as a break, and restarts the timer
	IdleSkipSeconds   = 90.0  // the timer holds a card while you're not at the keyboard
	TimerTickInterval = 15 * time.Second
)

const (
	WorkingSubtitle = "Claude's on it. Good time for a quick one."
	ManualSubtitle  = "Quick one while you're here."
	StoppedSubtitle = "Claude's done, finish your set"
	TimerSubtitle   = "Been a while. Quick one?"
)

func secs(s float64) time.Duration { return time.Duration(s * float64(time.Second)) }

type Engine struct {
	Store    *store.Store
	Card     Card
	Env      Env
	OnChange func() // something the tray shows changed (count, pause, mode); called on its own goroutine

	mu              sync.Mutex
	delayTimer      *time.Timer
	dismissTimer    *time.Timer
	current         *store.Exercise
	setSeconds      float64
	stopped         bool
	started         bool
	welcomeShowing  bool
	hovering        bool
	dismissDeadline time.Time
	dismissOutcome  string
	timerSince      time.Time
	nudgeSince      map[string]time.Time // when each drink/posture reminder last restarted its interval
	nudgeCount      map[string]int       // how many of each have been shown, to rotate the wording
	lastTick        time.Time            // the clock on the wall at the last tick, to notice the PC sleeping
	lastSave        time.Time
	lockedAt        time.Time // since when the PC has been locked, if it is
	hello           string    // the title of the hello card that's due, if one is
	newVersion      string    // set when that hello is about an update
	away            bool      // said so in the log already
	lastCard        time.Time // when any card last opened or closed, so reminders don't stack
	queue           []string  // cards asked for while another was up: "stretch", "drink" or "posture"
	drainPending    bool
	update          *UpdateOffer // the new version being asked about, while its card is up or queued
	updating        bool         // Update now was pressed; its card shows the progress
	quit            chan struct{}
}

func New(st *store.Store, card Card, env Env) *Engine {
	if env.Debug == nil {
		env.Debug = func(string) {}
	}
	now := time.Now()
	e := &Engine{Store: st, Card: card, Env: env, timerSince: now, quit: make(chan struct{}),
		nudgeSince: map[string]time.Time{store.NudgeDrink: now, store.NudgePosture: now},
		nudgeCount: map[string]int{}}
	e.seedAchievements()
	e.restoreTimers(now)
	return e
}

// Start runs the timer-mode ticker.
func (e *Engine) Start() {
	go func() {
		t := time.NewTicker(TimerTickInterval)
		defer t.Stop()
		for {
			select {
			case <-t.C:
				e.TimerTick()
			case <-e.quit:
				return
			}
		}
	}()
}

func (e *Engine) Stop() {
	select {
	case <-e.quit:
	default:
		close(e.quit)
		e.mu.Lock()
		e.saveTimers(time.Now())
		e.mu.Unlock()
	}
}

func (e *Engine) debug(f string, a ...any) { e.Env.Debug(fmt.Sprintf(f, a...)) }

func (e *Engine) changed() {
	if e.OnChange != nil {
		go e.OnChange()
	}
}

// ---- Page actions ----

// HandleAction takes what the card page reports: start, done, snooze, swap, never, stop, howto, hover:on/off,
// welcome-close, welcome-try, focus:<id>, and window-closed (the window was closed by hand).
func (e *Engine) HandleAction(action string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	switch {
	case action == "start":
		e.startSet()
	case e.updating && action != "window-closed" && !strings.HasPrefix(action, "hover:"): // nothing to press until it's done
	case action == "done" && e.current != nil && e.current.ID == UpdateID:
		e.startUpdate()
	case action == "done":
		e.finish("done")
	case action == "snooze":
		e.finish("snoozed")
	case action == "swap":
		e.swap()
	case action == "never":
		e.never()
	case action == "stop":
		e.finish("stopped")
	case action == "howto":
		e.extendForReading()
	case action == "hover:on":
		e.hover(true)
	case action == "hover:off":
		e.hover(false)
	case action == "welcome-close":
		e.closeWelcome()
	case action == "window-closed":
		if e.welcomeShowing {
			e.closeWelcome()
		} else {
			e.finish("closed")
		}
	case strings.HasPrefix(action, "focus:"):
		f := store.Focus(strings.TrimPrefix(action, "focus:"))
		for _, ok := range store.Focuses {
			if ok == f {
				e.Store.ApplyFocus(f)
				e.debug("focus %s", f)
			}
		}
	case action == "welcome-try": // the intro card turns into a stretch in place
		if !e.welcomeShowing {
			return
		}
		e.welcomeShowing = false
		e.cancelDismiss()
		e.showNow()
		if e.current == nil {
			e.Card.Hide("closed") // nothing enabled, just close up
		}
	default:
		e.debug("unknown card action %s", action)
	}
}

// ---- Events from the hooks and the tray ----

func (e *Engine) HandleEvent(name string) {
	e.debug("event %s", name)
	e.mu.Lock()
	defer e.mu.Unlock()
	switch name {
	case "prompt":
		e.prompt()
	case "stop":
		e.stop()
	case "show":
		e.showNow()
	case "intro":
		e.showWelcome()
	case "show-summary":
		e.showSummary()
	case "show-" + store.NudgeDrink:
		e.showNudge(store.NudgeDrink)
	case "show-" + store.NudgePosture:
		e.showNudge(store.NudgePosture)
	default:
		if id, ok := strings.CutPrefix(name, "show:"); ok {
			e.showExercise(id)
		}
	}
}

// prompt starts the delay. A pending delay isn't restarted, so back-to-back prompts from several
// sessions still fire on the first one's schedule.
func (e *Engine) prompt() {
	if e.Store.Config().OnTimer() { // the timer runs the show, Claude's hooks are just ignored
		return
	}
	if e.current != nil || e.delayTimer != nil {
		return
	}
	delay := secs(max(0, e.Store.Config().DelaySeconds))
	var t *time.Timer
	t = time.AfterFunc(delay, func() {
		e.mu.Lock()
		defer e.mu.Unlock()
		if e.delayTimer != t {
			return // cancelled
		}
		e.delayTimer = nil
		e.delayFired()
	})
	e.delayTimer = t
}

func (e *Engine) cancelDelay() {
	if e.delayTimer != nil {
		e.delayTimer.Stop()
		e.delayTimer = nil
	}
}

func (e *Engine) stop() {
	e.cancelDelay()
	if e.current != nil && !e.stopped && !e.Store.Config().OnTimer() {
		e.stopped = true
		e.Card.SetSubtitle(StoppedSubtitle)
	}
}

func (e *Engine) showNow() {
	if e.current != nil {
		e.enqueue("stretch")
		return
	}
	e.cancelDelay()
	e.show(ManualSubtitle)
}

// ---- Queue ----

// A card someone asks for while another is up waits its turn, so cards never replace or stack on each other.

func (e *Engine) enqueue(kind string) {
	for _, k := range e.queue {
		if k == kind {
			return // already waiting
		}
	}
	e.queue = append(e.queue, kind)
	e.debug("queued %s behind the card that's up (%d waiting)", kind, len(e.queue))
}

// drainQueue shows the next waiting card a moment after the current one has gone.
func (e *Engine) drainQueue() {
	if len(e.queue) == 0 || e.drainPending {
		return
	}
	e.drainPending = true
	time.AfterFunc(QueueGap, func() {
		e.mu.Lock()
		defer e.mu.Unlock()
		e.drainPending = false
		if e.current != nil || e.welcomeShowing || len(e.queue) == 0 {
			return // something else came up; its own end will drain again
		}
		kind := e.queue[0]
		e.queue = e.queue[1:]
		e.debug("showing queued %s", kind)
		switch kind {
		case "stretch":
			e.show(ManualSubtitle)
		case UpdateID:
			e.showUpdate()
		case SummaryID:
			e.showSummary()
		default:
			if id, ok := strings.CutPrefix(kind, "show:"); ok {
				e.showExercise(id)
				return
			}
			e.showNudge(kind)
		}
	})
}

func (e *Engine) delayFired() {
	if e.current != nil {
		return
	}
	if e.welcomeShowing {
		e.debug("not showing: intro is up")
		return
	}
	if reason := e.blockedReason(time.Now()); reason != "" {
		e.debug("not showing: %s", reason)
		return
	}
	e.show(WorkingSubtitle)
}

// ---- Timer mode ----

// RestartTimer restarts the interval, e.g. on switching to timer mode, so the first card is a full interval away.
func (e *Engine) RestartTimer() {
	e.mu.Lock()
	e.timerSince = time.Now()
	e.mu.Unlock()
	e.changed()
}

// TimerDue is when the next timer card is due (holds aside), or the zero time outside timer mode.
func (e *Engine) TimerDue() time.Time {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.timerDue()
}

func (e *Engine) timerDue() time.Time {
	c := e.Store.Config()
	if !c.OnTimer() {
		return time.Time{}
	}
	fromStart := e.timerSince.Add(secs(c.CooldownMinutes * 60))
	if n := e.Store.State().NextAllowed; n != nil && n.After(fromStart) {
		return *n
	}
	return fromStart
}

func (e *Engine) idle() float64 {
	if e.Env.IdleSeconds == nil {
		return 0
	}
	return e.Env.IdleSeconds()
}

// awayFor is how long nobody has been there, in seconds. A locked PC is a break straight away. An unlocked one
// that isn't being touched may just be playing a video, so that only counts if the settings say so.
func (e *Engine) awayFor() float64 {
	if e.Env.Locked != nil && e.Env.Locked() {
		return IdleBreakSeconds
	}
	if e.Store.Config().IdleBreak {
		return e.idle()
	}
	return 0
}

func (e *Engine) TimerTick() {
	e.mu.Lock()
	defer e.mu.Unlock()
	now := time.Now().Round(0) // the wall clock: the other one may stop while the PC sleeps
	idle := e.awayFor()
	asleep := !e.lastTick.IsZero() && now.Sub(e.lastTick) >= secs(IdleBreakSeconds)
	e.noticeReturn(now, asleep)
	if asleep {
		e.debug("the PC was asleep for %s, starting the timers again", now.Sub(e.lastTick).Round(time.Second))
		idle = max(idle, IdleBreakSeconds)
	}
	e.lastTick = now
	if now.Sub(e.lastSave) >= time.Minute {
		defer func() { e.saveTimers(now) }()
	}
	if idle >= IdleBreakSeconds { // a real break counts as a drink, a stretch and a posture reset
		now := time.Now()
		for k := range e.nudgeSince {
			e.nudgeSince[k] = now
		}
	}
	if !e.Store.Config().WorkHours.Contains(time.Now()) { // the first card is a full interval into the working day
		e.timerSince = time.Now()
		for k := range e.nudgeSince {
			e.nudgeSince[k] = e.timerSince
		}
	}
	if e.stretchTick(idle) || e.helloTick() || e.summaryTick(idle) {
		return
	}
	e.nudgeTick(idle)
}

// stretchTick is the timer-mode stretch check. It reports whether it showed a card.
func (e *Engine) stretchTick(idle float64) bool {
	due := e.timerDue()
	if due.IsZero() {
		return false
	}
	if idle >= IdleBreakSeconds {
		if !e.away {
			e.debug("a break (PC locked, asleep or idle), timers restart when you're back")
		}
		e.away = true
		e.timerSince = time.Now()
		return false
	}
	e.away = false
	if time.Now().Before(due) || e.current != nil || e.welcomeShowing || e.delayTimer != nil {
		return false
	}
	if idle >= IdleSkipSeconds {
		return false
	}
	if reason := e.blockedReason(time.Now()); reason != "" {
		e.debug("timer not showing: %s", reason)
		return false
	}
	e.show(TimerSubtitle)
	return true
}

// BlockedReason is why an automatic card can't show right now, or "" if it can.
func (e *Engine) BlockedReason(now time.Time) string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.blockedReason(now)
}

func (e *Engine) blockedReason(now time.Time) string {
	c, s := e.Store.Config(), e.Store.State()
	r := e.holding(now)
	switch {
	case r != "" && !passing(r):
		return r
	case s.NextAllowed != nil && s.NextAllowed.After(now):
		return "cooldown"
	case r != "":
		return r
	case len(e.Store.EnabledExercises(c)) == 0:
		return "no exercises enabled"
	}
	return ""
}

// OutsideHours is the reason given on days off and outside work hours.
const OutsideHours = "outside your hours"

// Reasons that can pass at any moment, so they only matter once a card is actually due.
const (
	OnCall     = "on a call"
	FullScreen = "full screen"
	Locked     = "locked"
)

func passing(reason string) bool { return reason == OnCall || reason == FullScreen || reason == Locked }

// holding is why no card of any kind should pop up by itself right now (paused, quiet hours, outside work hours, on a call, full screen), or "".
func (e *Engine) holding(now time.Time) string {
	c, s := e.Store.Config(), e.Store.State()
	switch {
	case s.PausedUntil != nil && s.PausedUntil.After(now):
		return "paused"
	case c.QuietHours.Contains(now):
		return "quiet hours"
	case !c.WorkHours.Contains(now):
		return OutsideHours
	case e.Env.Locked != nil && e.Env.Locked():
		return Locked
	case c.HoldDuringCalls && e.Env.OnCall != nil && e.Env.OnCall():
		return OnCall
	case c.HoldFullScreen && e.Env.FullScreen != nil && e.Env.FullScreen():
		return FullScreen
	}
	return ""
}

// ---- Card lifecycle ----

func (e *Engine) show(subtitle string) {
	e.welcomeShowing = false
	c := e.Store.Config()
	list := e.Store.EnabledExercises(c)
	if len(list) == 0 {
		e.debug("no exercises enabled")
		return
	}
	e.showAt(list, store.Pick(list, e.Store.Recent()), subtitle)
}

// showExercise shows a particular stretch now, whether or not it's switched on ("Try it" in Settings).
func (e *Engine) showExercise(id string) {
	i := slices.IndexFunc(e.Store.Exercises, func(x store.Exercise) bool { return x.ID == id })
	if i < 0 {
		return
	}
	if e.current != nil {
		e.enqueue("show:" + id)
		return
	}
	e.cancelDelay()
	e.welcomeShowing = false
	e.showAt(e.Store.Exercises, i, ManualSubtitle)
}

func (e *Engine) showAt(list []store.Exercise, idx int, subtitle string) {
	c, recent := e.Store.Config(), e.Store.Recent()
	now := time.Now().Truncate(time.Second)
	e.Store.UpdateState(func(s *store.State) {
		s.Recent = recent
		s.Remember(list[idx].ID)
		s.LastShown = &now
		next := now.Add(secs(c.CooldownMinutes * 60))
		s.NextAllowed = &next
	})
	e.present(list[idx], idx+1, len(list), subtitle)
}

// another reports whether there is a different stretch to show.
func (e *Engine) another(id string) bool {
	return slices.ContainsFunc(e.Store.EnabledExercises(e.Store.Config()), func(x store.Exercise) bool { return x.ID != id })
}

// swap changes the stretch on the card for the next one in the rotation ("Not this one"). It isn't a snooze:
// the card stays, and the timing with it.
func (e *Engine) swap() {
	ex := e.current
	if ex == nil || e.started || isNotice(ex.ID) || store.IsNudge(ex.ID) || !e.another(ex.ID) {
		return
	}
	e.Store.Log(ex.ID, "swapped")
	hovering := e.hovering
	e.show(ManualSubtitle)
	if e.current != nil && hovering { // the pointer hasn't moved: keep holding the card for it
		e.hovering = true
		e.scheduleDismiss()
	}
}

// never is "Don't show this again": the stretch stops coming up, and another takes its place on the card.
func (e *Engine) never() {
	ex := e.current
	if ex == nil || e.started || isNotice(ex.ID) || store.IsNudge(ex.ID) || len(e.Store.EnabledExercises(e.Store.Config())) < 2 {
		return
	}
	e.Store.Skip(ex.ID)
	e.debug("%s won't be shown again", ex.ID)
	e.swap()
}

func (e *Engine) present(ex store.Exercise, index, total int, subtitle string) {
	c := e.Store.Config()
	e.current = &ex
	e.setSeconds = ex.DurationSeconds
	e.stopped, e.started, e.hovering = false, false, false
	steps := ex.Steps
	if steps == nil {
		steps = []string{}
	}
	payload := map[string]any{
		"id": ex.ID, "name": ex.Name, "instruction": ex.Instruction, "spec": ex.Spec,
		"durationSeconds": e.setSeconds, "figure": ex.Figure, "subtitle": subtitle,
		"index": index, "total": total, "doneToday": e.Store.DoneToday(),
		"steps": steps, "tip": ex.Tip, "expand": c.ExpandSteps,
		"snoozeMinutes": c.SnoozeMinutes, "announce": c.Announce,
		"canSwap": e.another(ex.ID), "area": store.AreaOf(ex.ID).AreaName(),
	}
	if ex.ID == UpdateID {
		for k, v := range updateExtras(e.update) {
			payload[k] = v
		}
		payload["doneToday"], payload["announce"] = 0, false
		payload["expand"] = false
	} else if ex.ID == SummaryID {
		for k, v := range summaryExtras() {
			payload[k] = v
		}
		payload["doneToday"], payload["announce"] = 0, false
		payload["expand"] = c.ExpandSteps && len(steps) > 0
	} else if ex.ID == HelloID {
		for k, v := range helloExtras() {
			payload[k] = v
		}
		payload["doneToday"], payload["announce"], payload["expand"] = 0, false, false
	} else if store.IsNudge(ex.ID) {
		for k, v := range nudgeExtras(ex.ID) {
			payload[k] = v
		}
		payload["doneToday"], payload["announce"] = e.Store.CountToday(ex.ID), false
		payload["expand"] = c.ExpandSteps && len(steps) > 0
	}
	if !isNotice(ex.ID) {
		extra := store.DoneEvent{T: time.Now(), Exercise: ex.ID}
		if text := unlockText(e.newlyEarned(&extra)); text != "" {
			payload["unlock"] = text
		}
	}
	e.lastCard = time.Now()
	if svg, ok := e.Store.FigureSVG(ex.Figure, c.Character); ok {
		payload["figureSVG"] = svg
	}
	if svg, ok := e.Store.FigureSVG("figures/wave.svg", c.Character); ok {
		payload["waveSVG"] = svg
	}
	if svg, ok := e.Store.FigureSVG("figures/peek.svg", c.Character); ok {
		payload["peekSVG"] = svg
	}
	e.debug("show %s (%d of %d)", ex.ID, index, total)
	e.Card.Show(payload, c.Position, c.Inset, "showCard")
	if ex.ID == HelloID {
		e.armDismiss(HelloSeconds, "ignored")
		return
	}
	e.armWait(payload["expand"] == true || isNotice(ex.ID))
}

// ---- Intro ----

// ShowWelcome is the one-time "hey, I'm Toni" card. Shown on first launch and from the menu.
func (e *Engine) ShowWelcome() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.showWelcome()
}

func (e *Engine) showWelcome() {
	if e.current != nil {
		return
	}
	yes := true
	e.Store.UpdateState(func(s *store.State) { s.Onboarded = &yes })
	c := e.Store.Config()
	cast := store.CastFrom(c.Character)
	payload := map[string]any{"character": c.Character, "focus": c.Focus, "name": cast.Name(), "fullName": cast.FullName()}
	if svg, ok := e.Store.FigureSVG("figures/wave.svg", c.Character); ok {
		payload["figureSVG"] = svg
	}
	e.debug("show intro")
	e.welcomeShowing = true
	e.hovering = false
	e.Card.Show(payload, c.Position, c.Inset, "showWelcome")
	e.armDismiss(ReadingSeconds, "intro")
}

func (e *Engine) closeWelcome() {
	if !e.welcomeShowing {
		return
	}
	e.welcomeShowing = false
	e.cancelDismiss()
	e.Card.Hide("closed")
	e.drainQueue()
}

// ---- Auto dismiss ----

// Untouched cards bow out on their own. The pointer resting on the card holds them, like a notification
// banner, and the clock picks back up (with a few seconds' grace) when it leaves.
func (e *Engine) armDismiss(seconds float64, outcome string) {
	e.dismissDeadline = time.Now().Add(secs(seconds))
	e.dismissOutcome = outcome
	e.debug("auto dismiss in %ds", int(seconds))
	e.scheduleDismiss()
}

// armWait gives an untouched card the time on screen chosen in Settings, and more if there's something to read.
func (e *Engine) armWait(reading bool) {
	s := e.Store.Config().CardSeconds
	if s <= 0 {
		e.debug("staying until it's closed")
		e.cancelDismiss()
		return
	}
	if reading {
		s = max(s, ReadingSeconds)
	}
	e.armDismiss(s, "ignored")
}

func (e *Engine) cancelDismiss() {
	if e.dismissTimer != nil {
		e.dismissTimer.Stop()
		e.dismissTimer = nil
	}
	e.dismissDeadline = time.Time{}
}

func (e *Engine) scheduleDismiss() {
	if e.dismissTimer != nil {
		e.dismissTimer.Stop()
		e.dismissTimer = nil
	}
	if e.dismissDeadline.IsZero() {
		return
	}
	if e.hovering && e.dismissOutcome != "done" {
		e.debug("auto dismiss held, pointer on the card")
		return
	}
	d := max(0, time.Until(e.dismissDeadline))
	var t *time.Timer
	t = time.AfterFunc(d, func() {
		e.mu.Lock()
		defer e.mu.Unlock()
		if e.dismissTimer != t {
			return // replaced or cancelled
		}
		e.debug("auto dismiss fired")
		e.dismissDeadline = time.Time{}
		e.dismissTimer = nil
		if e.dismissOutcome == "intro" {
			e.closeWelcome()
		} else {
			e.finish(e.dismissOutcome)
		}
	})
	e.dismissTimer = t
}

func (e *Engine) hover(on bool) {
	if e.hovering == on {
		return
	}
	e.hovering = on
	if !on && !e.dismissDeadline.IsZero() && time.Until(e.dismissDeadline) < 6*time.Second {
		e.dismissDeadline = time.Now().Add(6 * time.Second)
	}
	e.scheduleDismiss()
}

// startSet: Start pressed. The page runs the timer and reports done itself; this only catches a page that never does.
func (e *Engine) startSet() {
	if e.current == nil || e.started {
		return
	}
	e.started = true
	e.debug("set started, %ds", int(e.setSeconds))
	e.armDismiss(e.setSeconds+SetGraceSeconds, "done")
}

// extendForReading: opening "How to" means someone is reading, so give them a fresh window before auto dismiss.
func (e *Engine) extendForReading() {
	if e.current == nil || e.started {
		return
	}
	e.debug("how to opened")
	e.armWait(true)
}

func (e *Engine) finish(outcome string) {
	ex := e.current
	if ex == nil {
		return
	}
	e.current = nil
	e.started, e.hovering = false, false
	e.cancelDismiss()
	if !isNotice(ex.ID) {
		e.Store.Log(ex.ID, outcome)
		if outcome == "done" {
			e.recordAchievements()
		}
	}
	up := time.Since(e.lastCard)
	e.lastCard = time.Now()
	if ex.ID == UpdateID {
		e.updateFinished(outcome)
	} else if store.IsNudge(ex.ID) {
		e.nudgeFinished(ex.ID, outcome)
	} else if outcome == "snoozed" {
		// The card says "See you in 10 min", so that's when the next one is due, not ten minutes on top of the
		// usual gap.
		c := e.Store.Config()
		back := time.Now().Add(secs(c.SnoozeMinutes * 60)).Truncate(time.Second)
		e.timerSince = back.Add(-secs(c.CooldownMinutes * 60))
		e.Store.UpdateState(func(s *store.State) { s.NextAllowed = &back })
	} else if !isNotice(ex.ID) && up > LongWait {
		e.timerSince = time.Now() // it waited a good while for them, so the next one isn't due straight away
	}
	e.Card.Hide(outcome)
	e.changed()
	e.drainQueue()
}

// ---- Pause ----

func (e *Engine) Pause(until *time.Time) {
	e.mu.Lock()
	if until == nil {
		e.Store.Resume(time.Now())
	} else {
		e.Store.UpdateState(func(s *store.State) { s.PausedUntil = until })
		e.cancelDelay()
	}
	e.mu.Unlock()
	e.changed()
}

// Holiday keeps Noodle quiet until midnight at the start of the day back, without breaking a streak.
func (e *Engine) Holiday(back time.Time) {
	e.mu.Lock()
	e.Store.StartHoliday(time.Now(), back)
	e.cancelDelay()
	e.mu.Unlock()
	e.changed()
}

// PausedUntil returns the pause end if one is active.
func (e *Engine) PausedUntil() *time.Time {
	if p := e.Store.State().PausedUntil; p != nil && p.After(time.Now()) {
		return p
	}
	return nil
}
