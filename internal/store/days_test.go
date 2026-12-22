package store

import (
	"fmt"
	"os"
	"testing"
	"time"

	"noodle/internal/assets"
)

func TestDays(t *testing.T) {
	s, err := New(t.TempDir(), assets.Resources())
	if err != nil {
		t.Fatal(err)
	}
	loc := time.FixedZone("BST", 3600)
	now := time.Date(2026, 7, 8, 12, 0, 0, 0, loc) // a Wednesday; the first week starts on Monday 18 May
	if d := s.Days(now); d == nil || len(d) != 0 {
		t.Fatalf("empty log: %v", d)
	}
	log := ""
	for _, l := range [][3]string{
		{"2026-05-17T22:59:00Z", "twist", "done"},     // 23:59 on the Sunday before: too old
		{"2026-05-17T23:00:00Z", "twist", "done"},     // midnight on the Monday
		{"2026-07-07T23:30:00Z", "chin-tuck", "done"}, // already the 8th here
		{"2026-07-08T08:00:00Z", "drink", "done"},
		{"2026-07-08T08:10:00Z", "posture", "done"},
		{"2026-07-08T08:20:00Z", "my-own", "done"},
		{"2026-07-08T08:30:00Z", "twist", "snoozed"},
	} {
		log += fmt.Sprintf("{\"ts\":%q,\"exercise\":%q,\"outcome\":%q}\n", l[0], l[1], l[2])
	}
	if err := os.WriteFile(s.logPath(), []byte(log), 0o644); err != nil {
		t.Fatal(err)
	}
	d := s.Days(now)
	if len(d) != 2 || d[0].Date != "2026-05-18" || d[0].Stretches != 1 || d[0].Areas["Back"] != 1 {
		t.Fatalf("%+v", d)
	}
	if x := d[1]; x.Date != "2026-07-08" || x.Stretches != 2 || x.Drinks != 1 || x.Postures != 1 || x.Areas["Neck"] != 1 || x.Areas["Other"] != 1 {
		t.Fatalf("%+v", x)
	}
}
