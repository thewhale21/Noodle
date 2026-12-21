package webui

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/fstest"
)

func start(t *testing.T) (*Server, string) {
	t.Helper()
	res := fstest.MapFS{
		"ui/p.html":                 {Data: []byte("<title>{{TITLE}}</title><script>T='{{TOKEN}}'</script>")},
		"ui/theme.css":              {Data: []byte("a{}")},
		"figures/rigatoni/idle.svg": {Data: []byte("<svg/>")},
		"secret.txt":                {Data: []byte("no")},
	}
	s := New(res, "p.html", "Hi", []byte("ICO"))
	s.Handle("echo", func(b json.RawMessage) (any, error) { return map[string]any{"got": string(b)}, nil })
	s.Handle("fail", func(json.RawMessage) (any, error) { return nil, errors.New("nope") })
	s.Handle("boom", func(json.RawMessage) (any, error) { panic("x") })
	u, err := s.Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s, u
}

func do(t *testing.T, method, url, token, host string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(method, url, strings.NewReader(`{"a":1}`))
	if token != "" {
		req.Header.Set(TokenHeader, token)
	}
	if host != "" {
		req.Host = host
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestServe(t *testing.T) {
	s, u := start(t)
	if c, b := do(t, "GET", u, "", ""); c != 200 || !strings.Contains(b, "<title>Hi</title>") || !strings.Contains(b, s.token) {
		t.Fatalf("index: %d %s", c, b)
	}
	if c, _ := do(t, "GET", u+"ui/theme.css", "", ""); c != 200 {
		t.Fatal("css")
	}
	if c, _ := do(t, "GET", u+"figures/rigatoni/idle.svg", "", ""); c != 200 {
		t.Fatal("figure")
	}
	for _, p := range []string{"ui/../secret.txt", "ui/%2e%2e/secret.txt", "figures/../secret.txt"} {
		if c, _ := do(t, "GET", u+p, "", ""); c == 200 {
			t.Fatalf("%s escaped", p)
		}
	}
}

func TestAPI(t *testing.T) {
	s, u := start(t)
	if c, _ := do(t, "POST", u+"api/echo", "", ""); c != 403 {
		t.Fatal("no token must be refused")
	}
	if c, _ := do(t, "POST", u+"api/echo", "wrong", ""); c != 403 {
		t.Fatal("bad token must be refused")
	}
	if c, _ := do(t, "GET", u+"api/echo", s.token, ""); c != 403 {
		t.Fatal("GET must be refused")
	}
	if c, b := do(t, "POST", u+"api/echo", s.token, ""); c != 200 || !strings.Contains(b, `"ok":true`) || !strings.Contains(b, "got") {
		t.Fatalf("echo: %d %s", c, b)
	}
	if _, b := do(t, "POST", u+"api/fail", s.token, ""); !strings.Contains(b, `"error":"nope"`) {
		t.Fatalf("fail: %s", b)
	}
	if _, b := do(t, "POST", u+"api/boom", s.token, ""); !strings.Contains(b, "internal error") {
		t.Fatalf("panic should be reported: %s", b)
	}
	if c, _ := do(t, "POST", u+"api/missing", s.token, ""); c != 404 {
		t.Fatal("unknown call")
	}
}

func TestRebindingRefused(t *testing.T) {
	s, u := start(t)
	if c, _ := do(t, "POST", u+"api/echo", s.token, "evil.example.com"); c != 403 {
		t.Fatal("foreign host name must be refused")
	}
}
