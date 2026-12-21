package store

import (
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"
)

func newTestStore(t *testing.T) *Store {
	t.Helper()
	res := fstest.MapFS{"exercises.json": {Data: []byte(`[{"id":"chin-tuck","name":"A"},{"id":"neck-side","name":"B"},{"id":"scap","name":"C"},{"id":"doorway","name":"D"},{"id":"t-ext","name":"E"},{"id":"walk","name":"F"},{"id":"hip-flexor","name":"G"},{"id":"calf-raise","name":"H"},{"id":"hang","name":"I"}]`)}}
	s, err := New(t.TempDir(), res)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestPatchBasics(t *testing.T) {
	s := newTestStore(t)
	c, err := s.Patch([]byte(`{"mode":"claude","cooldownMinutes":45,"quietHours":{"enabled":true,"start":"21:30"},"character":"penne"}`))
	if err != nil {
		t.Fatal(err)
	}
	if c.Mode != "claude" || c.CooldownMinutes != 45 || !c.QuietHours.Enabled || c.QuietHours.Start != "21:30" || c.QuietHours.End != "07:00" || c.Character != "penne" {
		t.Fatalf("unexpected %+v", c)
	}
	if s.Config().CooldownMinutes != 45 {
		t.Fatal("not saved")
	}
}

func TestPatchRejectsBadValuesAndWritesNothing(t *testing.T) {
	s := newTestStore(t)
	for _, bad := range []string{
		`{"mode":"loud"}`, `{"cooldownMinutes":0}`, `{"cooldownMinutes":99999}`, `{"position":"middle"}`,
		`{"character":"pizza"}`, `{"quietHours":{"start":"25:00"}}`, `{"enabledExercises":[]}`,
		`{"enabledExercises":["nope"]}`, `{"focus":"toes"}`, `{"bogus":1}`, `not json`,
	} {
		if _, err := s.Patch([]byte(bad)); err == nil {
			t.Errorf("%s should fail", bad)
		}
	}
	if s.Config().Mode != "timer" {
		t.Fatal("config changed by a rejected patch")
	}
}

func TestPatchFocusAndExercises(t *testing.T) {
	s := newTestStore(t)
	c, err := s.Patch([]byte(`{"focus":"neck"}`))
	if err != nil || c.Focus != "neck" || len(c.EnabledExercises) != 6 {
		t.Fatalf("%v %+v", err, c)
	}
	c, _ = s.Patch([]byte(`{"enabledExercises":["walk","scap"]}`))
	if c.Focus != "custom" || len(c.EnabledExercises) != 2 || c.EnabledExercises[0] != "scap" {
		t.Fatalf("custom: %+v", c)
	}
	c, _ = s.Patch([]byte(`{"enabledExercises":["hip-flexor","calf-raise","walk","t-ext"]}`))
	if c.Focus != "hips" {
		t.Fatalf("matching set should read as hips, got %q", c.Focus)
	}
	c, _ = s.Patch([]byte(`{"focus":"all"}`))
	if c.Focus != "all" || len(c.EnabledExercises) != 9 {
		t.Fatalf("all: %+v", c)
	}
}

func TestDefaultDir(t *testing.T) {
	d := t.TempDir()
	os.Setenv("CLAUDE_POSTURE_HOME", d)
	defer os.Unsetenv("CLAUDE_POSTURE_HOME")
	if DefaultDir() != d || filepath.Base(d) == "" {
		t.Fatal("env override ignored")
	}
}

func TestPatchNudges(t *testing.T) {
	s := newTestStore(t)
	c := s.Config()
	if c.Drink.Enabled || c.Posture.Enabled || c.Drink.EveryMinutes != 45 || c.Posture.EveryMinutes != 30 {
		t.Fatalf("defaults %+v %+v", c.Drink, c.Posture)
	}
	c, err := s.Patch([]byte(`{"drink":{"enabled":true},"posture":{"enabled":true,"everyMinutes":20}}`))
	if err != nil {
		t.Fatal(err)
	}
	if !c.Drink.Enabled || c.Drink.EveryMinutes != 45 || !c.Posture.Enabled || c.Posture.EveryMinutes != 20 {
		t.Fatalf("unexpected %+v %+v", c.Drink, c.Posture)
	}
	for _, bad := range []string{`{"drink":{"everyMinutes":0}}`, `{"posture":{"everyMinutes":9999}}`, `{"drink":{"colour":1}}`} {
		if _, err := s.Patch([]byte(bad)); err == nil {
			t.Fatalf("%s accepted", bad)
		}
	}
	if s.Config().Posture.EveryMinutes != 20 {
		t.Fatal("bad patch changed the config")
	}
}

func TestNudgesDontCountAsStretches(t *testing.T) {
	s := newTestStore(t)
	s.Log("drink", "done")
	s.Log("posture", "done")
	s.Log("walk", "done")
	if n := s.DoneToday(); n != 1 {
		t.Fatalf("DoneToday = %d, want 1", n)
	}
}

func TestCountTodayByKind(t *testing.T) {
	s := newTestStore(t)
	s.Log("drink", "done")
	s.Log("drink", "done")
	s.Log("drink", "snoozed")
	s.Log("posture", "done")
	s.Log("walk", "done")
	if s.CountToday("drink") != 2 || s.CountToday("posture") != 1 || s.DoneToday() != 1 {
		t.Fatalf("drink %d posture %d stretches %d", s.CountToday("drink"), s.CountToday("posture"), s.DoneToday())
	}
}
