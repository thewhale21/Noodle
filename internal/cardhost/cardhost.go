// Package cardhost implements engine.Card on top of a browser window: it owns the show/hide life cycle,
// translates what the card page reports into engine actions, and keeps the window sized to the card.
// Everything platform-specific (opening, sizing and closing the actual window) sits behind Window.
package cardhost

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"noodle/internal/cardsrv"
)

// Geometry says where the card window goes and how big its page area is, in CSS pixels (DIPs).
type Geometry struct {
	Position    string  // top-right, top-left, bottom-right, bottom-left
	Inset       float64 // distance from the screen corner
	AnchorTop   bool    // top corners keep the top edge fixed when the card grows; bottom corners keep the bottom
	AnchorRight bool
	W, H        float64 // page area, card plus its transparent margin
	Pad         float64 // the transparent margin around the card, so a window can be clipped to just the card
	Radius      float64 // the card's corner radius
}

// Window is one browser window showing the card page.
type Window interface {
	// Open starts a window at url whose page title is `title`, and returns once it exists, is placed
	// at its corner, and is on screen. Called off the caller's goroutine.
	Open(url, title string, g Geometry) error
	// Fit resizes the window so its page area is g.W x g.H, keeping the anchored edges where they are.
	Fit(g Geometry)
	// Alive is false once the window is gone, whoever closed it.
	Alive() bool
	// Close closes the window.
	Close()
}

type Host struct {
	Srv           *cardsrv.Server
	Win           Window
	OnAction      func(string) // engine.HandleAction
	Debug         func(string)
	AnimationsOff func() bool // Windows' "show animations" setting is off
	KeepWarm      func() bool // keep the browser window alive between cards, so the next one opens at once

	cardW, cardH, pad float64

	mu        sync.Mutex
	visible   bool // a card is up, from Show until Hide
	launching bool
	windowUp  bool
	parked    bool // the window is alive but out of sight, waiting for the next card
	gen       int
	pendingJS string
	geom      Geometry
	cardNow   float64 // current card height, grows when "How to" opens
}

const defaultRadius = 18 // the card's own, in card.html

// slidesIn is true for a window that opens out of sight and makes the card's entrance itself, in Unpark.
func (h *Host) slidesIn() bool {
	x, ok := h.Win.(interface{ SlidesIn() bool })
	return ok && x.SlidesIn()
}

// reveal brings the window forward, unless the card has gone or been replaced in the meantime.
func (h *Host) reveal(gen int) {
	time.Sleep(80 * time.Millisecond) // let the page draw the new card before it is shown
	h.mu.Lock()
	ok := h.gen == gen && h.visible
	g := h.geom
	g.H = h.cardNow + 2*h.pad // it may have grown already, with the steps open
	h.mu.Unlock()
	if x, can := h.Win.(interface{ Unpark(Geometry) }); can && ok {
		x.Unpark(g)
	}
}

var cardRe = regexp.MustCompile(`window\.CARD\s*=\s*\{\s*width:\s*([\d.]+)\s*,\s*height:\s*([\d.]+)\s*,\s*pad:\s*([\d.]+)`)

func New(res fs.FS, srv *cardsrv.Server, win Window) *Host {
	h := &Host{Srv: srv, Win: win, cardW: 340, cardH: 132, pad: 24, Debug: func(string) {}}
	// card.html says how big it is: window.CARD = { width, height, pad }.
	if b, err := fs.ReadFile(res, "card.html"); err == nil {
		if m := cardRe.FindSubmatch(b); m != nil {
			h.cardW, _ = strconv.ParseFloat(string(m[1]), 64)
			h.cardH, _ = strconv.ParseFloat(string(m[2]), 64)
			h.pad, _ = strconv.ParseFloat(string(m[3]), 64)
		}
	}
	srv.OnAction = h.Page
	go h.watch()
	return h
}

func (h *Host) debug(f string, a ...any) { h.Debug(fmt.Sprintf(f, a...)) }

