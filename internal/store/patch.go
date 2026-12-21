package store

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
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
	Position         *string     `json:"position"`
	QuietHours       *quietPatch `json:"quietHours"`
	EnabledExercises *[]string   `json:"enabledExercises"`
	Character        *string     `json:"character"`
	ExpandSteps      *bool       `json:"expandSteps"`
	Announce         *bool       `json:"announce"`
	HoldDuringCalls  *bool       `json:"holdDuringCalls"`
	Focus            *string     `json:"focus"`
	CheckUpdates     *bool       `json:"checkUpdates"`
	KeepWarm         *bool       `json:"keepWarm"`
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
		for _, t := range []struct {
			in  *string
			out *string
		}{{q.Start, &c.QuietHours.Start}, {q.End, &c.QuietHours.End}} {
			if t.in == nil {
				continue
			}
			if _, ok := minutes(*t.in); !ok {
				return c, fmt.Errorf("%q isn't a time like 22:00", *t.in)
			}
			*t.out = *t.in
		}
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
	if p.KeepWarm != nil {
		c.KeepWarm = *p.KeepWarm
	}
	if err := p.Drink.apply("drink", &c.Drink); err != nil {
		return c, err
	}
	if err := p.Posture.apply("posture", &c.Posture); err != nil {
		return c, err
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
	case p.Focus != nil:
		f := Focus(*p.Focus)
		if f != FocusNeck && f != FocusHips && f != FocusAll {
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
