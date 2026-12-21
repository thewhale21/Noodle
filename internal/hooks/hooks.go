// Package hooks adds and removes Noodle's two Claude Code hooks in ~/.claude/settings.json.
//
// Same rules as the macOS app's ClaudeHooks.swift: adding is a no-op when our command is already under
// that event, removing takes out exactly our commands and drops a group, event, or `hooks` object only if
// that emptied it. Nothing else in the file changes, key order included.
//
// The hook command differs per platform. On Windows it runs the installed noodle.exe, which hands the
// event to the running tray app over localhost (and starts the app first if it isn't running).
package hooks

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Event/command pairs Noodle owns.
type Hook struct{ Event, Suffix string }

var Hooks = []Hook{
	{"UserPromptSubmit", " hook prompt"},
	{"Stop", " hook stop"},
}

// Command builds the hook command for an installed noodle.exe. Forward slashes need no JSON escaping and
// work in Git Bash (what Claude Code uses for hooks on Windows), cmd.exe and PowerShell alike. The path is
// left unquoted when it can be, because PowerShell can't run a quoted path without a leading `&`; it is
// only quoted when it has spaces or shell characters in it (for example a user name with a space).
func Command(exePath, suffix string) string {
	p := strings.ReplaceAll(exePath, `\`, "/")
	if strings.ContainsAny(p, " \t&()'^%;,$`!{}[]#~") {
		p = `"` + p + `"`
	}
	return p + suffix
}

// isOurs recognises a Noodle hook command whatever folder it was installed into, so a moved or
// reinstalled copy updates the old entry instead of leaving a dead one behind.
func isOurs(cmd string, h Hook) bool {
	l := strings.ToLower(cmd)
	return strings.HasSuffix(l, h.Suffix) && strings.Contains(l, "noodle.exe")
}

type Settings struct{ Path string }

// DefaultPath honours CLAUDE_SETTINGS, like the macOS scripts (handy for testing on a copy).
func DefaultPath() string {
	if p := os.Getenv("CLAUDE_SETTINGS"); p != "" {
		return p
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".claude", "settings.json")
}

// Tilde shortens a path under the home folder for display.
func Tilde(p string) string {
	home, _ := os.UserHomeDir()
	if home != "" && strings.HasPrefix(strings.ToLower(p), strings.ToLower(home)+string(os.PathSeparator)) {
		return "~" + p[len(home):]
	}
	return p
}

var ErrChangedOnDisk = errors.New("settings.json changed while this was open. Here's the change again.")

// Plan is one proposed edit: the file as it is now and as it would be.
type Plan struct {
	Old, New string
	Changed  bool
}

// Plan works out the edit for connecting (adding our hooks) or disconnecting, without writing anything.
// exe is the installed noodle.exe path the hook commands should run.
func (s Settings) Plan(connect bool, exe string) (Plan, error) {
	old := ""
	if b, err := os.ReadFile(s.Path); err == nil {
		old = string(b)
	} else if !os.IsNotExist(err) {
		return Plan{}, fmt.Errorf("Couldn't read %s.", Tilde(s.Path))
	}
	var root *value
	if strings.TrimSpace(old) == "" {
		root = obj()
	} else {
		root = parse(strings.TrimPrefix(old, "\ufeff"))
		if !root.isObject() {
			return Plan{}, fmt.Errorf("%s isn't a JSON object, so Noodle left it alone.", Tilde(s.Path))
		}
	}
	changed := false
	for _, h := range Hooks {
		var c bool
		var err error
		if connect {
			c, err = add(root, h, Command(exe, h.Suffix))
		} else {
			c, err = remove(root, h)
		}
		if err != nil {
			return Plan{}, err
		}
		changed = changed || c
	}
	nw := old
	if changed {
		nw = root.pretty(indentOf(old)) + "\n"
	}
	return Plan{Old: old, New: nw, Changed: changed}, nil
}

// IsConnected is true when both hooks are already there (with this exe path).
func (s Settings) IsConnected(exe string) (bool, error) {
	p, err := s.Plan(true, exe)
	return err == nil && !p.Changed, err
}

// HasAny is true when any Noodle hook is present, whatever folder it points at. Used to decide whether
// there is anything to remove.
func (s Settings) HasAny() bool {
	p, err := s.Plan(false, "")
	return err == nil && p.Changed
}

// Apply writes the plan after checking the file still matches what was previewed. The old file is backed
// up to settings.json.bak-<timestamp> (never overwriting a backup). Returns the backup path, if any.
func (s Settings) Apply(p Plan) (string, error) {
	if !p.Changed {
		return "", nil
	}
	cur := ""
	if b, err := os.ReadFile(s.Path); err == nil {
		cur = string(b)
	}
	if cur != p.Old {
		return "", ErrChangedOnDisk
	}
	target := s.Path
	if t, err := filepath.EvalSymlinks(s.Path); err == nil {
		target = t
	}
	backup := ""
	if _, err := os.Stat(target); err == nil {
		base := s.Path + ".bak-" + time.Now().Format("20060102-150405")
		bak, n := base, 1
		for {
			if _, err := os.Stat(bak); err != nil {
				break
			}
			bak = fmt.Sprintf("%s-%d", base, n)
			n++
		}
		if err := os.WriteFile(bak, []byte(p.Old), 0o600); err != nil {
			return "", err
		}
		backup = bak
	} else if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return "", err
	}
	tmp := target + ".noodle-tmp"
	if err := os.WriteFile(tmp, []byte(p.New), 0o644); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, target); err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	return backup, nil
}

