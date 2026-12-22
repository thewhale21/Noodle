package store

import "time"

// Day is what was finished on one day, for the Stats page.
type Day struct {
	Date      string         `json:"date"` // 2026-12-22, in local time
	Stretches int            `json:"stretches"`
	Drinks    int            `json:"drinks"`
	Postures  int            `json:"postures"`
	Areas     map[string]int `json:"areas,omitempty"` // stretches for each part of the body
}

// StatsWeeks is how many weeks the Stats page covers, this one included.
const StatsWeeks = 8

// Days lists the days with something finished in the last StatsWeeks weeks, oldest first.
func (s *Store) Days(now time.Time) []Day {
	from := WeekStart(now).AddDate(0, 0, -7*(StatsWeeks-1))
	ev := s.DoneEvents()
	first := len(ev)
	for first > 0 && !ev[first-1].T.Before(from) { // newest first, so years of history don't matter
		first--
	}
	at, area, out := map[string]int{}, map[string]string{}, []Day{}
	for _, e := range ev[first:] {
		date := e.T.In(now.Location()).Format("2006-01-02")
		i, ok := at[date]
		if !ok {
			i = len(out)
			at[date] = i
			out = append(out, Day{Date: date})
		}
		d := &out[i]
		switch e.Exercise {
		case NudgeDrink:
			d.Drinks++
		case NudgePosture:
			d.Postures++
		default:
			d.Stretches++
			name, ok := area[e.Exercise]
			if !ok {
				if name = AreaOf(e.Exercise).AreaName(); name == "" {
					name = "Other"
				}
				area[e.Exercise] = name
			}
			if d.Areas == nil {
				d.Areas = map[string]int{}
			}
			d.Areas[name]++
		}
	}
	return out
}
