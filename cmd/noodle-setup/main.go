//go:build windows

// NoodleSetup.exe: a one-file installer for Noodle on Windows. It carries noodle.exe inside itself,
// installs per user (no admin rights), and registers an uninstall entry under Settings > Apps.
//
//	NoodleSetup.exe               a step-by-step setup window that asks what you want
//	NoodleSetup.exe /S            silent: install with the usual defaults, open at login
//	  /KEEP                       ...an update: leave settings, start-up choice and hooks as they are
//	  /HOOKS                      ...and also connect Claude Code (optional, off by default)
//	  /NOSTARTUP                  ...but don't open at login
//	  /D=C:\path                  install into this folder (Noodle gets its own subfolder there)
//	  /EDGE                       show the setup window in Edge instead of WebView2
//	  /CLASSIC                    plain dialog boxes instead of the setup window
package main

import (
	_ "embed"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"noodle/internal/hooks"
	"noodle/internal/store"
	"noodle/internal/win"
)

//go:embed payload/noodle.exe
var payload []byte

var version = "0.7.0-dev"

const title = "Noodle Setup"

func main() {
	runtime.LockOSThread() // the shortcut code uses COM, which wants a fixed thread
	win.InitDPI()

	var silent, noStartup, withHooks, keep, classic, edge bool
	dirArg := ""
	for _, a := range os.Args[1:] {
		switch u := strings.ToUpper(a); {
		case u == "/S" || u == "-S" || u == "/SILENT":
			silent = true
		case u == "/HOOKS":
			withHooks = true
		case u == "/NOSTARTUP":
			noStartup = true
		case u == "/KEEP":
			keep = true
		case u == "/EDGE":
			edge = true
		case u == "/CLASSIC":
			classic = true
		case strings.HasPrefix(u, "/D="):
			dirArg = a[3:]
		}
	}
	if len(payload) < 1<<20 {
		win.Error(title, "This installer is incomplete (the Noodle program is missing from it). Please download it again.")
		os.Exit(1)
	}
	dir, err := normalizeDir(dirArg)
	if err != nil {
		if !silent {
			win.Error(title, err.Error())
		}
		os.Exit(1)
	}

	if silent {
		// Silent installs ask nothing. A fresh one uses the defaults; an update (/KEEP) changes nothing but the program.
		a := answers{
			InstallDir: dir, Keep: keep, WriteConf: false, AtLogin: !noStartup, StartMenu: true, Connect: withHooks, Updated: keep,
		}
		j := &job{}
		j.run(a)
		if snap := j.snapshot(); snap["error"] != "" {
			if keep { // the old version was closed for this: put it back rather than leave nothing running
				win.StartDetached(filepath.Join(dir, "noodle.exe"), "settings")
			}
			os.Exit(1)
		}
		return
	}

	if !classic {
		if pages := win.FindPages(setupViewDir(), edge, nil); pages.OK() {
			if err := wizard(pages); err == nil {
				return
			}
			// The window couldn't open: fall through to plain dialogs.
		}
	}
	classicInstall(dir, withHooks, noStartup)
}

// classicInstall is the no-frills path when there's no Edge or Chrome to draw the setup window in.
func classicInstall(dir string, withHooks, noStartup bool) {
	if !win.Confirm(title,
		"Install Noodle?\n\nNoodle pops up a quick desk stretch every so often (every 20 minutes to start with, and you can change that in its Settings).\n\n"+
			"It installs for you only, into:\n  "+dir+"\n\nIt does not touch your Claude Code settings.") {
		return
	}
	a := answers{InstallDir: dir, Connect: withHooks, StartMenu: true, AtLogin: !noStartup}
	a.AtLogin = !noStartup && win.Confirm(title, "Open Noodle when you sign in to Windows?")
	a.WriteConf, a.Mode, a.CooldownMinutes = true, "timer", 20
	d := store.DefaultConfig()
	a.Hold, a.Announce, a.Focus, a.Character = d.HoldDuringCalls, d.Announce, d.Focus, d.Character
	a.QuietStart, a.QuietEnd = d.QuietHours.Start, d.QuietHours.End
	a.WriteConf = false // classic mode doesn't touch an existing config

	if a.Connect { // the flag asks for it, but still show exactly what changes
		hs := hooks.Settings{Path: hooks.DefaultPath()}
		if p, err := hs.Plan(true, filepath.Join(dir, "noodle.exe")); err != nil || (p.Changed && !win.Confirm("Noodle Setup: connect to Claude Code",
			"Noodle gets told when Claude starts and stops working through two Claude Code hooks.\n\nThis is the change to "+hooks.Tilde(hs.Path)+":\n\n"+
				p.DiffText(24)+"\n\nYour current file is backed up first. Write the change?")) {
			a.Connect = false
		}
	}
	j := &job{}
	j.run(a)
	snap := j.snapshot()
	if e, _ := snap["error"].(string); e != "" {
		win.Error(title, e)
		os.Exit(1)
	}
	msg := "Noodle is installed and running.\n\nLook for the noodle icon by the clock. It may be under the ^ arrow until you drag it out.\n\n" +
		"It will remind you to stretch every 20 minutes. Change that from the icon: Settings."
	if _, err := win.FindBrowser(); err != nil {
		msg += "\n\nNote: Noodle shows its cards in Microsoft Edge or Google Chrome, and neither was found."
	}
	if n, _ := snap["note"].(string); n != "" {
		msg += "\n\n" + n
	}
	win.Info(title, msg)
}
