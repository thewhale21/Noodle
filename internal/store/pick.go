package store

import "slices"

// Areas are the parts of the body, in order. Everything isn't one of them.
var Areas = []Focus{FocusNeck, FocusShoulders, FocusBack, FocusWrists, FocusEyes, FocusHips, FocusLegs}

var areaNames = map[Focus]string{FocusNeck: "Neck", FocusShoulders: "Shoulders", FocusBack: "Back", FocusWrists: "Wrists",
	FocusEyes: "Eyes", FocusHips: "Hips", FocusLegs: "Legs"}

// AreaOf is the main part of the body an exercise is for, or "".
func AreaOf(id string) Focus {
	for _, f := range Areas {
		if f.IDs()[id] {
			return f
		}
	}
	return ""
}

func (f Focus) AreaName() string { return areaNames[f] }

// Pick chooses the next exercise. The parts of the body take turns, each getting a share that matches how many
// of its exercises are on, and not two in a row unless most of them are for the same part. Within the part, it's the exercise
// shown longest ago. recent is what was shown, oldest first.
func Pick(list []Exercise, recent []string) int {
	size, turns, last := map[Focus]int{}, map[Focus]int{}, map[Focus]int{}
	age := map[string]int{} // when it was last shown, counting from 1; 0 is never
	for k, id := range recent {
		age[id], last[AreaOf(id)] = k+1, k+1
	}
	for _, e := range list {
		size[AreaOf(e.ID)]++
	}
	for _, id := range recent[max(0, len(recent)-len(list)):] { // one round's worth
		turns[AreaOf(id)]++
	}
	best := -1
	var bestKey [4]float64
	for i, e := range list {
		area := AreaOf(e.ID)
		same, share := 0.0, float64(turns[area])/float64(size[area])
		if n := len(recent); n > 0 && recent[n-1] == e.ID {
			same = 1
		} else if n > 0 && area != "" && AreaOf(recent[n-1]) == area {
			share += 0.35 // more than one turn's worth, so only an area with most of the exercises follows itself
		}
		key := [4]float64{same, share, float64(last[area]), float64(age[e.ID])}
		if area == "" { // nothing known about it: only its own age counts
			key[1], key[2] = 0, 0
		}
		if best < 0 || slices.Compare(key[:], bestKey[:]) < 0 {
			best, bestKey = i, key
		}
	}
	return best
}

const recentMax = 80

// Remember adds an exercise to the ones shown lately.
func (st *State) Remember(id string) {
	r := append(slices.Clone(st.Recent), id)
	if len(r) > recentMax {
		r = r[len(r)-recentMax:]
	}
	st.Recent = r
}

// Recent is what has been shown lately, oldest first. Before there is any, it's what was done lately.
func (s *Store) Recent() []string {
	if r := s.State().Recent; len(r) > 0 {
		return r
	}
	var out []string
	ev := s.DoneEvents()
	for _, e := range ev[max(0, len(ev)-recentMax):] {
		if !IsNudge(e.Exercise) {
			out = append(out, e.Exercise)
		}
	}
	return out
}

// Skip stops an exercise coming up, whichever focus is chosen, until it's ticked again in Settings.
func (s *Store) Skip(id string) {
	s.Update(func(c *Config) {
		if !slices.Contains(c.SkipExercises, id) {
			c.SkipExercises = append(slices.Clone(c.SkipExercises), id)
		}
	})
}