func (h *Host) geometry(position string, inset float64, cardH float64) Geometry {
	radius := float64(defaultRadius)
	if x, ok := h.Win.(interface{ CornerRadius() float64 }); ok {
		radius = x.CornerRadius()
	}
	return Geometry{
		Position: position, Inset: inset,
		AnchorTop:   !strings.HasPrefix(position, "bottom"),
		AnchorRight: !strings.HasSuffix(position, "left"),
		W:           h.cardW + 2*h.pad, Pad: h.pad, Radius: radius, H: cardH + 2*h.pad,
	}
}

// Show implements engine.Card. `function` is the card.html entry point: showCard or showWelcome.
// If a card is already up (the intro), the page swaps the new one in place.
func (h *Host) Show(payload map[string]any, position string, inset float64, function string) {
	g := h.geometry(position, inset, h.cardH)
	edge, anchor := "right", "top"
	if !g.AnchorRight {
		edge = "left"
	}
	if !g.AnchorTop {
		anchor = "bottom"
	}
	payload["layout"] = map[string]any{"t": h.pad, "r": h.pad, "b": h.pad, "l": h.pad, "edge": edge, "anchor": anchor, "radius": g.Radius}
	payload["entrance"] = "slide"
	if h.slidesIn() {
		payload["entrance"] = "still"
	}
	if h.AnimationsOff != nil && h.AnimationsOff() {
		payload["entrance"] = "fade"
	}
	data, _ := json.Marshal(payload)
	js := fmt.Sprintf("window.%s(%s)", function, data)

	h.mu.Lock()
	defer h.mu.Unlock()
	swapping := h.visible && h.windowUp
	h.visible = true
	switch {
	case swapping:
		h.Srv.Push(js)
	case h.parked && !h.launching && h.Win.Alive():
		// The browser is already running, out of sight: put the new card in, then bring it forward.
		h.parked = false
		h.windowUp = true
		h.geom = g
		h.cardNow = h.cardH
		h.gen++
		h.Srv.Push(js)
		go h.reveal(h.gen)
	case h.launching: // still opening: the newest card is the one to show once it's up
		h.pendingJS = js
	default:
		h.closeLocked() // a card that was leaving may still have its window: that one is done
		h.dropParkedLocked()
		h.launching = true
		h.pendingJS = js
		h.geom = g
		h.cardNow = h.cardH
		h.gen++
		go h.open()
	}
}

func (h *Host) open() {
	b := make([]byte, 6)
	rand.Read(b)
	title := "Noodle-" + hex.EncodeToString(b)
	url := h.Srv.NewSession(title)
	h.mu.Lock()
	g := h.geom
	h.mu.Unlock()

	err := h.Win.Open(url, title, g)
	if err == nil {
		select {
		case <-h.Srv.Connected():
		case <-time.After(10 * time.Second):
			err = fmt.Errorf("the card page never connected")
			if x, ok := h.Win.(interface{ GiveUp() }); ok {
				defer x.GiveUp() // it opened but doesn't work: try the other kind next time
			}
		}
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	// Hide while the window was opening means nobody wants it any more. A Show after that Hide un-cancels it:
	// visible is true again and pendingJS holds the newest card, so it carries on.
	if err != nil || !h.visible {
		if err != nil {
			h.debug("couldn't open the card window: %v", err)
		}
		h.launching = false
		h.Win.Close()
		if err != nil && h.visible { // the engine thinks a card is up; tell it otherwise
			h.visible = false
			go h.OnAction("window-closed")
		}
		return
	}
	h.launching = false
	h.windowUp = true
	h.Srv.Push(h.pendingJS)
	h.pendingJS = ""
	if h.slidesIn() {
		go h.reveal(h.gen)
	}
}

// Hide plays the exit for reason (done, snoozed, stopped, ignored, closed). The page posts "gone" when
// it's finished, and a timer covers it in case it never does.
func (h *Host) Hide(reason string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.visible {
		return
	}
	h.visible = false
	h.gen++
	if h.launching || !h.windowUp {
		return // open() sees the new generation and closes the window
	}
	data, _ := json.Marshal(reason)
	h.Srv.Push("window.leave(" + string(data) + ")")
	g := h.gen
	time.AfterFunc(3*time.Second, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.gen == g && !h.visible {
			h.closeLocked()
		}
	})
}

