package store

import "time"

// WorkHours limits Noodle to certain days and times. Off, it runs whenever the PC is on.
type WorkHours struct {
	Enabled bool   `json:"enabled"`
	Days    []int  `json:"days"` // 0 is Sunday, like time.Weekday
	Start   string `json:"start"`
	End     string `json:"end"`
}

func (w WorkHours) on(d time.Weekday) bool {
	for _, x := range w.Days {
		if x == int(d) {
			return true
		}
	}
	return false
}

// Contains reports whether t is inside the working week. A shift that runs past midnight belongs to the day it
// started on. The same start and end means the whole day.
func (w WorkHours) Contains(t time.Time) bool {
	s, ok1 := minutes(w.Start)
	e, ok2 := minutes(w.End)
	if !w.Enabled || !ok1 || !ok2 || len(w.Days) == 0 {
		return true
	}
	m := t.Hour()*60 + t.Minute()
	switch {
	case s == e:
		return w.on(t.Weekday())
	case s < e:
		return w.on(t.Weekday()) && m >= s && m < e
	}
	return w.on(t.Weekday()) && m >= s || w.on((t.Weekday()+6)%7) && m < e
}

// Next is when the next working stretch of time starts after t.
func (w WorkHours) Next(t time.Time) time.Time {
	s, _ := minutes(w.Start)
	if a, _ := minutes(w.End); a == s {
		s = 0
	}
	for i := 0; i < 8; i++ {
		d := time.Date(t.Year(), t.Month(), t.Day()+i, s/60, s%60, 0, 0, t.Location())
		if w.on(d.Weekday()) && d.After(t) {
			return d
		}
	}
	return time.Time{}
}

// WorkDay reports whether d is a day a stretch is expected on. Days off never break a streak. Without work
// hours set, that's the weekend.
func (c Config) WorkDay(d time.Weekday) bool {
	if c.WorkHours.Enabled && len(c.WorkHours.Days) > 0 {
		return c.WorkHours.on(d)
	}
	return d != time.Saturday && d != time.Sunday
}

// SummaryTime is when the weekly summary is due in the week t falls in: an hour before the end of the last
// working day, or Friday at 15:30 without work hours.
func (c Config) SummaryTime(t time.Time) time.Time {
	last, at := time.Friday, 15*60+30
	if w := c.WorkHours; w.Enabled && len(w.Days) > 0 {
		for _, d := range []time.Weekday{time.Monday, time.Tuesday, time.Wednesday, time.Thursday, time.Friday, time.Saturday, time.Sunday} {
			if w.on(d) {
				last = d
			}
		}
		s, ok1 := minutes(w.Start)
		e, ok2 := minutes(w.End)
		if ok1 && ok2 && s < e {
			at = max(s, e-60)
		} else if ok1 && ok2 && s > e { // a night shift: soon after it starts
			at = min(s+60, 23*60+30)
		}
	}
	mon := WeekStart(t)
	return time.Date(mon.Year(), mon.Month(), mon.Day()+(int(last)+6)%7, at/60, at%60, 0, 0, t.Location())
}

// WeekStart is midnight on the Monday of t's week.
func WeekStart(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day()-(int(t.Weekday())+6)%7, 0, 0, 0, 0, t.Location())
}
