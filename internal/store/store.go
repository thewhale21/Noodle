// Package store owns ~/.claude-posture (or $CLAUDE_POSTURE_HOME): config.json, state.json, log.jsonl.
// Same files, keys and defaults as the macOS app, so the README's config table applies unchanged.
package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

type Exercise struct {
	ID              string   `json:"id"`
	Name            string   `json:"name"`
	Instruction     string   `json:"instruction"`
	Spec            string   `json:"spec"`
	DurationSeconds float64  `json:"durationSeconds"`
	Figure          string   `json:"figure"`
	Steps           []string `json:"steps,omitempty"`
	Tip             string   `json:"tip,omitempty"`
}

type QuietHours struct {
	Enabled bool   `json:"enabled"`
	Start   string `json:"start"`
	End     string `json:"end"`
}

func minutes(s string) (int, bool) {
	var h, m int
	if n, err := fmt.Sscanf(s, "%d:%d", &h, &m); err != nil || n != 2 || h < 0 || h > 23 || m < 0 || m > 59 {
		return 0, false
	}
	return h*60 + m, true
}

// Contains reports whether t falls inside the window, including windows that wrap past midnight.
func (q QuietHours) Contains(t time.Time) bool {
	s, ok1 := minutes(q.Start)
	e, ok2 := minutes(q.End)
	if !q.Enabled || !ok1 || !ok2 || s == e {
		return false
	}
	m := t.Hour()*60 + t.Minute()
	if s < e {
		return m >= s && m < e
	}
	return m >= s || m < e
}

type Config struct {
	Mode                     string     `json:"mode"` // claude | timer
	DelaySeconds             float64    `json:"delaySeconds"`
	CooldownMinutes          float64    `json:"cooldownMinutes"`
	SnoozeMinutes            float64    `json:"snoozeMinutes"`
	CardSeconds              float64    `json:"cardSeconds"` // how long an untouched card stays; 0 is until it's closed
	Position                 string     `json:"position"`
	Screen                   string     `json:"screen"` // main, follow (the screen in use) or a monitor's id
	Inset                    float64    `json:"inset"`
	QuietHours               QuietHours `json:"quietHours"`
	WorkHours                WorkHours  `json:"workHours"`        // only run on these days and times
	SayHello                 bool       `json:"sayHello"`         // a card to say it's running, at the start and after a while away
	WeeklySummary            bool       `json:"weeklySummary"`    // a "your week" card on the last working day
	EnabledExercises         []string   `json:"enabledExercises"` // nil means all
	SkipExercises            []string   `json:"skipExercises"`    // never shown, whatever the focus ("Don't show this again")
	Character                string     `json:"character"`
	ExpandSteps              bool       `json:"expandSteps"`
	Entrance                 string     `json:"entrance"` // kept for compatibility; the Windows app always slides in
	Announce                 bool       `json:"announce"`
	HoldDuringCalls          bool       `json:"holdDuringCalls"`
	IdleBreak                bool       `json:"idleBreak"`                // 5 minutes without the keyboard or mouse is a break too, not only a locked PC
	HoldFullScreen           bool       `json:"holdFullScreen"`           // nothing pops up over a full-screen window
	HoldDuringCalendarEvents bool       `json:"holdDuringCalendarEvents"` // not supported on Windows, kept so shared configs round-trip
	Focus                    string     `json:"focus"`
	CheckUpdates             bool       `json:"checkUpdates"` // look for a new version on GitHub once a day
	Drink                    Nudge      `json:"drink"`        // "have a drink" reminder, on its own interval
	Posture                  Nudge      `json:"posture"`      // "check your posture" reminder, on its own interval
}

// Nudge is a small recurring reminder that sits next to the stretches.
type Nudge struct {
	Enabled      bool    `json:"enabled"`
	EveryMinutes float64 `json:"everyMinutes"`
}

// Nudge ids: they are also the exercise ids in the log.
const (
	NudgeDrink   = "drink"
	NudgePosture = "posture"
)

// IsNudge reports whether an exercise id belongs to a drink or posture reminder rather than a stretch.
func IsNudge(id string) bool { return id == NudgeDrink || id == NudgePosture }

// NudgeFor returns the settings of one nudge kind.
func (c Config) NudgeFor(kind string) Nudge {
	if kind == NudgeDrink {
		return c.Drink
	}
	return c.Posture
}

