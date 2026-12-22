// Package settingsapi is the program side of the settings window: it turns what the page asks for
// (read the state, change a setting, pause, link Claude Code) into calls on the store, the engine and the
// system. Everything Windows-specific sits behind System, so this is testable anywhere.
package settingsapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"noodle/internal/achievements"
	"noodle/internal/hooks"
	"noodle/internal/store"
	"noodle/internal/update"
	"noodle/internal/webui"
)

// System is what the settings window needs from the running app and from Windows.
type System interface {
	DoneToday() int
	NextDue() time.Time // zero when nothing is scheduled
	PausedUntil() *time.Time
	Blocked() string // "quiet hours", "on a call" or ""
	Pause(until *time.Time)
	ShowNow()
	ShowExercise(id string)
	Holiday(back time.Time)
	ShowNudge(kind string) // a drink or posture reminder, on request
	ShowSummary()          // the "your week" card
	Intro()
	RestartTimer()
	Login() bool
	SetLogin(on bool) error
	Open(path string)
	Screens() []Screen
}

// Screen is one monitor. DX and DY say where its middle is, measured from the middle of the main one.
type Screen struct {
	ID   string `json:"id"`
	Main bool   `json:"main"`
	DX   int    `json:"dx"`
	DY   int    `json:"dy"`
	W    int    `json:"w"`
	H    int    `json:"h"`
}

type API struct {
	Store    *store.Store
	Sys      System
	Hooks    hooks.Settings
	Exe      string // the installed noodle.exe the hook commands should run
	Version  string
	DataDir  string
	LogFile  string
	Updates  *update.Service // nil in builds that can't update
	Now      func() time.Time
	OnChange func() // the app's tooltip etc. may need a refresh
}

func (a *API) now() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}

func (a *API) changed() {
	if a.OnChange != nil {
		a.OnChange()
	}
}

type exerciseInfo struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Instruction string   `json:"instruction"`
	Spec        string   `json:"spec"`
	Steps       []string `json:"steps"`
	Tip         string   `json:"tip"`
}
type castInfo struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	FullName string `json:"fullName"`
}

// State is everything the page draws from.
func (a *API) State() map[string]any {
	c := a.Store.Config()
	var ex []exerciseInfo
	for _, e := range a.Store.Exercises {
		ex = append(ex, exerciseInfo{e.ID, e.Name, e.Instruction, e.Spec, e.Steps, e.Tip})
	}
	var casts []castInfo
	for _, k := range store.Casts {
		casts = append(casts, castInfo{string(k), k.Name(), k.FullName()})
	}
	on := a.Store.EnabledExercises(c) // the page edits an explicit list
	c.EnabledExercises = nil
	for _, e := range on {
		c.EnabledExercises = append(c.EnabledExercises, e.ID)
	}
	connected, _ := a.Hooks.IsConnected(a.Exe)
	st := map[string]any{
		"config": c, "exercises": ex, "casts": casts,
		"doneToday": a.Sys.DoneToday(), "drinksToday": a.Store.CountToday(store.NudgeDrink),
		"posturesToday": a.Store.CountToday(store.NudgePosture), "blocked": "", "connected": connected,
		"hookPath": hooks.Tilde(a.Hooks.Path), "loginOn": a.Sys.Login(),
		"version": a.Version, "dataDir": a.DataDir, "screens": a.Sys.Screens(),
	}
	stats := achievements.Compute(a.Store.DoneEvents(), a.now(), len(a.Store.Exercises), a.Store.WorkDays())
	st["achievements"] = achievements.Statuses(stats, a.Store.State().Achievements)
	st["streak"], st["bestStreak"], st["totalStretches"] = stats.Streak, stats.BestStreak, stats.Stretches
	st["today"], st["days"], st["weeks"] = a.now().Format("2006-01-02"), a.Store.Days(a.now()), store.StatsWeeks
	if a.Updates != nil {
		st["update"] = a.Updates.Status()
	} else {
		st["update"] = update.Status{State: "idle", Current: a.Version}
	}
	now := a.now()
	if p := a.Sys.PausedUntil(); p != nil && p.After(now) {
		st["pausedUntil"] = p.Format(time.RFC3339)
		st["holiday"] = a.Store.State().OnHoliday(now)
	}
	if c.QuietHours.Contains(now) {
		st["blocked"] = "quiet hours"
	} else if !c.WorkHours.Contains(now) {
		st["blocked"] = "outside your hours"
		if t := c.WorkHours.Next(now); !t.IsZero() {
			st["backAt"] = t.Format(time.RFC3339)
		}
	} else if b := a.Sys.Blocked(); b != "" {
		st["blocked"] = b
	}
	if due := a.Sys.NextDue(); !due.IsZero() {
		if due.Before(now) {
			due = now
		}
		st["nextDue"] = due.Format(time.RFC3339)
	}
	return st
}

