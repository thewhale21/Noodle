package hooks

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const exe = `C:\Users\Matt\AppData\Local\Programs\Noodle\noodle.exe`

// Same filters as scripts/_hooks.sh in the macOS project.
const jqMerge = `
def add($ev; $cmd):
  if any(.hooks[$ev][]?; any(.hooks[]?; (.command? // null) == $cmd)) then .
  else .hooks[$ev] = ((.hooks[$ev] // []) + [{hooks: [{type: "command", command: $cmd}]}]) end;
add("UserPromptSubmit"; $p) | add("Stop"; $s)`

const jqUnmerge = `
def rm($ev; $cmd):
  def ours: (.hooks | type) == "array" and any(.hooks[]; (.command? // null) == $cmd);
  if (.hooks | type) == "object" and (.hooks[$ev] | type) == "array" and any(.hooks[$ev][]; ours) then
    .hooks[$ev] |= map(if ours then (.hooks |= map(select((.command? // null) != $cmd))) | select(.hooks | length > 0) else . end)
    | if (.hooks[$ev] | length) == 0 then del(.hooks[$ev]) else . end
    | if (.hooks | length) == 0 then del(.hooks) else . end
  else . end;
rm("UserPromptSubmit"; $p) | rm("Stop"; $s)`

var cases = map[string]string{
	"empty":      ``,
	"object":     "{}\n",
	"other keys": "{\n  \"model\": \"opus\",\n  \"permissions\": {\n    \"allow\": [\n      \"Bash(ls)\"\n    ]\n  }\n}\n",
	"other hooks": `{
  "hooks": {
    "PreToolUse": [
      {
        "matcher": "Bash",
        "hooks": [
          {
            "type": "command",
            "command": "echo hi"
          }
        ]
      }
    ]
  },
  "theme": "dark"
}
`,
	"stop has others": `{
  "hooks": {
    "Stop": [
      {
        "hooks": [
          {
            "type": "command",
            "command": "afplay done.wav"
          }
        ]
      }
    ]
  }
}
`,
	"empty hooks": "{\n  \"hooks\": {}\n}\n",
	"numbers":     "{\n  \"timeout\": 1.50,\n  \"big\": 12345678901234567890\n}\n",
}

func jq(t *testing.T, filter, in string, indent int) string {
	t.Helper()
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("jq not installed")
	}
	if strings.TrimSpace(in) == "" {
		in = "{}"
	}
	cmd := exec.Command("jq", "--indent", "2", "--arg", "p", Command(exe, Hooks[0].Suffix), "--arg", "s", Command(exe, Hooks[1].Suffix), filter)
	cmd.Stdin = strings.NewReader(in)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("jq failed: %v", err)
	}
	return string(out)
}

func plan(t *testing.T, content string, connect bool) Plan {
	t.Helper()
	dir := t.TempDir()
	p := filepath.Join(dir, "settings.json")
	if content != "" {
		os.WriteFile(p, []byte(content), 0o644)
	}
	pl, err := Settings{Path: p}.Plan(connect, exe)
	if err != nil {
		t.Fatal(err)
	}
	return pl
}

func TestAddMatchesJq(t *testing.T) {
	for name, in := range cases {
		t.Run(name, func(t *testing.T) {
			got := plan(t, in, true)
			want := jq(t, jqMerge, in, 2)
			if !got.Changed {
				t.Fatal("expected a change")
			}
			if got.New != want {
				t.Fatalf("differs from jq\n--- got\n%s\n--- want\n%s", got.New, want)
			}
		})
	}
}

func TestRemoveMatchesJqAndRoundTrips(t *testing.T) {
	for name, in := range cases {
		t.Run(name, func(t *testing.T) {
			added := jq(t, jqMerge, in, 2)
			got := plan(t, added, false)
			want := jq(t, jqUnmerge, added, 2)
			if got.New != want {
				t.Fatalf("remove differs from jq\n--- got\n%s\n--- want\n%s", got.New, want)
			}
			if name == "empty hooks" {
				return // by design: a hooks object that removal empties is dropped, same as the jq version
			}
			// Removing what we added gives back the same JSON content as before adding.
			base := jq(t, `.`, in, 2)
			if got.New != base {
				t.Fatalf("round trip changed the file\n--- got\n%s\n--- want\n%s", got.New, base)
			}
		})
	}
}

func TestAddTwiceIsNoop(t *testing.T) {
	dir := t.TempDir()
	s := Settings{Path: filepath.Join(dir, "settings.json")}
	p, _ := s.Plan(true, exe)
	if _, err := s.Apply(p); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.IsConnected(exe); err != nil || !ok {
		t.Fatalf("expected connected, got %v %v", ok, err)
	}
	p2, _ := s.Plan(true, exe)
	if p2.Changed {
		t.Fatal("second add should change nothing")
	}
}

