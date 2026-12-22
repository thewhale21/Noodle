package store

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
)

// DefaultDir is where config.json, state.json and the log live.
func DefaultDir() string {
	if d := os.Getenv("CLAUDE_POSTURE_HOME"); d != "" {
		return d
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".claude-posture")
}

type quietPatch struct {
	Enabled *bool   `json:"enabled"`
	Start   *string `json:"start"`
	End     *string `json:"end"`
}

type hoursPatch struct {
	Enabled *bool   `json:"enabled"`
	Days    *[]int  `json:"days"`
	Start   *string `json:"start"`
	End     *string `json:"end"`
}

func (h *hoursPatch) apply(to *WorkHours) error {
	if h == nil {
		return nil
	}
	if h.Days != nil {
		var days []int
		for d := 0; d < 7; d++ {
			if slices.Contains(*h.Days, d) {
				days = append(days, d)
			}
		}
		if len(days) == 0 {
			return fmt.Errorf("keep at least one day on")
		}
		to.Days = days
	}
	if err := setTimes(h.Start, &to.Start, h.End, &to.End); err != nil {
		return err
	}
	if h.Enabled != nil {
		to.Enabled = *h.Enabled
	}
	return nil
}

func setTimes(start, toStart, end, toEnd *string) error {
	for _, t := range [][2]*string{{start, toStart}, {end, toEnd}} {
		if t[0] == nil {
			continue
		}
		if _, ok := minutes(*t[0]); !ok {
			return fmt.Errorf("%q isn't a time like 22:00", *t[0])
		}
		*t[1] = *t[0]
	}
	return nil
}

type nudgePatch struct {
	Enabled      *bool    `json:"enabled"`
	EveryMinutes *float64 `json:"everyMinutes"`
}

func (n *nudgePatch) apply(name string, to *Nudge) error {
	if n == nil {
		return nil
	}
	if n.EveryMinutes != nil {
		if err := inRange(name+" interval", *n.EveryMinutes, 1, 480); err != nil {
			return err
		}
		to.EveryMinutes = *n.EveryMinutes
	}
	if n.Enabled != nil {
		to.Enabled = *n.Enabled
	}
	return nil
}

// patchT lists every setting the settings window and the installer may change.
type patchT struct {
	Mode             *string     `json:"mode"`
	DelaySeconds     *float64    `json:"delaySeconds"`
	CooldownMinutes  *float64    `json:"cooldownMinutes"`
	SnoozeMinutes    *float64    `json:"snoozeMinutes"`
	CardSeconds      *float64    `json:"cardSeconds"`
	Position         *string     `json:"position"`
	Screen           *string     `json:"screen"`
	QuietHours       *quietPatch `json:"quietHours"`
	WorkHours        *hoursPatch `json:"workHours"`
	WeeklySummary    *bool       `json:"weeklySummary"`
	SayHello         *bool       `json:"sayHello"`
	EnabledExercises *[]string   `json:"enabledExercises"`
	Character        *string     `json:"character"`
	ExpandSteps      *bool       `json:"expandSteps"`
	Announce         *bool       `json:"announce"`
	HoldDuringCalls  *bool       `json:"holdDuringCalls"`
	HoldFullScreen   *bool       `json:"holdFullScreen"`
	IdleBreak        *bool       `json:"idleBreak"`
	Focus            *string     `json:"focus"`
	CheckUpdates     *bool       `json:"checkUpdates"`
	Drink            *nudgePatch `json:"drink"`
	Posture          *nudgePatch `json:"posture"`
}

func inRange(name string, v, lo, hi float64) error {
	if v < lo || v > hi {
		return fmt.Errorf("%s must be between %g and %g", name, lo, hi)
	}
	return nil
}

