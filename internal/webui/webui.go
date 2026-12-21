// Package webui serves a small local web app (the settings window and the installer wizard) on
// 127.0.0.1 and gives its page a JSON API into the program. The page is shown in an Edge or Chrome
// app window, the same way the stretch card is.
//
// Safety: the page carries a random token that every API call must send in a custom header, which a
// web page on another origin can't do without a preflight this server never answers; and requests
// addressed to any host name other than the loopback address are refused (DNS rebinding).
package webui

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"path"
	"strings"
	"sync"
	"time"
)

const TokenHeader = "X-Noodle-Token"

// Handler runs one API call. Return any JSON-encodable value, or an error that the page shows.
type Handler func(body json.RawMessage) (any, error)

type Server struct {
	res   fs.FS
	page  string
	title string
	icon  []byte

	token string
	addr  string
	ln    net.Listener
	srv   *http.Server

	mu       sync.Mutex
	handlers map[string]Handler
}

// New serves resources/ui/<page> at "/", with {{TITLE}} and {{TOKEN}} filled in.
func New(res fs.FS, page, title string, icon []byte) *Server {
	b := make([]byte, 16)
	rand.Read(b)
	return &Server{res: res, page: page, title: title, icon: icon, token: hex.EncodeToString(b), handlers: map[string]Handler{}}
}

func (s *Server) Handle(name string, h Handler) {
	s.mu.Lock()
	s.handlers[name] = h
	s.mu.Unlock()
}

// Start listens on a free loopback port and returns the page's URL.
func (s *Server) Start() (string, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	return s.Serve(ln), nil
}

// Serve is Start on a listener you made (tests, previews).
func (s *Server) Serve(ln net.Listener) string {
	s.ln = ln
	s.addr = ln.Addr().String()
	mux := http.NewServeMux()
	mux.HandleFunc("/", s.index)
	mux.HandleFunc("/ui/", s.static("ui/", "/ui/"))
	mux.HandleFunc("/figures/", s.static("figures/", "/figures/"))
	mux.HandleFunc("/favicon.ico", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/x-icon")
		w.Header().Set("Cache-Control", "max-age=3600")
		w.Write(s.icon)
	})
	mux.HandleFunc("/api/", s.api)
	s.srv = &http.Server{Handler: s.guard(mux), ReadHeaderTimeout: 5 * time.Second}
	go s.srv.Serve(ln)
	return "http://" + s.addr + "/"
}

func (s *Server) Close() {
	if s.srv != nil {
		s.srv.Close()
	}
}

func (s *Server) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != s.addr {
			http.Error(w, "bad host", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) index(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	b, err := fs.ReadFile(s.res, "ui/"+s.page)
	if err != nil {
		http.Error(w, "missing page", http.StatusInternalServerError)
		return
	}
	html := strings.NewReplacer("{{TITLE}}", s.title, "{{TOKEN}}", s.token).Replace(string(b))
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	io.WriteString(w, html)
}

var types = map[string]string{
	".css": "text/css; charset=utf-8", ".js": "text/javascript; charset=utf-8",
	".svg": "image/svg+xml", ".png": "image/png", ".json": "application/json",
}

func (s *Server) static(dir, prefix string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		name := path.Clean(strings.TrimPrefix(r.URL.Path, prefix))
		if name == "." || strings.HasPrefix(name, "..") || strings.Contains(name, "\\") {
			http.NotFound(w, r)
			return
		}
		b, err := fs.ReadFile(s.res, dir+name)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		if t, ok := types[strings.ToLower(path.Ext(name))]; ok {
			w.Header().Set("Content-Type", t)
		} else {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-cache")
		w.Write(b)
	}
}

type reply struct {
	OK    bool   `json:"ok"`
	Data  any    `json:"data,omitempty"`
	Error string `json:"error,omitempty"`
}

func (s *Server) api(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || r.Header.Get(TokenHeader) != s.token {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	name := strings.TrimPrefix(r.URL.Path, "/api/")
	s.mu.Lock()
	h := s.handlers[name]
	s.mu.Unlock()
	if h == nil {
		http.NotFound(w, r)
		return
	}
	body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if len(body) == 0 {
		body = []byte("{}")
	}
	out := reply{OK: true}
	func() {
		defer func() {
			if p := recover(); p != nil {
				out = reply{Error: fmt.Sprint("internal error: ", p)}
			}
		}()
		data, err := h(body)
		if err != nil {
			out = reply{Error: err.Error()}
		} else {
			out.Data = data
		}
	}()
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(out)
}
