package main

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"
)

// One tuner per channel, shared by everyone on it: TVs watching it and recordings of it all get the
// same stream from a single tuner (a "hub"). The hub opens the tuner when the first one joins and
// lets it go when the last one leaves. A hub with a recording in it is never taken back for another
// recording.

type hub struct {
	ch     *Channel
	lease  *Lease
	cancel context.CancelFunc
	tuners *Tuners

	mu   sync.Mutex
	subs map[*sub]bool
	pend []byte // received bytes that aren't a whole MPEG-TS packet yet
	err  error  // why the stream ended (set before the subscribers' channels close)
}

// sub is one viewer or recording; it reads the stream from c, which closes when the stream ends
// (or when it falls too far behind).
type sub struct {
	c     chan []byte
	kind  string // "live" or "record"
	label string
}

var hubs = struct {
	sync.Mutex
	m map[string]*hub
}{m: map[string]*hub{}}

var errNoTuner = errors.New("no tuner free")

// join adds a viewer ("live") or a recording ("record") to a channel's stream, opening the tuner if
// nobody is on that channel yet. errNoTuner: all of that source's tuners are on other channels.
func (a *App) join(ch *Channel, kind, label string) (*sub, *hub, error) {
	hubs.Lock()
	defer hubs.Unlock()
	h := hubs.m[ch.ID]
	if h == nil {
		ctx, cancel := context.WithCancel(a.ctx)
		lease := a.tuners.acquire(ch.Source, kind, ch.Number+" "+ch.Name, label, cancel)
		if lease == nil {
			cancel()
			return nil, nil, errNoTuner
		}
		h = &hub{ch: ch, lease: lease, cancel: cancel, tuners: a.tuners, subs: map[*sub]bool{}}
		hubs.m[ch.ID] = h
		go h.run(ctx)
	}
	s := &sub{c: make(chan []byte, 2048), kind: kind, label: label}
	h.mu.Lock()
	h.subs[s] = true
	h.mu.Unlock()
	h.relabel()
	return s, h, nil
}

// run reads the channel until the last one leaves (or the stream fails) and hands every chunk to
// everyone on it.
func (h *hub) run(ctx context.Context) {
	err := copyStream(ctx, h.ch.Upstream, h, h.lease.add)
	hubs.Lock()
	if hubs.m[h.ch.ID] == h {
		delete(hubs.m, h.ch.ID)
	}
	hubs.Unlock()
	h.tuners.release(h.lease)
	h.mu.Lock()
	if err == nil {
		err = errors.New("the stream ended")
	}
	h.err = err
	for s := range h.subs {
		delete(h.subs, s)
		close(s.c)
	}
	h.mu.Unlock()
}

var errNobody = errors.New("nobody on the channel any more")

// Write receives the stream and passes it on in whole MPEG-TS packets (188 bytes), so someone who
// joins part-way starts on a packet boundary.
func (h *hub) Write(p []byte) (int, error) {
	h.mu.Lock()
	h.pend = append(h.pend, p...)
	n := len(h.pend) / 188 * 188
	if n > 0 {
		chunk := make([]byte, n)
		copy(chunk, h.pend[:n])
		h.pend = append(h.pend[:0], h.pend[n:]...)
		for s := range h.subs {
			select {
			case s.c <- chunk:
			default: // this one has fallen far behind (a stalled player): let it go, not the others
				delete(h.subs, s)
				close(s.c)
			}
		}
	}
	empty := len(h.subs) == 0
	h.mu.Unlock()
	if empty {
		h.cancel()
		return len(p), errNobody
	}
	return len(p), nil
}

// leave takes a viewer or recording off the channel; the last one out frees the tuner.
func (h *hub) leave(s *sub) {
	h.mu.Lock()
	if h.subs[s] {
		delete(h.subs, s)
		close(s.c)
	}
	empty := len(h.subs) == 0
	h.mu.Unlock()
	if empty {
		h.cancel()
		return
	}
	h.relabel()
}

// relabel shows on the status page who's on the tuner, and marks it a recording's tuner (which no
// other recording may take back) while a recording is on it.
func (h *hub) relabel() {
	h.mu.Lock()
	kind := "live"
	var labels []string
	for s := range h.subs {
		if s.kind == "record" {
			kind = "record"
		}
		labels = append(labels, s.label)
	}
	h.mu.Unlock()
	h.tuners.update(h.lease, kind, strings.Join(labels, " · "))
}

func (h *hub) error() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.err != nil {
		return h.err
	}
	return errors.New("the stream ended")
}

// drain copies a sub's stream to w until ctx ends, the stream ends, or nothing comes for 20 s.
func drain(ctx context.Context, s *sub, h *hub, w func([]byte) error) error {
	t := time.NewTimer(stallTimeout)
	defer t.Stop()
	for {
		select {
		case b, ok := <-s.c:
			if !ok {
				return h.error()
			}
			if err := w(b); err != nil {
				return err
			}
			if !t.Stop() {
				<-t.C
			}
			t.Reset(stallTimeout)
		case <-t.C:
			return errors.New("no data for 20 s")
		case <-ctx.Done():
			return nil
		}
	}
}
