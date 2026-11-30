package main

import (
	"sync"
	"time"
)

// Tuners hands out a source's tuners. Every stream the server opens, for a recording or a viewer,
// holds one, so recordings and TVs never fight over a tuner behind each other's backs.
// Recordings come first: when one needs a tuner and they're all in use, a live viewer gives one up.
type Tuners struct {
	mu     sync.Mutex
	limits map[string]int // source id → tuners (0 = no limit)
	leases []*Lease
	nextID int
}

type Lease struct {
	ID     int       `json:"id"`
	Source string    `json:"source"`
	Kind   string    `json:"kind"` // "record" or "live"
	Label  string    `json:"label"`
	Since  time.Time `json:"since"`
	cancel func()
}

func newTuners() *Tuners { return &Tuners{limits: map[string]int{}} }

func (t *Tuners) setLimits(m map[string]int) {
	t.mu.Lock()
	t.limits = m
	t.mu.Unlock()
}

func (t *Tuners) inUse(src string) int {
	n := 0
	for _, l := range t.leases {
		if l.Source == src {
			n++
		}
	}
	return n
}

// acquire takes a tuner on a source, or returns nil when they're all in use. cancel is called if
// a recording needs this tuner back (live viewers only).
func (t *Tuners) acquire(src, kind, label string, cancel func()) *Lease {
	t.mu.Lock()
	defer t.mu.Unlock()
	if lim := t.limits[src]; lim > 0 && t.inUse(src) >= lim {
		return nil
	}
	t.nextID++
	l := &Lease{ID: t.nextID, Source: src, Kind: kind, Label: label, Since: time.Now(), cancel: cancel}
	t.leases = append(t.leases, l)
	return l
}

func (t *Tuners) release(l *Lease) {
	if l == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for i, x := range t.leases {
		if x == l {
			t.leases = append(t.leases[:i], t.leases[i+1:]...)
			return
		}
	}
}

// preemptLive stops the newest live viewer on a source so a recording can have its tuner.
// Reports whether there was one.
func (t *Tuners) preemptLive(src string) bool {
	t.mu.Lock()
	var victim *Lease
	for _, l := range t.leases {
		if l.Source == src && l.Kind == "live" && (victim == nil || l.Since.After(victim.Since)) {
			victim = l
		}
	}
	t.mu.Unlock()
	if victim == nil || victim.cancel == nil {
		return false
	}
	victim.cancel()
	return true
}

func (t *Tuners) snapshot() []Lease {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]Lease, 0, len(t.leases))
	for _, l := range t.leases {
		out = append(out, *l)
	}
	return out
}
