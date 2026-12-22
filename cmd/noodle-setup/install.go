//go:build windows

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"noodle/internal/assets"
	"noodle/internal/cardsrv"
	"noodle/internal/hooks"
	"noodle/internal/store"
	"noodle/internal/win"
)

// answers is everything the wizard (or the command-line flags) decides.
type answers struct {
	InstallDir      string      `json:"installDir"`
	Mode            string      `json:"mode"`
	CooldownMinutes float64     `json:"cooldownMinutes"`
	DelaySeconds    float64     `json:"delaySeconds"`
	QuietEnabled    bool        `json:"quietEnabled"`
	QuietStart      string      `json:"quietStart"`
	QuietEnd        string      `json:"quietEnd"`
	WorkEnabled     bool        `json:"workEnabled"`
	WorkDays        []int       `json:"workDays"`
	WorkStart       string      `json:"workStart"`
	WorkEnd         string      `json:"workEnd"`
	Hold            bool        `json:"hold"`
	Announce        bool        `json:"announce"`
	Focus           string      `json:"focus"`
	Character       string      `json:"character"`
	AtLogin         bool        `json:"atLogin"`
	StartMenu       bool        `json:"startMenu"`
	Connect         bool        `json:"connect"`
	Drink           nudgeAnswer `json:"drink"`
	Posture         nudgeAnswer `json:"posture"`

	// Not from the page.
	Keep      bool `json:"keep"` // update in place: leave settings, start-up choice and hooks exactly as they are
	WriteConf bool `json:"-"`    // write the choices above to config.json
	Onboarded bool `json:"-"`    // the wizard already said hello, so skip the first-launch card
	Updated   bool `json:"-"`    // an update from inside the app: open Settings afterwards, to show it's back
}

// nudgeAnswer is the wizard's choice for a drink or posture reminder.
type nudgeAnswer struct {
	Enabled      bool    `json:"enabled"`
	EveryMinutes float64 `json:"everyMinutes"`
}

func (n nudgeAnswer) patch() map[string]any {
	p := map[string]any{"enabled": n.Enabled}
	if n.EveryMinutes > 0 {
		p["everyMinutes"] = n.EveryMinutes
	}
	return p
}

// defaultInstallDir is where Noodle already is, or else the usual place. An update has to land where the
// old version is: the Start menu, sign-in entry and Claude Code hooks all point there.
func defaultInstallDir() string {
	if d := win.InstalledDir(); d != "" {
		if _, err := os.Stat(filepath.Join(d, "noodle.exe")); err == nil && strings.EqualFold(filepath.Base(d), "Noodle") {
			return d
		}
	}
	return filepath.Join(os.Getenv("LOCALAPPDATA"), "Programs", "Noodle")
}

// normalizeDir makes sure Noodle always gets a folder of its own called Noodle. The uninstaller removes
// the whole folder, so it must never be a folder that has other things in it, like Documents.
func normalizeDir(d string) (string, error) {
	d = strings.Trim(strings.TrimSpace(d), `"`)
	if d == "" {
		return defaultInstallDir(), nil
	}
	if !filepath.IsAbs(d) {
		return "", errors.New("Please give a full folder path, like C:\\Apps")
	}
	d = filepath.Clean(d)
	if filepath.Dir(d) == d {
		return "", errors.New("That's the top of a drive. Pick a folder instead.")
	}
	if !strings.EqualFold(filepath.Base(d), "Noodle") {
		d = filepath.Join(d, "Noodle")
	}
	return d, nil
}

func existingConfig() store.Config {
	dir := store.DefaultDir()
	if _, err := os.Stat(filepath.Join(dir, "config.json")); err != nil {
		return store.DefaultConfig()
	}
	if st, err := store.New(dir, assets.Resources()); err == nil {
		return st.Config()
	}
	return store.DefaultConfig()
}

// ---- Progress, shared by the wizard and the silent install ----

type stepInfo struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	State string `json:"state"` // pending active done skipped error
}

type job struct {
	mu      sync.Mutex
	steps   []stepInfo
	done    bool
	running bool
	err     string
	note    string
}

func (j *job) set(id, state string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	for i := range j.steps {
		if j.steps[i].ID == id {
			j.steps[i].State = state
		}
	}
}

func (j *job) snapshot() map[string]any {
	j.mu.Lock()
	defer j.mu.Unlock()
	return map[string]any{"steps": append([]stepInfo(nil), j.steps...), "done": j.done, "error": j.err, "note": j.note}
}

func (j *job) isRunning() bool { j.mu.Lock(); defer j.mu.Unlock(); return j.running }

func plan(a answers) []stepInfo {
	s := []stepInfo{{"close", "Closing any running Noodle", "pending"}, {"copy", "Copying Noodle", "pending"}}
	if !a.Keep {
		s = append(s, stepInfo{"config", "Saving your choices", "pending"})
		if a.Connect {
			s = append(s, stepInfo{"hooks", "Linking Claude Code", "pending"})
		}
		s = append(s, stepInfo{"system", "Start menu and sign-in", "pending"})
	}
	return append(s, stepInfo{"start", "Starting Noodle", "pending"})
}

// run does the install, reporting each step. It returns the first error.
func (j *job) run(a answers) {
	j.mu.Lock()
	j.running, j.done, j.err, j.note = true, false, "", ""
	j.steps = plan(a)
	j.mu.Unlock()
	err := j.install(a)
	j.mu.Lock()
	defer j.mu.Unlock()
	j.running = false
	if err != nil {
		j.err = err.Error()
		return
	}
	j.done = true
}

