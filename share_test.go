package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// A fake tuner: a continuous MPEG-TS-like stream, counting how many streams it has open.
func fakeTuner(open *int32) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(open, 1)
		defer atomic.AddInt32(open, -1)
		pkt := make([]byte, 188*20)
		for i := 0; i < len(pkt); i += 188 {
			pkt[i] = 0x47
		}
		fl := w.(http.Flusher)
		for r.Context().Err() == nil {
			if _, err := w.Write(pkt); err != nil {
				return
			}
			fl.Flush()
			time.Sleep(10 * time.Millisecond)
		}
	}))
}

func TestOneTunerPerChannel(t *testing.T) {
	var open int32
	srv := fakeTuner(&open)
	defer srv.Close()
	a := testApp(t, nil)
	a.ctx = context.Background()
	a.tuners.setLimits(map[string]int{"src": 1})
	ch := &Channel{ID: "c1", Number: "4.1", Name: "Fox", Source: "src", Upstream: srv.URL}
	other := &Channel{ID: "c2", Number: "5.1", Name: "CBS", Source: "src", Upstream: srv.URL}

	s1, h1, err := a.join(ch, "live", "living room")
	if err != nil {
		t.Fatal(err)
	}
	s2, h2, err := a.join(ch, "record", "Wings")
	if err != nil || h2 != h1 {
		t.Fatalf("the recording didn't share the channel's tuner (err %v)", err)
	}
	for _, s := range []*sub{s1, s2} {
		select {
		case b := <-s.c:
			if len(b)%188 != 0 || b[0] != 0x47 {
				t.Errorf("got a chunk of %d bytes starting %x, want whole packets", len(b), b[0])
			}
		case <-time.After(3 * time.Second):
			t.Fatal("no data")
		}
	}
	if n := atomic.LoadInt32(&open); n != 1 {
		t.Errorf("%d streams open on the tuner, want 1", n)
	}
	if leases := a.tuners.snapshot(); len(leases) != 1 || leases[0].Kind != "record" {
		t.Errorf("leases %+v, want one, marked as a recording's", leases)
	}
	if _, _, err := a.join(other, "live", "bedroom"); err != errNoTuner {
		t.Errorf("another channel with the only tuner in use: err %v, want errNoTuner", err)
	}
	if a.tuners.preemptLive("src") {
		t.Error("a tuner with a recording on it was taken back")
	}

	h1.leave(s1)
	h2.leave(s2)
	deadline := time.Now().Add(3 * time.Second)
	for (atomic.LoadInt32(&open) != 0 || len(a.tuners.snapshot()) != 0) && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if n := atomic.LoadInt32(&open); n != 0 {
		t.Errorf("the tuner stream is still open after everyone left (%d)", n)
	}
	if l := a.tuners.snapshot(); len(l) != 0 {
		t.Errorf("the tuner wasn't freed: %+v", l)
	}
}

// Someone joining just as the last viewer leaves (the web player does this right after its format
// check) gets the channel afresh, not the tail of the closing stream.
func TestJoinRightAfterLeave(t *testing.T) {
	var open int32
	srv := fakeTuner(&open)
	defer srv.Close()
	a := testApp(t, nil)
	a.ctx = context.Background()
	a.tuners.setLimits(map[string]int{"src": 1})
	ch := &Channel{ID: "c1", Number: "4.1", Name: "Fox", Source: "src", Upstream: srv.URL}
	for i := 0; i < 5; i++ {
		s1, h1, err := a.join(ch, "live", "probe")
		if err != nil {
			t.Fatal(err)
		}
		<-s1.c
		h1.leave(s1)
		s2, h2, err := a.join(ch, "live", "web player")
		if err != nil {
			t.Fatalf("round %d: %v", i, err)
		}
		if h2 == h1 {
			t.Fatalf("round %d: joined the closing stream", i)
		}
		select {
		case _, ok := <-s2.c:
			if !ok {
				t.Fatalf("round %d: the stream closed at once", i)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("round %d: nothing arrived", i)
		}
		h2.leave(s2)
	}
}