// Patch validates a partial config (JSON object) and applies it. Unknown keys and bad values are
// rejected and nothing is written. Choosing a focus also sets the matching exercises; picking exercises
// by hand sets the focus to the one they match, or "custom".
func (s *Store) Patch(raw []byte) (Config, error) {
	var p patchT
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return Config{}, fmt.Errorf("unrecognised setting: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.configLocked()

	if p.Mode != nil {
		if *p.Mode != "timer" && *p.Mode != "claude" {
			return c, fmt.Errorf("mode must be timer or claude")
		}
		c.Mode = *p.Mode
	}
	if p.DelaySeconds != nil {
		if err := inRange("delay", *p.DelaySeconds, 0, 600); err != nil {
			return c, err
		}
		c.DelaySeconds = *p.DelaySeconds
	}
	if p.CooldownMinutes != nil {
		if err := inRange("interval", *p.CooldownMinutes, 1, 1440); err != nil {
			return c, err
		}
		c.CooldownMinutes = *p.CooldownMinutes
	}
	if p.CardSeconds != nil {
		if *p.CardSeconds != 0 { // until it's closed
			if err := inRange("time on screen", *p.CardSeconds, 10, 3600); err != nil {
				return c, err
			}
		}
		c.CardSeconds = *p.CardSeconds
	}
	if p.SnoozeMinutes != nil {
		if err := inRange("snooze", *p.SnoozeMinutes, 1, 240); err != nil {
			return c, err
		}
		c.SnoozeMinutes = *p.SnoozeMinutes
	}
	if p.Position != nil {
		switch *p.Position {
		case "top-right", "top-left", "bottom-right", "bottom-left":
			c.Position = *p.Position
		default:
			return c, fmt.Errorf("unknown corner %q", *p.Position)
		}
	}
	if p.Screen != nil {
		if *p.Screen == "" || len(*p.Screen) > 64 {
			return c, fmt.Errorf("unknown screen %q", *p.Screen)
		}
		c.Screen = *p.Screen
	}
	if p.Character != nil {
		ok := false
		for _, k := range Casts {
			ok = ok || string(k) == *p.Character
		}
		if !ok {
			return c, fmt.Errorf("unknown character %q", *p.Character)
		}
		c.Character = *p.Character
	}
	if q := p.QuietHours; q != nil {
		if q.Enabled != nil {
			c.QuietHours.Enabled = *q.Enabled
		}
		if err := setTimes(q.Start, &c.QuietHours.Start, q.End, &c.QuietHours.End); err != nil {
			return c, err
		}
	}
	if err := p.WorkHours.apply(&c.WorkHours); err != nil {
		return c, err
	}
	if p.SayHello != nil {
		c.SayHello = *p.SayHello
	}
	if p.WeeklySummary != nil {
		c.WeeklySummary = *p.WeeklySummary
	}
	if p.ExpandSteps != nil {
		c.ExpandSteps = *p.ExpandSteps
	}
	if p.Announce != nil {
		c.Announce = *p.Announce
	}
	if p.CheckUpdates != nil {
		c.CheckUpdates = *p.CheckUpdates
	}
	if err := p.Drink.apply("drink", &c.Drink); err != nil {
		return c, err
	}
	if err := p.Posture.apply("posture", &c.Posture); err != nil {
		return c, err
	}
	if p.IdleBreak != nil {
		c.IdleBreak = *p.IdleBreak
	}
	if p.HoldFullScreen != nil {
		c.HoldFullScreen = *p.HoldFullScreen
	}
	if p.HoldDuringCalls != nil {
		c.HoldDuringCalls = *p.HoldDuringCalls
	}

	switch {
	case p.EnabledExercises != nil:
		known := map[string]bool{}
		for _, e := range s.Exercises {
			known[e.ID] = true
		}
		want := map[string]bool{}
		for _, id := range *p.EnabledExercises {
			if !known[id] {
				return c, fmt.Errorf("unknown exercise %q", id)
			}
			want[id] = true
		}
		if len(want) == 0 {
			return c, fmt.Errorf("keep at least one exercise on")
		}
		c.EnabledExercises = nil
		for _, e := range s.Exercises {
			if want[e.ID] {
				c.EnabledExercises = append(c.EnabledExercises, e.ID)
			}
		}
		c.Focus = s.focusFor(want)
		c.SkipExercises = slices.DeleteFunc(slices.Clone(c.SkipExercises), func(id string) bool { return want[id] }) // ticked again
	case p.Focus != nil:
		f := Focus(*p.Focus)
		if !f.Valid() {
			return c, fmt.Errorf("unknown focus %q", *p.Focus)
		}
		c.Focus = string(f)
		ids := f.IDs()
		c.EnabledExercises = nil
		for _, e := range s.Exercises {
			if ids == nil || ids[e.ID] {
				c.EnabledExercises = append(c.EnabledExercises, e.ID)
			}
		}
	}
	s.writeJSON(s.configPath, c)
	s.lastGood = c
	return c, nil
}

func (s *Store) focusFor(want map[string]bool) string {
	for _, f := range Focuses {
		ids := f.IDs()
		n := 0
		match := true
		for _, e := range s.Exercises {
			in := ids == nil || ids[e.ID]
			if in {
				n++
			}
			if in != want[e.ID] {
				match = false
				break
			}
		}
		if match && n == len(want) {
			return string(f)
		}
	}
	return "custom"
}
