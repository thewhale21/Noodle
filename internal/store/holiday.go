package store

import "time"

// Holiday is a stretch of days off: Noodle stays quiet, and they don't break a streak.
type Holiday struct {
	From string `json:"from"` // first day off, 2006-01-02
	Back string `json:"back"` // the day you're back
}

const dayFormat = "2006-01-02"

// StartHoliday makes every day from now until back a day off, and pauses until then.
func (s *Store) StartHoliday(now, back time.Time) {
	s.UpdateState(func(st *State) {
		st.endHoliday(now)
		st.Holidays = append(st.Holidays, Holiday{now.Format(dayFormat), back.Format(dayFormat)})
		st.PausedUntil = &back
	})
}

// endHoliday cuts a holiday that is still going short: today isn't part of it any more.
func (st *State) endHoliday(now time.Time) {
	today := now.Format(dayFormat)
	var keep []Holiday // a new slice, so nobody else's copy changes
	for _, h := range st.Holidays {
		if h.Back > today {
			h.Back = today
		}
		if h.From < h.Back {
			keep = append(keep, h)
		}
	}
	st.Holidays = keep
}

// Resume ends a pause, and a holiday with it.
func (s *Store) Resume(now time.Time) {
	s.UpdateState(func(st *State) {
		st.endHoliday(now)
		st.PausedUntil = nil
	})
}

// OnHoliday returns the day a holiday that is on now ends, or "".
func (st State) OnHoliday(now time.Time) string {
	today := now.Format(dayFormat)
	for _, h := range st.Holidays {
		if h.From <= today && today < h.Back && st.PausedUntil != nil && st.PausedUntil.After(now) {
			return h.Back
		}
	}
	return ""
}

// WorkDays returns a test for whether a stretch is expected on a day. Days off and holidays never break a streak.
func (s *Store) WorkDays() func(time.Time) bool {
	c, off := s.Config(), s.State().Holidays
	return func(t time.Time) bool {
		if !c.WorkDay(t.Weekday()) {
			return false
		}
		d := t.Format(dayFormat)
		for _, h := range off {
			if h.From <= d && d < h.Back {
				return false
			}
		}
		return true
	}
}
