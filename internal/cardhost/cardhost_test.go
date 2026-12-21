package cardhost

import (
	"bufio"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"noodle/internal/cardsrv"
)

const testAddr = "127.0.0.1:47991"

var res = fstest.MapFS{"card.html": {Data: []byte("<html><head></head><body><script>window.CARD = { width: 340, height: 132, pad: 24 };</script></body></html>")}}

// fakeWin plays the browser: Open fetches the page, reads the token out of the shim, and streams events.
type fakeWin struct {
	mu       sync.Mutex
	delay    time.Duration
	openErr  error
	opens    int
	closes   int
	fits     []Geometry
	alive    bool
	geoms    []Geometry
	received chan string
}

func newFake() *fakeWin { return &fakeWin{received: make(chan string, 100)} }

func (f *fakeWin) Open(url, title string, g Geometry) error {
	time.Sleep(f.delay)
	f.mu.Lock()
	f.opens++
	f.geoms = append(f.geoms, g)
	if f.openErr != nil {
		defer f.mu.Unlock()
		return f.openErr
	}
	f.alive = true
	f.mu.Unlock()
	resp, err := http.Get(url)
	if err != nil {
		return err
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	m := regexp.MustCompile(`var T = "([0-9a-f]+)"`).FindSubmatch(body)
	if m == nil || !strings.Contains(string(body), "<title>"+title+"</title>") {
		panic("shim or title missing: " + string(body))
	}
	ev, err := http.Get(url + "events?t=" + string(m[1]))
	if err != nil {
		return err
	}
	go func() {
		defer ev.Body.Close()
		sc := bufio.NewScanner(ev.Body)
		for sc.Scan() {
			if line := sc.Text(); strings.HasPrefix(line, "data: ") {
				var js string
				json.Unmarshal([]byte(line[6:]), &js)
				f.received <- js
			}
		}
	}()
	return nil
}
func (f *fakeWin) Fit(g Geometry) { f.mu.Lock(); f.fits = append(f.fits, g); f.mu.Unlock() }
func (f *fakeWin) Alive() bool    { f.mu.Lock(); defer f.mu.Unlock(); return f.alive }
func (f *fakeWin) Close()         { f.mu.Lock(); f.closes++; f.alive = false; f.mu.Unlock() }
func (f *fakeWin) set(fn func())  { f.mu.Lock(); fn(); f.mu.Unlock() }
func (f *fakeWin) counts() (int, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.opens, f.closes
}

func setup(t *testing.T, w *fakeWin) (*Host, *[]string, *sync.Mutex) {
	t.Helper()
	srv, err := cardsrv.New(res, testAddr)
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Close)
	var mu sync.Mutex
	var actions []string
	h := New(res, srv, w)
	h.OnAction = func(a string) { mu.Lock(); actions = append(actions, a); mu.Unlock() }
	return h, &actions, &mu
}

func next(t *testing.T, w *fakeWin) string {
	t.Helper()
	select {
	case js := <-w.received:
		return js
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for JS to reach the page")
		return ""
	}
}

func TestShowOpensWindowAndDeliversPayloadOnceConnected(t *testing.T) {
	w := newFake()
	h, _, _ := setup(t, w)
	h.Show(map[string]any{"id": "a"}, "bottom-left", 16, "showCard")
	js := next(t, w)
	if !strings.HasPrefix(js, "window.showCard(") || !strings.Contains(js, `"id":"a"`) {
		t.Fatalf("js = %s", js)
	}
	if !strings.Contains(js, `"edge":"left"`) || !strings.Contains(js, `"anchor":"bottom"`) || !strings.Contains(js, `"entrance":"slide"`) {
		t.Fatalf("layout missing: %s", js)
	}
	g := w.geoms[0]
	if g.W != 388 || g.H != 180 || g.AnchorTop || g.AnchorRight {
		t.Fatalf("geometry %+v", g)
	}
	// A second Show while it's up swaps in place: no new window.
	h.Show(map[string]any{"id": "b"}, "bottom-left", 16, "showWelcome")
	if js := next(t, w); !strings.HasPrefix(js, "window.showWelcome(") {
		t.Fatalf("swap js = %s", js)
	}
	if o, _ := w.counts(); o != 1 {
		t.Fatalf("opened %d windows", o)
	}
}

func TestReducedMotionFades(t *testing.T) {
	w := newFake()
	h, _, _ := setup(t, w)
	h.AnimationsOff = func() bool { return true }
	h.Show(map[string]any{}, "top-right", 16, "showCard")
	if js := next(t, w); !strings.Contains(js, `"entrance":"fade"`) {
		t.Fatal(js)
	}
}

func TestHideWhileOpeningThenShowAgainStillShows(t *testing.T) {
	w := newFake()
	w.delay = 300 * time.Millisecond
	h, _, _ := setup(t, w)
	h.Show(map[string]any{"id": "first"}, "top-right", 16, "showCard")
	time.Sleep(50 * time.Millisecond)
	h.Hide("closed") // while the window is still launching
	h.Show(map[string]any{"id": "second"}, "top-right", 16, "showCard")
	js := next(t, w)
	if !strings.Contains(js, `"id":"second"`) {
		t.Fatalf("expected the newest card, got %s", js)
	}
	if o, c := w.counts(); o != 1 || c != 0 {
		t.Fatalf("opens=%d closes=%d", o, c)
	}
}

