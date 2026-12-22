// Package cardsrv serves card.html on 127.0.0.1 and bridges it to the app.
//
// On macOS the card page talks to Swift through webkit.messageHandlers.posture. Here the page is loaded
// in a browser window instead, so a tiny shim injected into the page provides the same
// webkit.messageHandlers.posture.postMessage(...) API over HTTP (page -> app) and a Server-Sent Events
// stream carries JavaScript to run (app -> page: window.showCard(...), window.leave(...), ...).
//
// The same listener receives the hook events ("prompt", "stop", ...) posted by `noodle.exe hook <event>`.
package cardsrv

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
)

const DefaultAddr = "127.0.0.1:47653"

// EventHeader marks a hook-client request. A cross-origin web page can't send a custom header without a
// preflight, which this server never answers, so only local programs can post events.
const EventHeader = "X-Noodle-Event"

type Server struct {
	OnAction func(msg map[string]any) // page -> app
	OnEvent  func(name string)        // hook client -> app

	addr string
	card []byte
	ln   net.Listener
	srv  *http.Server

	mu      sync.Mutex
	token   string
	title   string
	clients map[chan string]struct{}
	pending []string
	ready   chan struct{} // closed when a page connects to the event stream
}

func New(resources fs.FS, addr string) (*Server, error) {
	card, err := fs.ReadFile(resources, "card.html")
	if err != nil {
		return nil, err
	}
	s := &Server{addr: addr, card: card, clients: map[chan string]struct{}{}, ready: make(chan struct{})}
	mux := http.NewServeMux()
	mux.HandleFunc("/", s.page)
	mux.HandleFunc("/events", s.events)
	mux.HandleFunc("/act", s.act)
	mux.HandleFunc("/event/", s.event)
	mux.HandleFunc("/ping", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "noodle") })
	s.srv = &http.Server{Handler: s.guard(mux), ReadHeaderTimeout: 5 * time.Second}
	return s, nil
}

func (s *Server) Start() error {
	ln, err := net.Listen("tcp", s.addr)
	if err != nil {
		return err
	}
	s.ln = ln
	go s.srv.Serve(ln)
	return nil
}

func (s *Server) Close() {
	s.srv.Close()
	if s.ln != nil {
		s.ln.Close() // in case Serve hadn't got going yet
	}
}

// guard only answers requests addressed to the loopback host name we listen on, which stops DNS-rebinding
// pages from reaching it under another name.
func (s *Server) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != s.addr && r.Host != "localhost:"+s.addr[strings.LastIndex(s.addr, ":")+1:] {
			http.Error(w, "bad host", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// NewSession starts a fresh page session: a new token (so a stale window can't talk to us), an empty queue,
// and a window title to find the browser window by. Returns the URL to open.
func (s *Server) NewSession(title string) string {
	b := make([]byte, 12)
	rand.Read(b)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.token = hex.EncodeToString(b)
	s.title = title
	s.pending = nil
	s.ready = make(chan struct{})
	for c := range s.clients {
		close(c)
		delete(s.clients, c)
	}
	return "http://" + s.addr + "/"
}

// Connected is closed once a page has opened the event stream for the current session.
func (s *Server) Connected() <-chan struct{} { s.mu.Lock(); defer s.mu.Unlock(); return s.ready }

// Push queues JavaScript for the page to run. Before the page connects it waits and is delivered in order.
func (s *Server) Push(js string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.clients) == 0 {
		s.pending = append(s.pending, js)
		return
	}
	for c := range s.clients {
		select {
		case c <- js:
		default: // a stuck page loses messages rather than blocking the app
		}
	}
}

var titleRe = regexp.MustCompile(`(?is)<title>.*?</title>`)

const shim = `<script>
(function () {
  var T = "%s";
  function post(m) {
    try { fetch("/act?t=" + T, { method: "POST", headers: { "Content-Type": "text/plain" }, body: JSON.stringify(m), keepalive: true }); } catch (e) {}
  }
  window.webkit = { messageHandlers: { posture: { postMessage: function (m) { post(typeof m === "string" ? { action: m } : m); } } } };
  function connect() {
    var es = new EventSource("/events?t=" + T);
    es.onmessage = function (e) {
      try { (0, eval)(JSON.parse(e.data)); } catch (err) { post({ action: "js-error", message: String(err) }); }
    };
  }
  if (document.readyState === "loading") document.addEventListener("DOMContentLoaded", connect); else connect();
})();
</script>
<style>
  /* Windows has no San Francisco; use the system UI font. */
  html, body { background: var(--bg) !important; }
  body { font-family: "Segoe UI Variable Text", "Segoe UI", system-ui, sans-serif !important; -webkit-font-smoothing: auto !important; }
</style>`

func (s *Server) page(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" && r.URL.Path != "/card.html" {
		http.NotFound(w, r)
		return
	}
	s.mu.Lock()
	token, title := s.token, s.title
	s.mu.Unlock()
	if token == "" {
		http.Error(w, "no card session", http.StatusServiceUnavailable)
		return
	}
	html := string(s.card)
	html = titleRe.ReplaceAllString(html, "")
	inject := "<title>" + title + "</title>" + fmt.Sprintf(shim, token)
	if i := strings.Index(strings.ToLower(html), "<head>"); i >= 0 {
		html = html[:i+6] + inject + html[i+6:]
	} else {
		html = inject + html
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	io.WriteString(w, html)
}

func (s *Server) authed(r *http.Request) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.token != "" && r.URL.Query().Get("t") == s.token
}

func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	if !s.authed(r) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	fl, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "no streaming", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	ch := make(chan string, 64)
	s.mu.Lock()
	for _, js := range s.pending {
		ch <- js
	}
	s.pending = nil
	s.clients[ch] = struct{}{}
	select {
	case <-s.ready:
	default:
		close(s.ready)
	}
	s.mu.Unlock()
	fmt.Fprint(w, ": hi\n\n")
	fl.Flush()
	defer func() {
		s.mu.Lock()
		if _, ok := s.clients[ch]; ok {
			delete(s.clients, ch)
		}
		s.mu.Unlock()
	}()
	tick := time.NewTicker(15 * time.Second)
	defer tick.Stop()
	for {
		select {
		case js, ok := <-ch:
			if !ok {
				return
			}
			data, _ := json.Marshal(js)
			fmt.Fprintf(w, "data: %s\n\n", data)
			fl.Flush()
		case <-tick.C:
			fmt.Fprint(w, ": keepalive\n\n")
			fl.Flush()
		case <-r.Context().Done():
			return
		}
	}
}

func (s *Server) act(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || !s.authed(r) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<16))
	var msg map[string]any
	if json.Unmarshal(body, &msg) == nil && s.OnAction != nil {
		go s.OnAction(msg)
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) event(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || r.Header.Get(EventHeader) != "1" {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	name := strings.ToLower(strings.TrimPrefix(r.URL.Path, "/event/"))
	if name == "" || len(name) > 32 {
		http.Error(w, "bad event", http.StatusBadRequest)
		return
	}
	if s.OnEvent != nil {
		go s.OnEvent(name)
	}
	w.WriteHeader(http.StatusNoContent)
}

// SendEvent is the client side, used by `noodle.exe hook <event>`. It reports whether a running Noodle took it.
func SendEvent(addr, name string, timeout time.Duration) bool {
	c := &http.Client{Timeout: timeout}
	req, err := http.NewRequest(http.MethodPost, "http://"+addr+"/event/"+name, nil)
	if err != nil {
		return false
	}
	req.Header.Set(EventHeader, "1")
	resp, err := c.Do(req)
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode == http.StatusNoContent
}