func TestStalePathIsRepointed(t *testing.T) {
	dir := t.TempDir()
	s := Settings{Path: filepath.Join(dir, "settings.json")}
	old := `C:\Users\Matt\Downloads\Noodle\noodle.exe`
	p, _ := s.Plan(true, old)
	s.Apply(p)
	p2, err := s.Plan(true, exe)
	if err != nil || !p2.Changed {
		t.Fatalf("expected a repoint, got %v changed=%v", err, p2.Changed)
	}
	if strings.Count(p2.New, "noodle.exe") != 2 || strings.Contains(p2.New, "Downloads") {
		t.Fatalf("stale path not replaced:\n%s", p2.New)
	}
	// Removal works whichever folder the hooks point at.
	s.Apply(p2)
	p3, _ := s.Plan(false, "")
	if !p3.Changed || strings.Contains(p3.New, "noodle") {
		t.Fatalf("remove should take both out:\n%s", p3.New)
	}
}

func TestPreservesIndentAndForeignHooks(t *testing.T) {
	in := "{\n\t\"hooks\": {\n\t\t\"Stop\": [\n\t\t\t{\n\t\t\t\t\"hooks\": [\n\t\t\t\t\t{\n\t\t\t\t\t\t\"type\": \"command\",\n\t\t\t\t\t\t\"command\": \"mine\"\n\t\t\t\t\t}\n\t\t\t\t]\n\t\t\t}\n\t\t]\n\t}\n}\n"
	got := plan(t, in, true)
	if !strings.Contains(got.New, "\n\t\t\"UserPromptSubmit\"") {
		t.Fatalf("tab indent not kept:\n%s", got.New)
	}
	if !strings.Contains(got.New, `"command": "mine"`) {
		t.Fatal("foreign hook lost")
	}
	back := plan(t, got.New, false)
	if back.New != in {
		t.Fatalf("round trip with tabs changed the file:\n%q\n%q", back.New, in)
	}
}

func TestLeavesBadFilesAlone(t *testing.T) {
	for _, in := range []string{`[1,2]`, `{"hooks": []}`, `{"hooks": {"Stop": {}}}`, `{not json`} {
		dir := t.TempDir()
		p := filepath.Join(dir, "settings.json")
		os.WriteFile(p, []byte(in), 0o644)
		if _, err := (Settings{Path: p}).Plan(true, exe); err == nil {
			t.Errorf("%q: expected an error", in)
		}
	}
}

func TestApplyBacksUpAndDetectsChange(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "settings.json")
	os.WriteFile(p, []byte("{\n  \"a\": 1\n}\n"), 0o644)
	s := Settings{Path: p}
	pl, _ := s.Plan(true, exe)
	os.WriteFile(p, []byte("{\n  \"a\": 2\n}\n"), 0o644) // edited after the preview
	if _, err := s.Apply(pl); err != ErrChangedOnDisk {
		t.Fatalf("expected ErrChangedOnDisk, got %v", err)
	}
	pl, _ = s.Plan(true, exe)
	bak, err := s.Apply(pl)
	if err != nil || bak == "" {
		t.Fatalf("apply: %v %q", err, bak)
	}
	if b, _ := os.ReadFile(bak); string(b) != "{\n  \"a\": 2\n}\n" {
		t.Fatalf("backup content wrong: %q", b)
	}
}

func TestDiffShowsOnlyOurLines(t *testing.T) {
	pl := plan(t, "{\n  \"model\": \"x\"\n}\n", true)
	d := pl.Diff(3)
	adds := 0
	for _, l := range d {
		if strings.HasPrefix(l, "- ") {
			// the closing line of "model" gains a comma, that's the only removal allowed
			if !strings.Contains(l, `"model": "x"`) {
				t.Errorf("unexpected removal %q", l)
			}
		}
		if strings.HasPrefix(l, "+ ") {
			adds++
		}
	}
	if adds < 10 {
		t.Fatalf("expected the hook lines to show as additions, got %d:\n%s", adds, strings.Join(d, "\n"))
	}
}

func TestCommandQuotingOnlyWhenNeeded(t *testing.T) {
	cases := map[string]string{
		`C:\Users\Matt\AppData\Local\Programs\Noodle\noodle.exe`:     `C:/Users/Matt/AppData/Local/Programs/Noodle/noodle.exe hook prompt`,
		`C:\Users\Mary Ann\AppData\Local\Programs\Noodle\noodle.exe`: `"C:/Users/Mary Ann/AppData/Local/Programs/Noodle/noodle.exe" hook prompt`,
	}
	for in, want := range cases {
		if got := Command(in, " hook prompt"); got != want {
			t.Errorf("Command(%q) = %q, want %q", in, got, want)
		}
		// whichever form, remove still recognises it
		if !isOurs(want, Hooks[0]) {
			t.Errorf("isOurs(%q) = false", want)
		}
	}
}
