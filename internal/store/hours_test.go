package store

import (
	"testing"
	"time"
)

func TestWorkHours(t *testing.T) {
	w := WorkHours{Enabled: true, Days: []int{1, 2, 3, 4, 5}, Start: "09:00", End: "17:30"}
	night := WorkHours{Enabled: true, Days: []int{5}, Start: "22:00", End: "06:00"}             // Friday night
	at := func(d, h, m int) time.Time { return time.Date(2026, 12, d, h, m, 0, 0, time.Local) } // the 21st is a Monday
	for _, c := range []struct {
		w    WorkHours
		t    time.Time
		want bool
	}{
		{w, at(21, 9, 0), true}, {w, at(21, 8, 59), false}, {w, at(25, 17, 29), true}, {w, at(25, 17, 30), false}, {w, at(26, 12, 0), false},
		{night, at(25, 23, 0), true}, {night, at(26, 5, 0), true}, {night, at(26, 7, 0), false}, {night, at(25, 5, 0), false},
		{WorkHours{Days: []int{1}, Start: "09:00", End: "10:00"}, at(27, 3, 0), true}, // off: no limit
		{WorkHours{Enabled: true, Days: []int{1}, Start: "09:00", End: "09:00"}, at(21, 3, 0), true},
	} {
		if got := c.w.Contains(c.t); got != c.want {
			t.Errorf("%+v at %v: %v", c.w, c.t, got)
		}
	}
	if n := w.Next(at(25, 18, 0)); !n.Equal(at(28, 9, 0)) {
		t.Errorf("after Friday: %v", n)
	}
	if n := w.Next(at(22, 7, 0)); !n.Equal(at(22, 9, 0)) {
		t.Errorf("before work: %v", n)
	}
}

func TestSummaryTime(t *testing.T) {
	c := DefaultConfig()
	at := func(d, h, m int) time.Time { return time.Date(2026, 12, d, h, m, 0, 0, time.Local) }
	for _, day := range []int{21, 23, 27} { // Monday, Wednesday and Sunday of one week
		if got := c.SummaryTime(at(day, 12, 0)); !got.Equal(at(25, 15, 30)) {
			t.Errorf("from the %d: %v", day, got)
		}
	}
	c.WorkHours = WorkHours{Enabled: true, Days: []int{2, 4}, Start: "08:00", End: "16:00"}
	if got := c.SummaryTime(at(21, 12, 0)); !got.Equal(at(24, 15, 0)) {
		t.Errorf("last day Thursday: %v", got)
	}
}

func TestPatchWorkHoursAndScreen(t *testing.T) {
	s := logStore(t)
	c, err := s.Patch([]byte(`{"workHours":{"enabled":true,"days":[5,1,1],"start":"08:30"},"screen":"follow"}`))
	if err != nil || !c.WorkHours.Enabled || len(c.WorkHours.Days) != 2 || c.WorkHours.Start != "08:30" || c.WorkHours.End != "17:30" || c.Screen != "follow" {
		t.Fatalf("%+v %v", c.WorkHours, err)
	}
	for _, bad := range []string{`{"workHours":{"days":[]}}`, `{"workHours":{"end":"25:00"}}`, `{"screen":""}`} {
		if _, err := s.Patch([]byte(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	if DefaultConfig().Screen != "main" {
		t.Error("cards should stay on the main screen unless told otherwise")
	}
}
