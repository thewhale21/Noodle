package cardhost

import (
	"fmt"
	"sync"
	"time"
)

// Fallback shows cards in First, and moves to Second for good the first time First can't open one.
type Fallback struct {
	First, Second Window // Second may be nil
	Debug         func(string)

	mu     sync.Mutex
	failed bool
}

func (f *Fallback) now() Window {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failed {
		return f.Second
	}
	return f.First
}

func (f *Fallback) Open(url, title string, g Geometry) error {
	err := f.now().Open(url, title, g)
	if err == nil || f.now() != f.First || f.Second == nil {
		return err
	}
	if f.Debug != nil {
		f.Debug(fmt.Sprintf("card window failed, using the browser's from now on: %v", err))
	}
	f.First.Close()
	f.mu.Lock()
	f.failed = true
	f.mu.Unlock()
	return f.Second.Open(url, title, g)
}

// GiveUp moves to Second without waiting for an Open to fail.
func (f *Fallback) GiveUp() {
	f.mu.Lock()
	f.failed = f.failed || f.Second != nil
	f.mu.Unlock()
}

func (f *Fallback) Fit(g Geometry) { f.now().Fit(g) }
func (f *Fallback) Alive() bool    { return f.now().Alive() }
func (f *Fallback) Close()         { f.now().Close() }

// The rest are the optional extras; each window has the ones it has.

func (f *Fallback) SlidesIn() bool {
	x, ok := f.now().(interface{ SlidesIn() bool })
	return ok && x.SlidesIn()
}

func (f *Fallback) CornerRadius() float64 {
	if x, ok := f.now().(interface{ CornerRadius() float64 }); ok {
		return x.CornerRadius()
	}
	return defaultRadius
}

func (f *Fallback) FitOver(g Geometry, d time.Duration) {
	if x, ok := f.now().(interface {
		FitOver(Geometry, time.Duration)
	}); ok {
		x.FitOver(g, d)
		return
	}
	f.now().Fit(g)
}

func (f *Fallback) Exit(kind string, d time.Duration) bool {
	x, ok := f.now().(interface {
		Exit(string, time.Duration) bool
	})
	return ok && x.Exit(kind, d)
}

func (f *Fallback) ExitCancel() {
	if x, ok := f.now().(interface{ ExitCancel() }); ok {
		x.ExitCancel()
	}
}

func (f *Fallback) Park() {
	if x, ok := f.now().(interface{ Park() }); ok {
		x.Park()
	}
}

func (f *Fallback) Unpark(g Geometry) {
	if x, ok := f.now().(interface{ Unpark(Geometry) }); ok {
		x.Unpark(g)
	}
}