func (h *Host) SetSubtitle(text string) {
	data, _ := json.Marshal(text)
	h.Srv.Push("window.setSubtitle(" + string(data) + ")")
}

// dropParkedLocked closes a window that is waiting out of sight.
func (h *Host) dropParkedLocked() {
	if h.parked {
		h.parked = false
		h.Win.Close()
	}
}

func (h *Host) closeLocked() {
	if h.windowUp {
		h.windowUp = false
		h.Win.Close()
	}
}

// Close takes down whatever is up (on quit).
func (h *Host) Close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.visible = false
	h.gen++
	h.closeLocked()
	h.dropParkedLocked()
}

// Page handles what the card page posts: start, done, snooze, stop, howto, hover, resize, gone,
// welcome-close, welcome-try, focus.
func (h *Host) Page(msg map[string]any) {
	action, _ := msg["action"].(string)
	switch action {
	case "resize":
		height, _ := msg["height"].(float64)
		id, _ := msg["id"].(float64)
		ms, _ := msg["ms"].(float64)
		h.resize(height, int(id), time.Duration(ms*float64(time.Millisecond)))
	case "exit":
		kind, _ := msg["kind"].(string)
		ms, _ := msg["ms"].(float64)
		id, _ := msg["id"].(float64)
		ok := false
		if x, can := h.Win.(interface {
			Exit(string, time.Duration) bool
		}); can {
			ok = x.Exit(kind, time.Duration(ms*float64(time.Millisecond)))
		}
		h.Srv.Push(fmt.Sprintf("window.exitAck && window.exitAck(%d, %v)", int(id), ok))
	case "exitcancel":
		if x, can := h.Win.(interface{ ExitCancel() }); can {
			x.ExitCancel()
		}
	case "gone":
		h.debug("card gone")
		h.mu.Lock()
		if !h.visible {
			if p, can := h.Win.(interface{ Park() }); can && h.KeepWarm != nil && h.KeepWarm() && h.windowUp {
				h.windowUp, h.parked = false, true
				p.Park()
				h.debug("card window parked, ready for the next one")
			} else {
				h.closeLocked()
			}
		}
		h.mu.Unlock()
	case "hover":
		if on, _ := msg["value"].(bool); on {
			h.OnAction("hover:on")
		} else {
			h.OnAction("hover:off")
		}
	case "focus":
		if v, ok := msg["value"].(string); ok {
			h.OnAction("focus:" + v)
		}
	case "js-error":
		h.debug("card page error: %v", msg["message"])
	case "":
	default:
		h.OnAction(action)
	}
}

// resize: the card asked for a new height. The window keeps the edge nearest the screen corner fixed so
// the card grows away from it, then the page is told there's room.
func (h *Host) resize(height float64, id int, over time.Duration) {
	defer func() {
		h.Srv.Push(fmt.Sprintf("window.resized && window.resized(%d)", id))
	}()
	h.mu.Lock()
	if !h.visible || !h.windowUp || height <= 0 || abs(height-h.cardNow) <= 0.5 {
		h.mu.Unlock()
		return
	}
	h.cardNow = height
	g := h.geom
	g.H = height + 2*h.pad
	h.mu.Unlock()
	if f, ok := h.Win.(interface {
		FitOver(Geometry, time.Duration)
	}); ok && over > 0 {
		f.FitOver(g, over) // the card is about to animate: let the window's frame follow it
		return
	}
	h.Win.Fit(g)
}

// watch notices a card window closed by hand, so the engine isn't left waiting on it.
func (h *Host) watch() {
	for range time.Tick(500 * time.Millisecond) {
		h.mu.Lock()
		if h.parked && (!h.Win.Alive() || h.KeepWarm == nil || !h.KeepWarm()) {
			h.dropParkedLocked() // switched off, or the browser went away
		}
		gone := h.windowUp && !h.Win.Alive()
		if gone {
			h.windowUp = false
			h.visible = false
			h.gen++
		}
		h.mu.Unlock()
		if gone {
			h.debug("card window was closed")
			h.OnAction("window-closed")
		}
	}
}

func abs(f float64) float64 {
	if f < 0 {
		return -f
	}
	return f
}
