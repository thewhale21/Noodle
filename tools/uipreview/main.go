// Serves the settings window (or the installer wizard) with pretend system calls so you can look at it
// in any browser on any OS:  go run ./tools/uipreview -page settings -port 8123
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"flag"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"noodle/internal/update"
	"os"
	"time"

	"noodle/internal/assets"
	"noodle/internal/hooks"
	"noodle/internal/settingsapi"
	"noodle/internal/store"
	"noodle/internal/webui"
)

type fake struct{ paused *time.Time }

func (f *fake) DoneToday() int          { return 4 }
func (f *fake) NextDue() time.Time      { return time.Now().Add(14 * time.Minute) }
func (f *fake) PausedUntil() *time.Time { return f.paused }
func (f *fake) Blocked() string         { return "" }
func (f *fake) Pause(t *time.Time)      { f.paused = t }
func (f *fake) ShowNow()                {}
func (f *fake) ShowNudge(kind string)   {}
func (f *fake) ShowSummary()            {}
func (f *fake) ShowExercise(string)     {}
func (f *fake) Holiday(time.Time)       {}
func (f *fake) Intro()                  {}
func (f *fake) RestartTimer()           {}
func (f *fake) Login() bool             { return true }
func (f *fake) SetLogin(bool) error     { return nil }
func (f *fake) Screens() []settingsapi.Screen {
	return []settingsapi.Screen{{ID: "1", Main: true, W: 2560, H: 1440}, {ID: "2", DX: -2240, W: 1920, H: 1080}}
}
func (f *fake) Open(string) {}

func main() {
	page := flag.String("page", "settings", "settings or setup")
	port := flag.Int("port", 8123, "port")
	history := flag.Bool("history", false, "start with a few weeks of pretend history")
	flag.Parse()
	dir, _ := os.MkdirTemp("", "noodle-preview")
	st, err := store.New(dir, assets.Resources())
	if err != nil {
		panic(err)
	}
	if *history {
		fakeLog(st, dir)
	}
	var srv *webui.Server
	switch *page {
	case "setup":
		srv = webui.New(assets.Resources(), "setup.html", "Noodle Setup", assets.Icon)
		registerSetup(srv, st, dir)
	default:
		srv = webui.New(assets.Resources(), "settings.html", "Noodle Settings", assets.Icon)
		(&settingsapi.API{Store: st, Sys: &fake{}, Hooks: hooks.Settings{Path: dir + "/settings.json"}, Exe: `C:\Noodle\noodle.exe`, Version: "0.3.0", DataDir: dir, Updates: fakeUpdates(dir)}).Register(srv)
	}
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", *port))
	if err != nil {
		panic(err)
	}
	fmt.Println(srv.Serve(ln))
	select {}
}

// fakeUpdates points the update service at a pretend GitHub that always has 0.4.0.
func fakeUpdates(dir string) *update.Service {
	payload := make([]byte, 3<<20)
	sum := sha256.Sum256(payload)
	var gh *httptest.Server
	gh = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/me/noodle/releases/latest":
			fmt.Fprintf(w, `{"tag_name":"v0.4.0","body":"Nicer things","html_url":"https://github.com/me/noodle/releases/v0.4.0","assets":[{"name":"NoodleSetup.exe","browser_download_url":"%s/dl/a","size":%d},{"name":"NoodleSetup.exe.sha256","browser_download_url":"%s/dl/s"}]}`, gh.URL, len(payload), gh.URL)
		case "/dl/a":
			for i := 0; i < len(payload); i += 256 << 10 {
				w.Write(payload[i : i+256<<10])
				w.(http.Flusher).Flush()
				time.Sleep(400 * time.Millisecond)
			}
		case "/dl/s":
			fmt.Fprintf(w, "%s  NoodleSetup.exe\n", hex.EncodeToString(sum[:]))
		}
	}))
	skipped := ""
	return &update.Service{Repo: "me/noodle", Current: "0.3.0", Arch: "amd64", API: gh.URL, AllowAnyHost: true, Dir: dir,
		Skipped: func() string { return skipped }, SetSkipped: func(v string) { skipped = v },
		Install: func(string) error { return nil }}
}

// fakeLog writes a few weeks of pretend history for the Stats page.
func fakeLog(st *store.Store, dir string) {
	f, err := os.Create(dir + "/log.jsonl")
	if err != nil {
		return
	}
	defer f.Close()
	now := time.Now()
	for back := 40; back >= 0; back-- {
		d := now.AddDate(0, 0, -back)
		if d.Weekday() == time.Saturday || d.Weekday() == time.Sunday {
			continue
		}
		for i := 0; i < (back*7)%9+2; i++ {
			id := st.Exercises[(back*5+i*3)%len(st.Exercises)].ID
			if i%4 == 3 {
				id = store.NudgeDrink
			}
			fmt.Fprintf(f, "{\"ts\":%q,\"exercise\":%q,\"outcome\":\"done\"}\n", d.UTC().Format(time.RFC3339), id)
		}
	}
}
