package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
	"time"
)

// homeRequest: a request from the home network (httptest's default address is a public one,
// which the gate treats as coming from outside).
func homeRequest(method, target string, body io.Reader) *http.Request {
	r := httptest.NewRequest(method, target, body)
	r.RemoteAddr = "192.168.1.20:40000"
	return r
}

func req(remote string, xff ...string) *http.Request {
	r := httptest.NewRequest("GET", "/api/status", nil)
	r.RemoteAddr = remote
	for _, h := range xff {
		r.Header.Add("X-Forwarded-For", h)
	}
	return r
}

func TestClientAddr(t *testing.T) {
	cases := []struct {
		name, remote string
		xff          []string
		want         string
		outside      bool
	}{
		{"home network", "192.168.1.50:5000", nil, "192.168.1.50", false},
		{"Tailscale", "100.101.102.103:5000", nil, "100.101.102.103", false},
		{"straight from the internet", "203.0.113.9:5000", nil, "203.0.113.9", true},
		{"internet, header ignored", "203.0.113.9:5000", []string{"192.168.1.2"}, "203.0.113.9", true},
		{"through a proxy on the NAS", "127.0.0.1:40000", []string{"198.51.100.7"}, "198.51.100.7", true},
		{"through a proxy container", "172.18.0.3:40000", []string{"198.51.100.7"}, "198.51.100.7", true},
		{"forged left entry", "127.0.0.1:40000", []string{"192.168.1.9, 198.51.100.7"}, "198.51.100.7", true},
		{"forged public entry, real one home", "127.0.0.1:40000", []string{"198.51.100.7, 192.168.1.9"}, "198.51.100.7", true},
		{"proxy, phone at home", "127.0.0.1:40000", []string{"192.168.1.9"}, "192.168.1.9", false},
		{"IPv6 home", "[fd00::5]:5000", nil, "fd00::5", false},
		{"IPv4 in IPv6", "[::ffff:192.168.1.5]:5000", nil, "192.168.1.5", false},
		{"unreadable header", "127.0.0.1:40000", []string{"nonsense"}, "127.0.0.1", false},
	}
	for _, c := range cases {
		r := req(c.remote, c.xff...)
		if got := clientAddr(r).String(); got != c.want {
			t.Errorf("%s: clientAddr = %s, want %s", c.name, got, c.want)
		}
		if got := outside(r); got != c.outside {
			t.Errorf("%s: outside = %v, want %v", c.name, got, c.outside)
		}
	}
}

func TestSignedLinks(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	tok := signPath("secret", "/live/hdhr-5.1", now.Add(time.Hour).Unix())
	if !validSignature("secret", "/live/hdhr-5.1", tok, now) {
		t.Fatal("a fresh link should work")
	}
	if validSignature("secret", "/live/hdhr-7.1", tok, now) {
		t.Error("a link must only open its own path")
	}
	if validSignature("other", "/live/hdhr-5.1", tok, now) {
		t.Error("a link from another key must fail")
	}
	if validSignature("secret", "/live/hdhr-5.1", tok, now.Add(2*time.Hour)) {
		t.Error("an expired link must fail")
	}
	if validSignature("secret", "/live/hdhr-5.1", "99999999999."+tok[len("1800003600."):], now) {
		t.Error("changing the expiry must break the signature")
	}
	// The same value Live TV Home computes (DvrClientSignTest in the launcher checks this pair).
	if got := signPath("secret", "/live/hdhr-5.1", 1800003600); got != "1800003600.kL_Bq6Isao8012cjRczHIuJz" {
		t.Errorf("signature changed (the launcher makes the same one): %s", got)
	}
}

