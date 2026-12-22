//go:build windows

package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	"noodle/internal/assets"
	"noodle/internal/hooks"
	"noodle/internal/store"
	"noodle/internal/webui"
	"noodle/internal/win"
)

// wizard shows the install steps as a web page in a window and does the install the page asks for.
func wizard(view *win.WebView) error {
	j := &job{}
	srv := webui.New(assets.Resources(), "setup.html", "Noodle Setup", assets.Icon)
	closeCh := make(chan struct{}, 1)
	finish := func() {
		select {
		case closeCh <- struct{}{}:
		default:
		}
	}
	var openSettings atomic.Bool // once this window has gone

	srv.Handle("init", func(json.RawMessage) (any, error) {
		dir := defaultInstallDir()
		_, statErr := os.Stat(filepath.Join(dir, "noodle.exe"))
		exe := filepath.Join(dir, "noodle.exe")
		connected, _ := hooks.Settings{Path: hooks.DefaultPath()}.IsConnected(exe)
		var casts []map[string]string
		for _, k := range store.Casts {
			casts = append(casts, map[string]string{"id": string(k), "name": k.Name(), "fullName": k.FullName()})
		}
		return map[string]any{
			"version": version, "installDir": dir, "existing": statErr == nil, "config": existingConfig(),
			"casts": casts, "hookPath": hooks.Tilde(hooks.DefaultPath()), "connected": connected,
		}, nil
	})
	srv.Handle("hookplan", func(body json.RawMessage) (any, error) {
		var in struct {
			InstallDir string `json:"installDir"`
		}
		json.Unmarshal(body, &in)
		dir, err := normalizeDir(in.InstallDir)
		if err != nil {
			return nil, err
		}
		s := hooks.Settings{Path: hooks.DefaultPath()}
		p, err := s.Plan(true, filepath.Join(dir, "noodle.exe"))
		if err != nil {
			return nil, err
		}
		return map[string]any{"changed": p.Changed, "diff": p.DiffText(24), "path": hooks.Tilde(s.Path)}, nil
	})
	srv.Handle("install", func(body json.RawMessage) (any, error) {
		if j.isRunning() {
			return nil, errors.New("already installing")
		}
		a := answers{WriteConf: true, Onboarded: true}
		if err := json.Unmarshal(body, &a); err != nil {
			return nil, err
		}
		d, err := normalizeDir(a.InstallDir)
		if err != nil {
			return nil, err
		}
		lastDir = d
		j.mu.Lock()
		j.steps, j.done, j.err = plan(a), false, ""
		j.mu.Unlock()
		go j.run(a)
		return map[string]any{}, nil
	})
	srv.Handle("progress", func(json.RawMessage) (any, error) { return j.snapshot(), nil })
	srv.Handle("launch", func(body json.RawMessage) (any, error) {
		var in struct{ What string }
		json.Unmarshal(body, &in)
		a := answersDir()
		exe := filepath.Join(a, "noodle.exe")
		switch in.What {
		case "settings": // this window makes way for it
			openSettings.Store(true)
			win.LetOthersComeForward() // while we're still the window in front and can say so
			finish()
			return map[string]any{}, nil
		case "show", "intro":
			return map[string]any{}, win.StartDetached(exe, in.What)
		}
		return nil, errors.New("unknown")
	})
	srv.Handle("finish", func(json.RawMessage) (any, error) {
		finish()
		return map[string]any{}, nil
	})

	url, err := srv.Start()
	if err != nil {
		return err
	}
	defer srv.Close()
	w, err := view.OpenApp(url, "Noodle Setup", 760, 560)
	if err != nil {
		return err
	}
	go func() { <-closeCh; w.Close() }()
	w.Wait()
	for i := 0; i < 120 && j.isRunning(); i++ { // closed mid-install: let it finish rather than leave half a Noodle
		time.Sleep(500 * time.Millisecond)
	}
	clean := func(tries int) bool { // the browser lets go of its files a moment after the window closes
		for i := 0; i < tries; i++ {
			if os.RemoveAll(setupViewDir()) == nil {
				return true
			}
			time.Sleep(250 * time.Millisecond)
		}
		return false
	}
	gone := clean(4)
	if openSettings.Load() {
		if err := win.StartDetached(filepath.Join(answersDir(), "noodle.exe"), "settings"); err != nil {
			win.Error(title, "Noodle is installed, but its settings couldn't be opened:\n\n"+err.Error())
		}
	}
	if !gone {
		clean(8)
	}
	return nil
}

// answersDir is where the last install went (the page can't change it after Install is pressed).
var lastDir = ""

func answersDir() string {
	if lastDir != "" {
		return lastDir
	}
	return defaultInstallDir()
}

// setupViewDir is where the setup window's browser keeps its files while it is open.
func setupViewDir() string { return filepath.Join(os.TempDir(), "noodle-setup-view") }