// Register wires the API into a web server.
func (a *API) Register(s *webui.Server) {
	s.Handle("state", func(json.RawMessage) (any, error) { return a.State(), nil })
	s.Handle("patch", func(body json.RawMessage) (any, error) {
		before := a.Store.Config()
		after, err := a.Store.Patch(body)
		if err != nil {
			return nil, err
		}
		if after.Mode != before.Mode {
			a.Sys.RestartTimer()
		}
		a.changed()
		return a.State(), nil
	})
	s.Handle("action", a.action)
	s.Handle("updateCheck", func(json.RawMessage) (any, error) {
		if a.Updates == nil {
			return nil, errors.New("this build can't check for updates")
		}
		go a.Updates.Check(context.Background(), true) // the page polls updateStatus
		return a.Updates.Status(), nil
	})
	s.Handle("updateStatus", func(json.RawMessage) (any, error) {
		if a.Updates == nil {
			return update.Status{State: "idle", Current: a.Version}, nil
		}
		return a.Updates.Status(), nil
	})
	s.Handle("updateInstall", func(json.RawMessage) (any, error) {
		if a.Updates == nil {
			return nil, errors.New("this build can't install updates")
		}
		if st := a.Updates.Status(); st.State != "available" {
			return nil, errors.New("there's no update waiting. Check for updates first")
		}
		go a.Updates.InstallLatest(context.Background())
		return a.Updates.Status(), nil
	})
	s.Handle("updateSkip", func(json.RawMessage) (any, error) {
		if a.Updates != nil {
			a.Updates.Skip()
			a.changed()
			return a.Updates.Status(), nil
		}
		return update.Status{}, nil
	})
	s.Handle("hookplan", func(body json.RawMessage) (any, error) {
		var in struct{ Connect bool }
		if err := json.Unmarshal(body, &in); err != nil {
			return nil, err
		}
		plan, err := a.Hooks.Plan(in.Connect, a.Exe)
		if err != nil {
			return nil, err
		}
		return map[string]any{"changed": plan.Changed, "diff": plan.DiffText(24), "path": hooks.Tilde(a.Hooks.Path)}, nil
	})
	s.Handle("hookapply", func(body json.RawMessage) (any, error) {
		var in struct {
			Connect    bool
			SwitchMode bool
		}
		if err := json.Unmarshal(body, &in); err != nil {
			return nil, err
		}
		plan, err := a.Hooks.Plan(in.Connect, a.Exe)
		if err != nil {
			return nil, err
		}
		if _, err := a.Hooks.Apply(plan); errors.Is(err, hooks.ErrChangedOnDisk) {
			return map[string]any{"stale": true}, nil
		} else if err != nil {
			return nil, fmt.Errorf("Couldn't write %s: %v", hooks.Tilde(a.Hooks.Path), err)
		}
		if in.Connect && in.SwitchMode {
			a.Store.Patch([]byte(`{"mode":"claude"}`))
			a.Sys.RestartTimer()
		}
		if !in.Connect && a.Store.Config().Mode == "claude" {
			a.Store.Patch([]byte(`{"mode":"timer"}`)) // with no hooks Claude mode would never fire
			a.Sys.RestartTimer()
		}
		a.changed()
		return map[string]any{"state": a.State()}, nil
	})
}

func (a *API) action(body json.RawMessage) (any, error) {
	var in struct {
		Name string `json:"name"`
		On   bool   `json:"on"`
		ID   string `json:"id"`
		Back string `json:"back"`
	}
	if err := json.Unmarshal(body, &in); err != nil {
		return nil, err
	}
	switch in.Name {
	case "show":
		a.Sys.ShowNow()
	case "intro":
		a.Sys.Intro()
	case "summary":
		a.Sys.ShowSummary()
	case "showDrink":
		a.Sys.ShowNudge(store.NudgeDrink)
	case "showPosture":
		a.Sys.ShowNudge(store.NudgePosture)
	case "pause1h":
		t := a.now().Add(time.Hour).Truncate(time.Second)
		a.Sys.Pause(&t)
	case "pauseTomorrow":
		n := a.now()
		t := time.Date(n.Year(), n.Month(), n.Day()+1, 0, 0, 0, 0, n.Location())
		a.Sys.Pause(&t)
	case "try":
		a.Sys.ShowExercise(in.ID)
	case "holiday":
		n := a.now()
		back, err := time.ParseInLocation("2006-01-02", in.Back, n.Location())
		if err != nil || !back.After(n) || back.After(n.AddDate(1, 0, 0)) {
			return nil, errors.New("pick the day you're back: tomorrow or later, within a year")
		}
		a.Sys.Holiday(back)
	case "resume":
		a.Sys.Pause(nil)
	case "login":
		if err := a.Sys.SetLogin(in.On); err != nil {
			return nil, fmt.Errorf("Couldn't change the start-up setting: %v", err)
		}
	case "folder":
		a.Sys.Open(a.DataDir)
		return map[string]any{}, nil
	case "logfile":
		a.Sys.Open(filepath.Join(a.DataDir, "noodle.log"))
		return map[string]any{}, nil
	case "configfile":
		a.Store.EnsureConfig()
		a.Sys.Open(a.Store.ConfigPath())
		return map[string]any{}, nil
	default:
		return nil, fmt.Errorf("unknown action %q", in.Name)
	}
	a.changed()
	return map[string]any{"state": a.State()}, nil
}
