package settingsapi

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"noodle/internal/assets"
	"noodle/internal/hooks"
	"noodle/internal/store"
	"noodle/internal/webui"
)

type fakeSys struct {
	paused  *time.Time
	shown   int
	restart int
	login   bool
	opened  []string
}

func (f *fakeSys) DoneToday() int          { return 3 }
func (f *fakeSys) NextDue() time.Time      { return time.Time{} }
func (f *fakeSys) PausedUntil() *time.Time { return f.paused }
func (f *fakeSys) Blocked() string         { return "" }
func (f *fakeSys) Pause(t *time.Time)      { f.paused = t }
func (f *fakeSys) ShowNow()                { f.shown++ }
func (f *fakeSys) ShowNudge(kind string)   { f.shown++ }
func (f *fakeSys) Screens() []Screen       { return nil }
func (f *fakeSys) ShowExercise(string)     {}
func (f *fakeSys) Holiday(time.Time)       {}
func (f *fakeSys) Intro()                  {}
func (f *fakeSys) ShowSummary()            {}
func (f *fakeSys) RestartTimer()           { f.restart++ }
func (f *fakeSys) Login() bool             { return f.login }
func (f *fakeSys) SetLogin(on bool) error  { f.login = on; return nil }
func (f *fakeSys) Open(p string)           { f.opened = append(f.opened, p) }

func setup(t *testing.T) (*API, *fakeSys, string) {
	t.Helper()
	dir := t.TempDir()
	st, err := store.New(dir, assets.Resources())
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeSys{}
	a := &API{Store: st, Sys: f, Hooks: hooks.Settings{Path: filepath.Join(dir, "settings.json")}, Exe: `C:\Noodle\noodle.exe`, Version: "t", DataDir: dir}
	srv := webui.New(assets.Resources(), "settings.html", "Noodle Settings", assets.Icon)
	a.Register(srv)
	u, err := srv.Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Close)
	call = func(name, body string) map[string]any {
		req, _ := http.NewRequest("POST", u+"api/"+name, strings.NewReader(body))
		req.Header.Set(webui.TokenHeader, tokenOf(t, u))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		json.NewDecoder(resp.Body).Decode(&out)
		return out
	}
	return a, f, dir
}

var call func(name, body string) map[string]any

func tokenOf(t *testing.T, u string) string {
	resp, err := http.Get(u)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	buf := make([]byte, 1<<16)
	n, _ := resp.Body.Read(buf)
	s := string(buf[:n])
	i := strings.Index(s, `__T = "`)
	if i < 0 {
		t.Fatal("no token in page")
	}
	s = s[i+7:]
	return s[:strings.Index(s, `"`)]
}

func TestStateAndPatch(t *testing.T) {
	a, f, _ := setup(t)
	r := call("state", "{}")
	d := r["data"].(map[string]any)
	if r["ok"] != true || d["doneToday"].(float64) != 3 || d["connected"] != false {
		t.Fatalf("%v", r)
	}
	r = call("patch", `{"mode":"claude","cooldownMinutes":30}`)
	if r["ok"] != true || f.restart != 1 || a.Store.Config().CooldownMinutes != 30 {
		t.Fatalf("%v restart=%d", r, f.restart)
	}
	r = call("patch", `{"cooldownMinutes":0}`)
	if r["ok"] == true || r["error"] == nil {
		t.Fatal("bad value accepted")
	}
}

func TestActions(t *testing.T) {
	_, f, dir := setup(t)
	call("action", `{"name":"show"}`)
	call("action", `{"name":"pause1h"}`)
	if f.shown != 1 || f.paused == nil || time.Until(*f.paused) < 59*time.Minute {
		t.Fatal("show or pause")
	}
	r := call("state", "{}")
	if r["data"].(map[string]any)["pausedUntil"] == nil {
		t.Fatal("pause not reported")
	}
	call("action", `{"name":"resume"}`)
	if f.paused != nil {
		t.Fatal("resume")
	}
	call("action", `{"name":"login","on":true}`)
	if !f.login {
		t.Fatal("login")
	}
	call("action", `{"name":"folder"}`)
	if len(f.opened) != 1 || f.opened[0] != dir {
		t.Fatalf("opened %v", f.opened)
	}
	if call("action", `{"name":"explode"}`)["ok"] == true {
		t.Fatal("unknown action accepted")
	}
}

func TestHooksRoundTrip(t *testing.T) {
	a, f, dir := setup(t)
	os.WriteFile(filepath.Join(dir, "settings.json"), []byte(`{"theme":"dark"}`), 0o644)
	plan := call("hookplan", `{"connect":true}`)["data"].(map[string]any)
	if plan["changed"] != true || !strings.Contains(plan["diff"].(string), "hook") {
		t.Fatalf("plan %v", plan)
	}
	r := call("hookapply", `{"connect":true,"switchMode":true}`)
	if r["ok"] != true || a.Store.Config().Mode != "claude" || f.restart == 0 {
		t.Fatalf("%v", r)
	}
	if !call("state", "{}")["data"].(map[string]any)["connected"].(bool) {
		t.Fatal("should read as connected")
	}
	call("hookapply", `{"connect":false}`)
	if a.Store.Config().Mode != "timer" {
		t.Fatal("disconnecting must leave claude mode, which could never fire")
	}
	b, _ := os.ReadFile(filepath.Join(dir, "settings.json"))
	if !strings.Contains(string(b), "theme") || strings.Contains(string(b), "noodle") {
		t.Fatalf("settings.json after: %s", b)
	}
}
