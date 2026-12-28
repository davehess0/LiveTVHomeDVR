package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

// The test binary doubles as ffmpeg for these tests (FAKE_FFMPEG=1): it writes the playlist a
// session waits for, then runs until it's stopped.
func TestMain(m *testing.M) {
	if os.Getenv("FAKE_FFMPEG") == "1" {
		out := os.Args[len(os.Args)-1]
		if strings.HasSuffix(out, ".m3u8") {
			_ = os.WriteFile(out, []byte("#EXTM3U\n#EXT-X-TARGETDURATION:4\n"), 0o644)
			time.Sleep(time.Minute)
		}
		if strings.HasSuffix(out, ".restamp.tmp") { // restampTS: a copy of the input will do
			for i, x := range os.Args {
				if x == "-i" {
					b, _ := os.ReadFile(os.Args[i+1])
					_ = os.WriteFile(out, b, 0o644)
				}
			}
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestSmallStreamsAwayFromHome(t *testing.T) {
	t.Setenv("FAKE_FFMPEG", "1")
	t.Setenv("DVR_FFMPEG", os.Args[0])
	t.Setenv("DVR_OUTSIDE_STREAMS", "1")
	a := testApp(t, nil)
	a.apiKey = "k"
	ctx, cancel := context.WithCancel(context.Background())
	a.ctx = ctx
	t.Cleanup(func() {
		watching.Lock()
		for id, s := range watching.m {
			delete(watching.m, id)
			s.stop()
		}
		watching.Unlock()
		cancel()
	})
	h := a.routes()
	get := func(path, from string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", path, nil)
		r.RemoteAddr = "127.0.0.1:40000" // through a reverse proxy on the NAS
		r.Header.Set("X-Forwarded-For", from)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	signed := func(path, query string) string {
		return path + "?t=" + signPath("k", path, time.Now().Add(time.Hour).Unix()) + query
	}

	w := get(signed("/small/live/rewind.m3u8", "&c=tv1"), "198.51.100.30")
	if w.Code != http.StatusFound || !strings.HasPrefix(w.Header().Get("Location"), "/watch/") {
		t.Fatalf("small stream: %d %q %s", w.Code, w.Header().Get("Location"), w.Body.String())
	}
	if p := get(w.Header().Get("Location"), "198.51.100.30"); p.Code != 200 || !strings.HasPrefix(p.Body.String(), "#EXTM3U") {
		t.Fatalf("its playlist: %d %s", p.Code, p.Body.String())
	}
	if w := get("/small/live/rewind.m3u8?c=tv1", "198.51.100.30"); w.Code != http.StatusUnauthorized {
		t.Errorf("unsigned small stream from outside: %d, want 401", w.Code)
	}
	if w := get(signed("/small/live/ant.m3u8", "&c=tv2"), "198.51.100.31"); w.Code != http.StatusServiceUnavailable {
		t.Errorf("a second device away from home over the limit: %d, want 503", w.Code)
	}
	// The same device changing channel replaces its stream rather than adding one.
	if w := get(signed("/small/live/ant.m3u8", "&c=tv1"), "198.51.100.30"); w.Code != http.StatusFound {
		t.Fatalf("changing channel: %d %s", w.Code, w.Body.String())
	}
	watching.Lock()
	n := len(watching.m)
	var what string
	for _, s := range watching.m {
		what = s.what
	}
	watching.Unlock()
	if n != 1 || !strings.HasPrefix(what, "4.2 ANT TV") {
		t.Errorf("sessions after changing channel: %d (%s), want just ANT TV", n, what)
	}
	if got := outsideStreams.Load(); got != 1 {
		t.Errorf("outside streams counted: %d, want 1", got)
	}
}
