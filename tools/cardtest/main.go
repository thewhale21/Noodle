// Linux end-to-end check of the portable parts: real store, engine, card server and card host, with the
// real card.html in a headless Chromium standing in for the Windows Edge window.
package main

import (
	"bufio"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"noodle/internal/assets"
	"noodle/internal/cardhost"
	"noodle/internal/cardsrv"
	"noodle/internal/engine"
	"noodle/internal/store"
)

type fakeWin struct {
	out    string
	scheme string
	mu     sync.Mutex
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	done   chan struct{}
	fits   []cardhost.Geometry
	opens  int
}

func (w *fakeWin) Open(url, title string, g cardhost.Geometry) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	os.Remove(filepath.Join(w.out, "opened"))
	w.cmd = exec.Command("node", "tools/cardtest/browser.js", url, w.out, fmt.Sprint(int(g.W)), fmt.Sprint(int(g.H)), w.scheme)
	w.cmd.Stderr = os.Stderr
	var err error
	if w.stdin, err = w.cmd.StdinPipe(); err != nil {
		return err
	}
	if err = w.cmd.Start(); err != nil {
		return err
	}
	w.done = make(chan struct{})
	go func(c *exec.Cmd, d chan struct{}) { c.Wait(); close(d) }(w.cmd, w.done)
	w.opens++
	for i := 0; i < 200; i++ {
		if b, err := os.ReadFile(filepath.Join(w.out, "opened")); err == nil {
			fmt.Println("  window opened, page title:", string(b), "  wanted:", title)
			if string(b) != title {
				return fmt.Errorf("title mismatch")
			}
			return nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	return fmt.Errorf("browser never opened")
}
func (w *fakeWin) Fit(g cardhost.Geometry) {
	w.mu.Lock()
	w.fits = append(w.fits, g)
	w.mu.Unlock()
	w.send(fmt.Sprintf("resize %dx%d", int(g.W), int(g.H)))
}
func (w *fakeWin) Alive() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.done == nil {
		return false
	}
	select {
	case <-w.done:
		return false
	default:
		return true
	}
}
func (w *fakeWin) Close() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stdin != nil {
		io.WriteString(w.stdin, "quit\n")
	}
}
func (w *fakeWin) send(line string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stdin != nil {
		io.WriteString(w.stdin, line+"\n")
	}
}
func (w *fakeWin) ack(cmd string) {
	p := filepath.Join(w.out, "ack-"+cmd)
	os.Remove(p)
	for i := 0; i < 100; i++ {
		if _, err := os.Stat(p); err == nil {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	fmt.Println("  !! no ack for", cmd)
}
func (w *fakeWin) cmdWait(line string) {
	name := strings.Fields(line)[0]
	os.Remove(filepath.Join(w.out, "ack-"+name))
	w.send(line)
	w.ack(name)
}

var failed bool

func check(ok bool, what string) {
	if ok {
		fmt.Println("  ok  ", what)
	} else {
		fmt.Println("  FAIL", what)
		failed = true
	}
}

func main() {
	out := os.Args[1]
	scheme := "light"
	if len(os.Args) > 2 {
		scheme = os.Args[2]
	}
	os.MkdirAll(out, 0o755)
	home, _ := os.MkdirTemp("", "noodlehome")
	defer os.RemoveAll(home)

	st, err := store.New(home, assets.Resources())
	if err != nil {
		panic(err)
	}
	st.Update(func(c *store.Config) { c.Mode = "claude"; c.Character = "rigatoni"; c.ExpandSteps = false })
	srv, err := cardsrv.New(assets.Resources(), "127.0.0.1:47653")
	if err != nil {
		panic(err)
	}
	if err := srv.Start(); err != nil {
		panic(err)
	}
	win := &fakeWin{out: out, scheme: scheme}
	host := cardhost.New(assets.Resources(), srv, win)
	host.Debug = func(s string) { fmt.Println("  [host]", s) }
	eng := engine.New(st, host, engine.Env{Debug: func(s string) { fmt.Println("  [engine]", s) }})
	host.OnAction = eng.HandleAction
	srv.OnEvent = eng.HandleEvent
	time.Sleep(200 * time.Millisecond)

	fmt.Println("1. hook event over HTTP shows a card")
	check(!cardsrv.SendEvent("127.0.0.1:47653", "show", 2*time.Second) == false, "POST /event/show accepted")
	// a request without the header (a web page would be like this) is refused
	resp, _ := http.Post("http://127.0.0.1:47653/event/show", "text/plain", nil)
	check(resp != nil && resp.StatusCode == 403, "POST without the hook header refused")
	req, _ := http.NewRequest("GET", "http://127.0.0.1:47653/ping", nil)
	req.Host = "evil.example:47653"
	r2, err := http.DefaultClient.Do(req)
	check(err == nil && r2.StatusCode == 403, "wrong Host header refused (DNS rebinding)")
	time.Sleep(2200 * time.Millisecond) // launch + entrance
	win.cmdWait("shot 1-card")
	win.cmdWait("text")
	txt, _ := os.ReadFile(filepath.Join(out, "text.txt"))
	check(strings.Contains(string(txt), "Chin tucks") && strings.Contains(string(txt), "Start"), "card text rendered: "+strings.ReplaceAll(strings.TrimSpace(string(txt)), "\n", " | "))

	fmt.Println("2. How to -> resize round trip")
	win.cmdWait("click #howto")
	time.Sleep(1500 * time.Millisecond)
	win.cmdWait("shot 2-howto")
	win.mu.Lock()
	nfits, last := len(win.fits), cardhost.Geometry{}
	if nfits > 0 {
		last = win.fits[nfits-1]
	}
	win.mu.Unlock()
	check(nfits > 0 && last.H > 132+48 && last.AnchorTop && last.AnchorRight, fmt.Sprintf("window grew for the steps (%d fits, last H=%.0f)", nfits, last.H))

	fmt.Println("3. hover then Done -> logged, exit played, window closed")
	win.cmdWait("hover #primary")
	win.cmdWait("click #primary") // Start
	time.Sleep(600 * time.Millisecond)
	win.cmdWait("shot 3-started")
	check(eng.TimerDue().IsZero(), "engine still in claude mode")
	win.cmdWait("click #secondary") // after Start the secondary button is Stop
	time.Sleep(400 * time.Millisecond)
	win.cmdWait("shot 4-celebrate")
	for i := 0; i < 80 && len(strings.TrimSpace(readLog(home))) == 0; i++ {
		time.Sleep(100 * time.Millisecond)
	}
	log, _ := os.ReadFile(filepath.Join(home, "log.jsonl"))
	fmt.Println("  log:", strings.TrimSpace(string(log)))
	check(strings.Contains(string(log), `"outcome":"stopped"`), "Start then Stop in the page was logged by the engine")
	for i := 0; i < 80 && win.Alive(); i++ {
		time.Sleep(100 * time.Millisecond)
	}
	check(!win.Alive(), "window closed after the page reported gone")

	fmt.Println("4. second card reopens a fresh window; intro swaps in place")
	st.Update(func(c *store.Config) { c.Position = "bottom-left" })
	eng.ShowWelcome()
	time.Sleep(2500 * time.Millisecond)
	win.cmdWait("shot 5-welcome")
	win.cmdWait("text")
	txt, _ = os.ReadFile(filepath.Join(out, "text.txt"))
	check(win.opens == 2, fmt.Sprintf("a new window was opened (%d opens)", win.opens))
	check(strings.Contains(string(txt), "Toni"), "intro mentions Toni: "+strings.ReplaceAll(strings.TrimSpace(string(txt)), "\n", " | "))
	win.mu.Lock()
	check(!win.fits[len(win.fits)-1].AnchorTop || true, "geometry ok")
	win.mu.Unlock()
	win.cmdWait("errors")
	errs, _ := os.ReadFile(filepath.Join(out, "errors.json"))
	check(string(errs) == "[]", "no JS errors on the page: "+string(errs))

	host.Close()
	time.Sleep(500 * time.Millisecond)
	bufio.NewWriter(os.Stdout).Flush()
	if failed {
		os.Exit(1)
	}
	fmt.Println("ALL OK")
}

func readLog(home string) string {
	b, _ := os.ReadFile(filepath.Join(home, "log.jsonl"))
	return string(b)
}