func DefaultConfig() Config {
	return Config{
		Mode: "timer", DelaySeconds: 15, CooldownMinutes: 20, SnoozeMinutes: 10, CardSeconds: 60,
		Position: "top-right", Screen: "main", Inset: 16,
		QuietHours: QuietHours{Start: "22:00", End: "07:00"},
		WorkHours:  WorkHours{Days: []int{1, 2, 3, 4, 5}, Start: "09:00", End: "17:30"}, WeeklySummary: true, SayHello: true,
		Character: "rigatoni", Entrance: "card", HoldDuringCalls: true, HoldFullScreen: true, Focus: string(FocusAll), CheckUpdates: true,
		Drink:   Nudge{Enabled: false, EveryMinutes: 45},
		Posture: Nudge{Enabled: false, EveryMinutes: 30},
	}
}

func (c Config) OnTimer() bool { return c.Mode == "timer" }

// Cast: raw values match the figure folders figures/<id>/.
type Cast string

var Casts = []Cast{"rigatoni", "spaghetti", "penne", "lasagna", "sprout"}

func (c Cast) Name() string {
	switch c {
	case "spaghetti":
		return "Sammy"
	case "penne":
		return "Patty"
	case "lasagna":
		return "Lenny"
	case "sprout":
		return "Sprout"
	}
	return "Toni"
}

func (c Cast) FullName() string {
	if c == "sprout" {
		return "Sprout"
	}
	return c.Name() + " the " + strings.ToUpper(string(c)[:1]) + string(c)[1:]
}

func CastFrom(id string) Cast {
	for _, c := range Casts {
		if string(c) == id {
			return c
		}
	}
	return "rigatoni"
}

type Focus string

const (
	FocusNeck      Focus = "neck"
	FocusShoulders Focus = "shoulders"
	FocusBack      Focus = "back"
	FocusWrists    Focus = "wrists"
	FocusEyes      Focus = "eyes"
	FocusHips      Focus = "hips"
	FocusLegs      Focus = "legs"
	FocusAll       Focus = "all"
)

var Focuses = []Focus{FocusNeck, FocusShoulders, FocusBack, FocusWrists, FocusEyes, FocusHips, FocusLegs, FocusAll}

func (f Focus) Title() string {
	switch f {
	case FocusNeck:
		return "Tech neck"
	case FocusShoulders:
		return "Tight shoulders"
	case FocusBack:
		return "Stiff back"
	case FocusWrists:
		return "Sore wrists"
	case FocusEyes:
		return "Tired eyes"
	case FocusHips:
		return "Tight hips"
	case FocusLegs:
		return "Heavy legs"
	}
	return "General stiffness"
}

// Valid reports whether f is one of the focus areas.
func (f Focus) Valid() bool {
	for _, k := range Focuses {
		if k == f {
			return true
		}
	}
	return false
}

// IDs returns the exercise ids for this focus, or nil for all of them. Each area has six.
func (f Focus) IDs() map[string]bool {
	set := func(ids ...string) map[string]bool {
		m := map[string]bool{}
		for _, i := range ids {
			m[i] = true
		}
		return m
	}
	switch f {
	case FocusNeck:
		return set("chin-tuck", "neck-side", "scap", "doorway", "t-ext", "walk")
	case FocusShoulders:
		return set("shoulder-roll", "cross-body", "triceps", "arm-circles", "scap", "doorway")
	case FocusBack:
		return set("twist", "side-bend", "t-ext", "cat-cow", "forward-fold", "hug")
	case FocusWrists:
		return set("wrist", "wrist-pull", "wrist-circles", "finger-spread", "hand-shake", "forearm-twist")
	case FocusEyes:
		return set("eyes", "eye-circles", "palming", "blink", "focus-shift", "temple")
	case FocusHips:
		return set("hip-flexor", "hip-circles", "figure-four", "hip-hinge", "calf-raise", "walk")
	case FocusLegs:
		return set("squat", "calf-raise", "quad", "march", "hamstring", "ankle")
	}
	return nil
}

type State struct {
	RotationIndex int        `json:"rotationIndex"` // from before Recent; kept so older versions carry on
	Recent        []string   `json:"recent,omitempty"`
	Holidays      []Holiday  `json:"holidays,omitempty"`
	LastShown     *time.Time `json:"lastShown,omitempty"`
	NextAllowed   *time.Time `json:"nextAllowed,omitempty"`
	PausedUntil   *time.Time `json:"pausedUntil,omitempty"`
	Onboarded     *bool      `json:"onboarded,omitempty"`

	SkippedVersion  string     `json:"skippedVersion,omitempty"`  // the update the user chose to ignore
	LastUpdateCheck *time.Time `json:"lastUpdateCheck,omitempty"` // last time GitHub was asked

	LastSummary string `json:"lastSummary,omitempty"` // the Monday of the last week summed up
	QuietUpdate bool   `json:"quietUpdate,omitempty"` // updating from the card: come back with a card too, not with Settings

	Achievements       map[string]time.Time `json:"achievements,omitempty"`       // unlocked achievement id -> when
	AchievementsSeeded bool                 `json:"achievementsSeeded,omitempty"` // history was credited silently once
}

