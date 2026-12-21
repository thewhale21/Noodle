package store

import (
	"io/fs"
	"testing"

	"noodle/internal/assets"
)

// The real catalogue: every focus area has six exercises, every exercise is in at least one area, and every
// character has a figure for every exercise.
func TestCatalogue(t *testing.T) {
	st, err := New(t.TempDir(), assets.Resources())
	if err != nil {
		t.Fatal(err)
	}
	have := map[string]bool{}
	for _, e := range st.Exercises {
		if have[e.ID] {
			t.Errorf("duplicate exercise id %s", e.ID)
		}
		have[e.ID] = true
		if e.Name == "" || e.Instruction == "" || len(e.Steps) < 3 || e.DurationSeconds <= 0 {
			t.Errorf("%s is incomplete: %+v", e.ID, e)
		}
	}
	used := map[string]bool{}
	for _, f := range Focuses {
		ids := f.IDs()
		if f == FocusAll {
			if ids != nil {
				t.Errorf("all should be nil")
			}
			continue
		}
		if len(ids) != 6 {
			t.Errorf("%s has %d exercises, want 6", f, len(ids))
		}
		for id := range ids {
			if !have[id] {
				t.Errorf("%s lists unknown exercise %s", f, id)
			}
			used[id] = true
		}
	}
	for id := range have {
		if !used[id] {
			t.Errorf("exercise %s is in no focus area", id)
		}
	}
	// Each area is its own set, so picking its exercises by hand reads back as that area.
	for _, f := range Focuses {
		want := map[string]bool{}
		for _, e := range st.Exercises {
			if ids := f.IDs(); ids == nil || ids[e.ID] {
				want[e.ID] = true
			}
		}
		if got := st.focusFor(want); got != string(f) {
			t.Errorf("focusFor(%s) = %s", f, got)
		}
	}
}

// The original eight exercises only have figures for some characters (the rest show the idle figure); every
// exercise added since has one for each character.
func TestNewExercisesHaveEveryFigure(t *testing.T) {
	st, err := New(t.TempDir(), assets.Resources())
	if err != nil {
		t.Fatal(err)
	}
	old := map[string]bool{"chin-tuck": true, "doorway": true, "scap": true, "walk": true, "t-ext": true, "hip-flexor": true, "neck-side": true, "calf-raise": true}
	res := assets.Resources()
	for _, c := range Casts {
		for _, e := range st.Exercises {
			if old[e.ID] {
				continue
			}
			if _, err := fs.Stat(res, "figures/"+string(c)+"/"+e.ID+".svg"); err != nil {
				t.Errorf("missing figure for %s / %s", c, e.ID)
			}
		}
	}
}