func TestWrongKeysShutOut(t *testing.T) {
	g := &guesses{m: map[netip.Addr]*guessCount{}}
	a := netip.MustParseAddr("203.0.113.9")
	now := time.Unix(1_800_000_000, 0)
	for i := 1; i < maxWrongKeys; i++ {
		if g.wrong(a, now) {
			t.Fatalf("shut out after only %d", i)
		}
	}
	if !g.wrong(a, now) {
		t.Fatal("should be shut out at the limit")
	}
	if locked, _ := g.locked(a, now.Add(time.Minute)); !locked {
		t.Error("should still be shut out a minute later")
	}
	if locked, _ := g.locked(a, now.Add(lockout+time.Second)); locked {
		t.Error("should be let back in after the lockout")
	}
	b := netip.MustParseAddr("203.0.113.10")
	for i := 0; i < maxWrongKeys-1; i++ {
		g.wrong(b, now.Add(time.Duration(i)*2*time.Minute)) // spread past the window: never adds up
	}
	if locked, _ := g.locked(b, now.Add(20*time.Minute)); locked {
		t.Error("guesses spread out past the window shouldn't shut out")
	}
}

func TestGate(t *testing.T) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) })
	do := func(a *App, path, remote, xff, key string) int {
		r := httptest.NewRequest("GET", path, nil)
		r.RemoteAddr = remote
		if xff != "" {
			r.Header.Set("X-Forwarded-For", xff)
		}
		if key != "" {
			r.Header.Set("X-Api-Key", key)
		}
		w := httptest.NewRecorder()
		a.auth(ok).ServeHTTP(w, r)
		return w.Code
	}
	open := &App{}
	if c := do(open, "/api/status", "192.168.1.5:1", "", ""); c != 200 {
		t.Errorf("no key, home: %d", c)
	}
	if c := do(open, "/", "127.0.0.1:1", "198.51.100.7", ""); c != 403 {
		t.Errorf("no key, from outside through a proxy: %d, want 403", c)
	}
	if c := do(open, "/api/status", "198.51.100.7:1", "", ""); c != 403 {
		t.Errorf("no key, straight from outside: %d, want 403", c)
	}

	keyed := &App{apiKey: "k"}
	if c := do(keyed, "/api/status", "127.0.0.1:1", "198.51.100.8", "k"); c != 200 {
		t.Errorf("right key from outside: %d", c)
	}
	if c := do(keyed, "/", "127.0.0.1:1", "198.51.100.8", ""); c != 200 {
		t.Errorf("the page loads without a key: %d", c)
	}
	path := "/api/recordings/r1/stream"
	signed := path + "?t=" + signPath("k", path, time.Now().Add(time.Hour).Unix())
	if c := do(keyed, signed, "127.0.0.1:1", "198.51.100.8", ""); c != 200 {
		t.Errorf("signed link from outside: %d", c)
	}
	for i := 0; i < maxWrongKeys; i++ {
		do(keyed, "/api/status", "127.0.0.1:1", "198.51.100.9", "wrong")
	}
	if c := do(keyed, "/api/status", "127.0.0.1:1", "198.51.100.9", "k"); c != 429 {
		t.Errorf("after %d wrong keys even the right one waits: %d, want 429", maxWrongKeys, c)
	}
	if c := do(keyed, "/api/status", "192.168.1.9:1", "", "k"); c != 200 {
		t.Errorf("home devices aren't shut out by someone else's guesses: %d", c)
	}
}

func TestOutsideStreamLimit(t *testing.T) {
	t.Setenv("DVR_OUTSIDE_STREAMS", "1")
	a := &App{apiKey: "k"}
	release := make(chan struct{})
	started := make(chan struct{}, 1)
	hold := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started <- struct{}{}
		<-release
	})
	play := func(remote, xff string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "/live/x", nil)
		r.RemoteAddr = remote
		r.Header.Set("X-Forwarded-For", xff)
		r.Header.Set("X-Api-Key", "k")
		w := httptest.NewRecorder()
		a.auth(hold).ServeHTTP(w, r)
		return w
	}
	done := make(chan struct{})
	go func() { play("127.0.0.1:1", "198.51.100.20"); close(done) }()
	<-started
	if w := play("127.0.0.1:1", "198.51.100.21"); w.Code != 503 {
		t.Errorf("second outside stream: %d, want 503", w.Code)
	}
	go func() { <-started }()
	home := make(chan int)
	go func() { home <- play("192.168.1.4:1", "").Code }()
	close(release)
	if c := <-home; c != 200 {
		t.Errorf("home streams don't count: %d", c)
	}
	<-done
	if n := outsideStreams.Load(); n != 0 {
		t.Errorf("outside streams left counted: %d", n)
	}
}