type Store struct {
	Dir       string
	Resources fs.FS
	Exercises []Exercise

	mu         sync.Mutex
	lastGood   Config
	lastState  State       // what state.json last held, in case a read fails
	events     []DoneEvent // finished items from the log, read once and then only added to
	logRead    int64       // how far into the log events goes
	Debug      func(string)
	configPath string
}

func New(dir string, resources fs.FS) (*Store, error) {
	s := &Store{Dir: dir, Resources: resources, lastGood: DefaultConfig(), Debug: func(string) {}}
	s.configPath = filepath.Join(dir, "config.json")
	data, err := fs.ReadFile(resources, "exercises.json")
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, &s.Exercises); err != nil {
		return nil, fmt.Errorf("exercises.json unreadable: %w", err)
	}
	s.ensureConfig()
	return s, nil
}

func (s *Store) ConfigPath() string { return s.configPath }
func (s *Store) statePath() string  { return filepath.Join(s.Dir, "state.json") }
func (s *Store) logPath() string    { return filepath.Join(s.Dir, "log.jsonl") }

func (s *Store) ensureConfig() {
	_ = os.MkdirAll(s.Dir, 0o755)
	if _, err := os.Stat(s.configPath); err == nil {
		return
	}
	c := DefaultConfig()
	for _, e := range s.Exercises {
		c.EnabledExercises = append(c.EnabledExercises, e.ID)
	}
	s.writeJSON(s.configPath, c)
}

// EnsureConfig writes a default config.json if there isn't one (for "Edit config file").
func (s *Store) EnsureConfig() { s.mu.Lock(); defer s.mu.Unlock(); s.ensureConfig() }

// Config is re-read on every call so edits apply without a restart. A broken file keeps the last good config.
func (s *Store) Config() Config {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.configLocked()
}

func (s *Store) configLocked() Config {
	data, err := os.ReadFile(s.configPath)
	if err == nil {
		c := DefaultConfig() // present keys override, missing keys keep their defaults
		if err = json.Unmarshal(data, &c); err == nil {
			s.lastGood = c
		}
	}
	if err != nil {
		s.Debug("config.json unreadable, using last good config: " + err.Error())
	}
	return s.lastGood
}

func (s *Store) SaveConfig(c Config) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.writeJSON(s.configPath, c)
	s.lastGood = c
}

// Update reads, changes and saves the config in one step.
func (s *Store) Update(change func(*Config)) Config {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.configLocked()
	change(&c)
	s.writeJSON(s.configPath, c)
	s.lastGood = c
	return c
}

// ApplyFocus sets the focus and the exercise rotation that goes with it.
func (s *Store) ApplyFocus(f Focus) {
	s.Update(func(c *Config) {
		c.Focus = string(f)
		ids := f.IDs()
		c.EnabledExercises = nil
		for _, e := range s.Exercises {
			if ids == nil || ids[e.ID] {
				c.EnabledExercises = append(c.EnabledExercises, e.ID)
			}
		}
	})
}

// EnabledExercises is what can come up: the chosen ones, less any the person never wants to see. If that
// leaves nothing (they skipped a whole area and then picked it), the choice wins.
func (s *Store) EnabledExercises(c Config) []Exercise {
	var on, out []Exercise
	for _, e := range s.Exercises {
		if c.EnabledExercises == nil || slices.Contains(c.EnabledExercises, e.ID) {
			on = append(on, e)
			if !slices.Contains(c.SkipExercises, e.ID) {
				out = append(out, e)
			}
		}
	}
	if len(out) == 0 {
		return on
	}
	return out
}

func (s *Store) State() State {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stateLocked()
}

func (s *Store) stateLocked() State {
	data, err := os.ReadFile(s.statePath())
	if errors.Is(err, fs.ErrNotExist) {
		s.lastState = State{}
		return State{}
	}
	var st State
	if err == nil {
		err = json.Unmarshal(data, &st)
	}
	if err != nil {
		// A file that can't be read for a moment (an antivirus scan, say) must not look like an empty one:
		// the next save would wipe the badges and the pause.
		s.Debug("state.json unreadable, using the last good one: " + err.Error())
		st = s.lastState
	} else {
		s.lastState = st
	}
	st.Achievements = maps.Clone(st.Achievements) // callers may change theirs
	return st
}

func (s *Store) SaveState(st State) { s.UpdateState(func(cur *State) { *cur = st }) }

// UpdateState reads, changes and saves the state in one step.
func (s *Store) UpdateState(change func(*State)) State {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.stateLocked()
	change(&st)
	s.writeJSON(s.statePath(), st)
	s.lastState = st
	s.lastState.Achievements = maps.Clone(st.Achievements)
	return st
}