func (j *job) install(a answers) error {
	dir, err := normalizeDir(a.InstallDir)
	if err != nil {
		return err
	}
	exe := filepath.Join(dir, "noodle.exe")
	step := func(id string, f func() error) error {
		j.set(id, "active")
		if err := f(); err != nil {
			j.set(id, "error")
			return err
		}
		j.set(id, "done")
		return nil
	}

	if err := step("close", func() error { quitRunning(); return nil }); err != nil {
		return err
	}
	if err := step("copy", func() error {
		if err := installFiles(dir, exe); err != nil {
			return fmt.Errorf("Couldn't install Noodle into\n%s\n\n%v", dir, err)
		}
		return nil
	}); err != nil {
		return err
	}
	if !a.Keep {
		if err := step("config", func() error { return writeConfig(a) }); err != nil {
			return err
		}
		if a.Connect {
			// A failed hooks step doesn't fail the install: Noodle works without it.
			_ = step("hooks", func() error {
				s := hooks.Settings{Path: hooks.DefaultPath()}
				p, err := s.Plan(true, exe)
				if err != nil {
					j.note += "Claude Code settings were left alone: " + err.Error() + "\n"
					return nil
				}
				if p.Changed {
					if _, err := s.Apply(p); err != nil {
						j.note += "Couldn't update " + hooks.Tilde(s.Path) + ": " + err.Error() + "\n"
					}
				}
				return nil
			})
		}
		_ = step("system", func() error {
			win.SetRunAtLogin(a.AtLogin, exe)
			win.RegisterUninstall(win.UninstallInfo{
				Name: "Noodle", Version: version, Publisher: "Noodle for Windows (unofficial port)",
				InstallDir: dir, Exe: exe, UninstallCmd: `"` + exe + `" uninstall`, SizeKB: uint32(len(payload) / 1024),
			})
			if a.StartMenu {
				if err := win.CreateShortcut(startMenuLink(), exe, dir, "Desk stretches"); err != nil {
					j.note += "No Start menu shortcut: " + err.Error() + "\n"
				}
			}
			return nil
		})
	} else {
		win.RegisterUninstall(win.UninstallInfo{ // keep the version number in Settings > Apps current
			Name: "Noodle", Version: version, Publisher: "Noodle for Windows (unofficial port)",
			InstallDir: dir, Exe: exe, UninstallCmd: `"` + exe + `" uninstall`, SizeKB: uint32(len(payload) / 1024),
		})
	}
	return step("start", func() error {
		if a.Updated {
			return win.StartDetached(exe, "updated")
		}
		return win.StartDetached(exe)
	})
}

func startMenuLink() string {
	return filepath.Join(os.Getenv("APPDATA"), `Microsoft\Windows\Start Menu\Programs\Noodle.lnk`)
}

// quitRunning asks a running Noodle to quit so its exe can be replaced.
func quitRunning() {
	if cardsrv.SendEvent(cardsrv.DefaultAddr, "quit", time.Second) {
		for i := 0; i < 30 && cardsrv.SendEvent(cardsrv.DefaultAddr, "ping", 200*time.Millisecond); i++ {
			time.Sleep(100 * time.Millisecond)
		}
		time.Sleep(600 * time.Millisecond)
	}
}

func installFiles(dir, exe string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	var err error
	// Write it beside the old one and swap it in, so a failure never leaves half a program behind.
	tmp := exe + ".new"
	if err = os.WriteFile(tmp, payload, 0o755); err != nil {
		os.Remove(tmp)
		return err
	}
	for i := 0; i < 25; i++ { // the old exe can take a moment to let go after it quits
		if err = os.Rename(tmp, exe); err == nil {
			return nil
		}
		time.Sleep(200 * time.Millisecond)
	}
	os.Remove(tmp)
	return fmt.Errorf("%w (is Noodle still running?)", err)
}

func writeConfig(a answers) error {
	if !a.WriteConf {
		return nil
	}
	st, err := store.New(store.DefaultDir(), assets.Resources())
	if err != nil {
		return err
	}
	patch := map[string]any{
		"mode": a.Mode, "cooldownMinutes": a.CooldownMinutes, "holdDuringCalls": a.Hold, "announce": a.Announce,
		"focus": a.Focus, "character": a.Character,
		"quietHours": map[string]any{"enabled": a.QuietEnabled, "start": a.QuietStart, "end": a.QuietEnd},
	}
	if len(a.WorkDays) > 0 {
		patch["workHours"] = map[string]any{"enabled": a.WorkEnabled, "days": a.WorkDays, "start": a.WorkStart, "end": a.WorkEnd}
	}
	if a.DelaySeconds > 0 {
		patch["delaySeconds"] = a.DelaySeconds
	}
	if a.Drink.EveryMinutes > 0 || a.Drink.Enabled {
		patch["drink"] = a.Drink.patch()
	}
	if a.Posture.EveryMinutes > 0 || a.Posture.Enabled {
		patch["posture"] = a.Posture.patch()
	}
	b, _ := json.Marshal(patch)
	if _, err := st.Patch(b); err != nil {
		return fmt.Errorf("those choices couldn't be saved: %w", err)
	}
	if a.Onboarded {
		yes := true
		st.UpdateState(func(s *store.State) { s.Onboarded = &yes })
	}
	return nil
}
