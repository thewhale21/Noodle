package cardhost

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// slider is a window that opens out of sight and slides itself in.
type slider struct {
	*fakeWin
	shown chan Geometry
}

func (s *slider) SlidesIn() bool        { return true }
func (s *slider) CornerRadius() float64 { return 8 }
func (s *slider) Unpark(g Geometry)     { s.shown <- g }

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

func TestFallbackSwitchesForGood(t *testing.T) {
	bad, good := newFake(), newFake()
	bad.openErr = errors.New("no")
	f := &Fallback{First: &slider{bad, nil}, Second: good}
	if !f.SlidesIn() || f.CornerRadius() != 8 {
		t.Fatal("should start with the first window")
	}
	h, _, _ := setup(t, good)
	h.Win = f
	h.Show(map[string]any{"id": "x"}, "top-right", 16, "showCard")
	if js := next(t, good); !strings.Contains(js, `"id":"x"`) {
		t.Fatal(js)
	}
	if f.SlidesIn() || f.CornerRadius() != defaultRadius || !f.Alive() || bad.opens != 1 || good.opens != 1 {
		t.Fatalf("not on the second window: opens %d and %d", bad.opens, good.opens)
	}
}

func TestFallbackWithNothingBehindIt(t *testing.T) {
	bad := newFake()
	bad.openErr = errors.New("no")
	if err := (&Fallback{First: bad}).Open("", "", Geometry{}); err == nil {
		t.Fatal("no error")
	}
}
