package main

import (
	"sync"
	"sync/atomic"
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
	ID      int          `json:"id"`
	Source  string       `json:"source"`
	Kind    string       `json:"kind"`    // "record", "live" or "check" (a video check, codecs.go)
	Channel string       `json:"channel"` // "4.3 Rewind"
	Label   string       `json:"label"`   // the show being recorded, or who's watching
	read    atomic.Int64 // counted as the stream arrives; atomic.Int64 stays aligned on 32-bit ARM
	Since   time.Time    `json:"since"`
	cancel  func()
}

func newTuners() *Tuners { return &Tuners{limits: map[string]int{}} }

func (t *Tuners) setLimits(m map[string]int) {
	t.mu.Lock()
	t.limits = m
	t.mu.Unlock()
}

// limit is how many tuners a source has (0: no limit).
func (t *Tuners) limit(src string) int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.limits[src]
}

func (t *Tuners) inUseExceptChecks(src string) int {
	n := 0
	for _, l := range t.leases {
		if l.Source == src && l.Kind != checkKind {
			n++
		}
	}
	return n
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
// a recording needs this tuner back (live viewers only). A video check (codecs.go) never stands in
// anyone's way: it isn't counted, and it's stopped the moment someone else takes a tuner there.
func (t *Tuners) acquire(src, kind, channel, label string, cancel func()) *Lease {
	t.mu.Lock()
	defer t.mu.Unlock()
	if kind != checkKind {
		for _, l := range t.leases {
			if l.Source == src && l.Kind == checkKind && l.cancel != nil {
				l.cancel()
			}
		}
	}
	if lim := t.limits[src]; lim > 0 && t.inUseExceptChecks(src) >= lim {
		return nil
	}
	t.nextID++
	l := &Lease{ID: t.nextID, Source: src, Kind: kind, Channel: channel, Label: label, Since: time.Now(), cancel: cancel}
	t.leases = append(t.leases, l)
	return l
}

// update changes what a tuner is shown doing (and whether it's a recording's tuner).
func (t *Tuners) update(l *Lease, kind, label string) {
	t.mu.Lock()
	l.Kind, l.Label = kind, label
	t.mu.Unlock()
}

// add counts bytes read on this tuner (for its data rate on the status page).
func (l *Lease) add(n int64) { l.read.Add(n) }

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
		if l.Source == src && (l.Kind == "live" || l.Kind == checkKind) && (victim == nil || l.Since.After(victim.Since)) {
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

// LeaseInfo is a tuner in use, as the status page shows it.
type LeaseInfo struct {
	ID      int       `json:"id"`
	Source  string    `json:"source"`
	Kind    string    `json:"kind"`
	Channel string    `json:"channel"`
	Label   string    `json:"label"`
	Bytes   int64     `json:"bytes"`
	Since   time.Time `json:"since"`
}

func (t *Tuners) snapshot() []LeaseInfo {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]LeaseInfo, 0, len(t.leases))
	for _, l := range t.leases {
		out = append(out, LeaseInfo{ID: l.ID, Source: l.Source, Kind: l.Kind, Channel: l.Channel, Label: l.Label, Bytes: l.read.Load(), Since: l.Since})
	}
	return out
}
