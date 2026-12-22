package cardhost

import (
	"strings"
	"testing"
	"time"
)

// slider is a window that opens out of sight and slides itself in.
type slider struct {
	*fakeWin
	shown chan Geometry
}

func (s *slider) CornerRadius() float64 { return 8 }
func (s *slider) Reveal(g Geometry)     { s.shown <- g }

func TestSlidingWindowIsRevealedAfterTheCardIsIn(t *testing.T) {
	w := newFake()
	s := &slider{w, make(chan Geometry, 4)}
	h, _, _ := setup(t, w)
	h.Win = s
	h.Show(map[string]any{"id": "x"}, "top-right", 16, "showCard")
	js := next(t, w)
	if !strings.Contains(js, `"entrance":"still"`) || !strings.Contains(js, `"radius":8`) {
		t.Fatal(js)
	}
	select {
	case g := <-s.shown:
		if g.Radius != 8 || g.H != 132+48 {
			t.Fatalf("%+v", g)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("never shown")
	}
}

func TestSlidingWindowStaysHiddenWhenTheCardHasGone(t *testing.T) {
	w := newFake()
	s := &slider{w, make(chan Geometry, 4)}
	h, _, _ := setup(t, w)
	h.Win = s
	h.Show(map[string]any{"id": "x"}, "top-right", 16, "showCard")
	next(t, w)
	h.Hide("closed")
	select {
	case <-s.shown:
		t.Fatal("shown after it was hidden")
	case <-time.After(300 * time.Millisecond):
	}
}