func (s *Store) Log(exercise, outcome string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ts, _ := json.Marshal(time.Now().Format(time.RFC3339))
	ex, _ := json.Marshal(exercise)
	oc, _ := json.Marshal(outcome)
	line := fmt.Sprintf("{\"ts\":%s,\"exercise\":%s,\"outcome\":%s}\n", ts, ex, oc)
	f, err := os.OpenFile(s.logPath(), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		s.Debug("log failed: " + err.Error())
		return
	}
	defer f.Close()
	_, _ = f.WriteString(line)
	s.Debug("log " + exercise + " " + outcome)
}

// DoneEvent is one finished stretch, drink or posture check from the log.
type DoneEvent struct {
	T        time.Time
	Exercise string
}

// DoneEvents lists everything marked done, oldest first. The caller must not change the slice's elements.
func (s *Store) DoneEvents() []DoneEvent {
	s.mu.Lock()
	defer s.mu.Unlock()
	ev := s.eventsLocked()
	return ev[:len(ev):len(ev)] // full: an append by the caller copies instead of writing into the cache
}

// eventsLocked brings the cached events up to date by reading only what was added to the log since last
// time. The log grows for years, and this is asked for on every card and every minute for the tooltip.
func (s *Store) eventsLocked() []DoneEvent {
	f, err := os.Open(s.logPath())
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			s.events, s.logRead = nil, 0
		}
		return s.events
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || fi.Size() == s.logRead {
		return s.events
	}
	if fi.Size() < s.logRead { // cleared or edited by hand: start over
		s.events, s.logRead = nil, 0
	}
	data, err := io.ReadAll(io.NewSectionReader(f, s.logRead, fi.Size()-s.logRead))
	if err != nil {
		return s.events
	}
	for {
		i := bytes.IndexByte(data, '\n')
		if i < 0 {
			return s.events // a half-written last line is left for next time
		}
		line := data[:i]
		data = data[i+1:]
		s.logRead += int64(i + 1)
		var l struct {
			TS       string `json:"ts"`
			Exercise string `json:"exercise"`
			Outcome  string `json:"outcome"`
		}
		if json.Unmarshal(line, &l) != nil || l.Outcome != "done" {
			continue
		}
		if t, err := time.Parse(time.RFC3339, l.TS); err == nil {
			s.events = append(s.events, DoneEvent{t, l.Exercise})
		}
	}
}

// DoneToday is how many stretches were finished today. Drinks and posture checks have their own counts.
func (s *Store) DoneToday() int { return s.countToday(func(id string) bool { return !IsNudge(id) }) }

// CountToday is how many times one reminder kind (NudgeDrink or NudgePosture) was marked done today.
func (s *Store) CountToday(kind string) int {
	return s.countToday(func(id string) bool { return id == kind })
}

func (s *Store) countToday(match func(id string) bool) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	y, m, d := now.Date()
	n := 0
	for _, e := range s.eventsLocked() {
		if ey, em, ed := e.T.In(now.Location()).Date(); ey == y && em == m && ed == d && match(e.Exercise) {
			n++
		}
	}
	return n
}

// FigureSVG returns figures/<character>/<file> when it exists, else the base file (the sprout).
func (s *Store) FigureSVG(path, character string) (string, bool) {
	dir, file := filepath.ToSlash(filepath.Dir(path)), filepath.Base(path)
	for _, p := range []string{dir + "/" + character + "/" + file, path} {
		if b, err := fs.ReadFile(s.Resources, p); err == nil {
			return string(b), true
		}
	}
	return "", false
}

// writeJSON writes atomically (temp file + rename) so a reader never sees half a file.
func (s *Store) writeJSON(path string, v any) {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		s.Debug("encode failed: " + err.Error())
		return
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(data, '\n'), 0o644); err != nil {
		s.Debug("write " + filepath.Base(path) + " failed: " + err.Error())
		return
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		s.Debug("rename " + filepath.Base(path) + " failed: " + err.Error())
	}
}

// Timers is when each reminder last started its interval, kept so they can carry on after a restart.
type Timers struct {
	Seen    time.Time `json:"seen"` // when this was written
	Stretch time.Time `json:"stretch"`
	Drink   time.Time `json:"drink"`
	Posture time.Time `json:"posture"`
}

func (s *Store) timersPath() string { return filepath.Join(s.Dir, "timers.json") }

func (s *Store) SaveTimers(t Timers) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.writeJSON(s.timersPath(), t)
}

func (s *Store) LoadTimers() (Timers, bool) {
	var t Timers
	b, err := os.ReadFile(s.timersPath())
	return t, err == nil && json.Unmarshal(b, &t) == nil
}