func TestHideWhileOpeningClosesTheWindow(t *testing.T) {
	w := newFake()
	w.delay = 200 * time.Millisecond
	h, _, _ := setup(t, w)
	h.Show(map[string]any{}, "top-right", 16, "showCard")
	h.Hide("done")
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, c := w.counts(); c > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, c := w.counts(); c == 0 {
		t.Fatal("cancelled window was left open")
	}
	select {
	case js := <-w.received:
		t.Fatalf("cancelled card still got JS: %s", js)
	case <-time.After(200 * time.Millisecond):
	}
}

func TestShowAfterHideClosesTheLeavingWindowFirst(t *testing.T) {
	w := newFake()
	h, _, _ := setup(t, w)
	h.Show(map[string]any{"id": "a"}, "top-right", 16, "showCard")
	next(t, w)
	h.Hide("done")
	if js := next(t, w); !strings.HasPrefix(js, `window.leave("done")`) {
		t.Fatalf("leave not sent: %s", js)
	}
	h.Show(map[string]any{"id": "b"}, "top-right", 16, "showCard") // before the old window's 3 s grace is up
	if js := next(t, w); !strings.Contains(js, `"id":"b"`) {
		t.Fatalf("second card: %s", js)
	}
	if o, c := w.counts(); o != 2 || c < 1 {
		t.Fatalf("opens=%d closes=%d: the first window must be closed", o, c)
	}
}

func TestGoneClosesWindowAfterHide(t *testing.T) {
	w := newFake()
	h, _, _ := setup(t, w)
	h.Show(map[string]any{}, "top-right", 16, "showCard")
	next(t, w)
	h.Page(map[string]any{"action": "gone"}) // a card still visible: must not close
	if _, c := w.counts(); c != 0 {
		t.Fatal("closed while the card is still up")
	}
	h.Hide("ignored")
	next(t, w)
	h.Page(map[string]any{"action": "gone"})
	if _, c := w.counts(); c != 1 {
		t.Fatal("window not closed after gone")
	}
}

func TestResizeFitsWindowAndAcks(t *testing.T) {
	w := newFake()
	h, _, _ := setup(t, w)
	h.Show(map[string]any{}, "top-right", 16, "showCard")
	next(t, w)
	h.Page(map[string]any{"action": "resize", "height": 300.0, "id": 7.0})
	if js := next(t, w); !strings.Contains(js, "window.resized") || !strings.Contains(js, "(7)") {
		t.Fatalf("ack = %s", js)
	}
	w.mu.Lock()
	fits := append([]Geometry{}, w.fits...)
	w.mu.Unlock()
	if len(fits) != 1 || fits[0].H != 348 || !fits[0].AnchorTop || !fits[0].AnchorRight {
		t.Fatalf("fits %+v", fits)
	}
	// Same height again changes nothing but is still acked, so the page never waits on us.
	h.Page(map[string]any{"action": "resize", "height": 300.0, "id": 8.0})
	if js := next(t, w); !strings.Contains(js, "(8)") {
		t.Fatalf("ack = %s", js)
	}
	if n := len(w.fits); n != 1 {
		t.Fatalf("redundant fit: %d", n)
	}
}

func TestPageActionsTranslate(t *testing.T) {
	w := newFake()
	h, actions, mu := setup(t, w)
	for _, m := range []map[string]any{
		{"action": "start"}, {"action": "hover", "value": true}, {"action": "hover", "value": false},
		{"action": "focus", "value": "neck"}, {"action": "snooze"}, {"action": "welcome-try"}, {"action": "js-error", "message": "x"},
	} {
		h.Page(m)
	}
	mu.Lock()
	defer mu.Unlock()
	want := "start hover:on hover:off focus:neck snooze welcome-try"
	if got := strings.Join(*actions, " "); got != want {
		t.Fatalf("actions %q, want %q", got, want)
	}
}

func TestWindowClosedByHandIsReported(t *testing.T) {
	w := newFake()
	h, actions, mu := setup(t, w)
	h.Show(map[string]any{}, "top-right", 16, "showCard")
	next(t, w)
	w.set(func() { w.alive = false }) // the user closed it
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(*actions)
		mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(*actions) != 1 || (*actions)[0] != "window-closed" {
		t.Fatalf("actions %v", *actions)
	}
	// and a new card can open afterwards
	h.Show(map[string]any{"id": "again"}, "top-right", 16, "showCard")
	w.set(func() {})
	if js := next(t, w); !strings.Contains(js, `"id":"again"`) {
		t.Fatal(js)
	}
}

func TestOpenFailureTellsTheEngine(t *testing.T) {
	w := newFake()
	w.openErr = io.ErrUnexpectedEOF
	h, actions, mu := setup(t, w)
	h.Show(map[string]any{}, "top-right", 16, "showCard")
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(*actions)
		mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(*actions) != 1 || (*actions)[0] != "window-closed" {
		t.Fatalf("engine not told: %v", *actions)
	}
}
