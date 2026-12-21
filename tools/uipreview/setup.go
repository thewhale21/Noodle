package main

import (
	"encoding/json"
	"os"

	"noodle/internal/store"
	"noodle/internal/webui"
)

// registerSetup fakes the installer's side of the wizard, so the page can be looked at anywhere.
func registerSetup(srv *webui.Server, st *store.Store, dir string) {
	var casts []map[string]string
	for _, k := range store.Casts {
		casts = append(casts, map[string]string{"id": string(k), "name": k.Name(), "fullName": k.FullName()})
	}
	srv.Handle("init", func(json.RawMessage) (any, error) {
		return map[string]any{
			"version": "0.3.0", "installDir": `C:\Users\Matthew\AppData\Local\Programs\Noodle`, "existing": os.Getenv("EXISTING") == "1",
			"config": st.Config(), "casts": casts, "hookPath": "~\\.claude\\settings.json", "connected": false,
		}, nil
	})
	srv.Handle("hookplan", func(json.RawMessage) (any, error) {
		return map[string]any{"changed": true, "path": "~\\.claude\\settings.json", "diff": "  {\n    \"hooks\": {\n+     \"UserPromptSubmit\": [ …noodle.exe hook prompt… ],\n+     \"Stop\": [ …noodle.exe hook stop… ]\n    }\n  }"}, nil
	})
	n := 0
	srv.Handle("install", func(json.RawMessage) (any, error) { n = 0; return map[string]any{}, nil })
	srv.Handle("progress", func(json.RawMessage) (any, error) {
		n++
		labels := []string{"Closing any running Noodle", "Copying Noodle", "Saving your choices", "Linking Claude Code", "Start menu and sign-in", "Starting Noodle"}
		var steps []map[string]string
		for i, l := range labels {
			s := "pending"
			if i < n {
				s = "done"
			} else if i == n {
				s = "active"
			}
			steps = append(steps, map[string]string{"id": l, "label": l, "state": s})
		}
		return map[string]any{"steps": steps, "done": n > len(labels)}, nil
	})
	srv.Handle("launch", func(json.RawMessage) (any, error) { return map[string]any{}, nil })
	srv.Handle("finish", func(json.RawMessage) (any, error) { return map[string]any{}, nil })
}