// ---- The merge rules ----

func runs(group *value, match func(string) bool) bool {
	hs := group.get("hooks")
	if !hs.isArray() {
		return false
	}
	for _, h := range hs.items {
		if c := h.get("command"); c != nil && c.kind == kString && match(c.str) {
			return true
		}
	}
	return false
}

func shapeErr(key string) error {
	return fmt.Errorf("settings.json has a %q Noodle doesn't recognize, so it left the file alone.", key)
}

// add: a no-op when our exact command is already under the event; a stale Noodle command (different
// install folder) is updated in place; otherwise one {hooks:[{type,command}]} group is appended.
func add(root *value, h Hook, command string) (bool, error) {
	hooks := root.get("hooks")
	if !hooks.isNull() && !hooks.isObject() {
		return false, shapeErr("hooks")
	}
	groups := hooks.get(h.Event)
	if !groups.isNull() && !groups.isArray() {
		return false, shapeErr("hooks." + h.Event)
	}
	if groups.isArray() {
		for _, g := range groups.items {
			if runs(g, func(c string) bool { return c == command }) {
				return false, nil
			}
		}
		for _, g := range groups.items { // stale path: repoint it
			if runs(g, func(c string) bool { return isOurs(c, h) }) {
				for _, hk := range g.get("hooks").items {
					if c := hk.get("command"); c != nil && c.kind == kString && isOurs(c.str, h) {
						hk.set("command", str(command))
					}
				}
				return true, nil
			}
		}
	}
	ours := obj(pair{"hooks", arr(obj(pair{"type", str("command")}, pair{"command", str(command)}))})
	var list []*value
	if groups.isArray() {
		list = append(list, groups.items...)
	}
	hs := hooks
	if hooks.isNull() {
		hs = obj()
	}
	hs.set(h.Event, arr(append(list, ours)...))
	root.set("hooks", hs)
	return true, nil
}

// remove takes out our commands. Drops a group, the event array, or the hooks object only if that emptied it.
func remove(root *value, h Hook) (bool, error) {
	hs := root.get("hooks")
	if !hs.isObject() {
		return false, nil
	}
	gs := hs.get(h.Event)
	if !gs.isArray() {
		return false, nil
	}
	match := func(c string) bool { return isOurs(c, h) }
	found := false
	for _, g := range gs.items {
		if runs(g, match) {
			found = true
		}
	}
	if !found {
		return false, nil
	}
	var kept []*value
	for _, g := range gs.items {
		if !runs(g, match) {
			kept = append(kept, g)
			continue
		}
		var rest []*value
		for _, hk := range g.get("hooks").items {
			if c := hk.get("command"); c != nil && c.kind == kString && match(c.str) {
				continue
			}
			rest = append(rest, hk)
		}
		if len(rest) == 0 {
			continue
		}
		g.set("hooks", arr(rest...))
		kept = append(kept, g)
	}
	if len(kept) == 0 {
		hs.set(h.Event, nil)
	} else {
		hs.set(h.Event, arr(kept...))
	}
	if len(hs.pairs) == 0 {
		root.set("hooks", nil)
	}
	return true, nil
}

// Diff renders the plan as unified-diff-style lines: "+ text", "- text", "  text", with "…" between hunks.
func (p Plan) Diff(context int) []string {
	a, b := lines(p.Old), lines(p.New)
	// LCS table: settings files are small, so O(n*m) is fine.
	n, m := len(a), len(b)
	dp := make([][]int, n+1)
	for i := range dp {
		dp[i] = make([]int, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if a[i] == b[j] {
				dp[i][j] = dp[i+1][j+1] + 1
			} else if dp[i+1][j] >= dp[i][j+1] {
				dp[i][j] = dp[i+1][j]
			} else {
				dp[i][j] = dp[i][j+1]
			}
		}
	}
	type row struct{ op, text string }
	var rows []row
	i, j := 0, 0
	for i < n || j < m {
		switch {
		case i < n && j < m && a[i] == b[j]:
			rows = append(rows, row{" ", a[i]})
			i++
			j++
		case i < n && (j >= m || dp[i+1][j] >= dp[i][j+1]):
			rows = append(rows, row{"-", a[i]})
			i++
		default:
			rows = append(rows, row{"+", b[j]})
			j++
		}
	}
	near := make([]bool, len(rows))
	for k := range rows {
		for d := max(0, k-context); d <= min(len(rows)-1, k+context); d++ {
			if rows[d].op != " " {
				near[k] = true
				break
			}
		}
	}
	var out []string
	for k, r := range rows {
		if near[k] {
			out = append(out, r.op+" "+r.text)
		} else if len(out) == 0 || out[len(out)-1] != "…" {
			out = append(out, "…")
		}
	}
	return out
}

func lines(s string) []string {
	l := strings.Split(s, "\n")
	if len(l) > 0 && l[len(l)-1] == "" {
		l = l[:len(l)-1]
	}
	return l
}

// DiffText renders the plan's diff for a confirmation box, trimmed to maxLines and a sensible width.
func (p Plan) DiffText(maxLines int) string {
	d := p.Diff(2)
	more := 0
	if len(d) > maxLines {
		more = len(d) - maxLines
		d = d[:maxLines]
	}
	for i, l := range d {
		if r := []rune(l); len(r) > 90 {
			d[i] = string(r[:87]) + "…"
		}
	}
	out := strings.Join(d, "\n")
	if more > 0 {
		out += fmt.Sprintf("\n… (%d more lines)", more)
	}
	return out
}
