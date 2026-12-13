package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Use from outside the home, through a reverse proxy or a port opened on the router.
//
// Requests from the home network (and from Tailscale, VPNs and other private addresses) work as
// before. A request from the internet:
//   - is refused outright unless DVR_API_KEY is set, so a DVR without a key is never open to the world;
//   - needs the key (header) or a signed link, and an address that guesses wrong 10 times in 15
//     minutes is shut out for 15 minutes;
//   - counts against DVR_OUTSIDE_STREAMS (default 2) when it plays something, so viewers away from
//     home can't take every tuner and IPTV connection.
//
// Signed links keep the key out of addresses: players and reverse proxies log the addresses they
// open, and a link holds only a signature for its own path, which stops working when it expires.

// clientAddr is who's asking. Behind a reverse proxy the connection comes from the proxy (on the
// NAS, or in a container beside the DVR), so X-Forwarded-For is read, from the right: the last
// address that isn't a private one is the one the proxy saw. Someone on the internet can write
// anything at the left of that header, but not past the proxy's own entry. A request that arrives
// straight from the internet (no proxy) is that address, whatever its headers say.
func clientAddr(r *http.Request) netip.Addr {
	ap, err := netip.ParseAddrPort(r.RemoteAddr)
	var addr netip.Addr
	if err == nil {
		addr = ap.Addr().Unmap()
	} else if a, err := netip.ParseAddr(r.RemoteAddr); err == nil {
		addr = a.Unmap()
	}
	if !addr.IsValid() || !isHome(addr) {
		return addr
	}
	hops := r.Header.Values("X-Forwarded-For")
	list := strings.Split(strings.Join(hops, ","), ",")
	for i := len(list) - 1; i >= 0; i-- {
		s := strings.TrimSpace(list[i])
		if s == "" {
			continue
		}
		a, err := netip.ParseAddr(s)
		if err != nil {
			if ap, err := netip.ParseAddrPort(s); err == nil {
				a = ap.Addr()
			} else {
				return addr // can't read the header: trust only the connection
			}
		}
		a = a.Unmap()
		if !isHome(a) {
			return a
		}
		addr = a
	}
	return addr
}

var tailnet = netip.MustParsePrefix("100.64.0.0/10") // Tailscale (and carrier-grade NAT) addresses

// isHome: an address on the home network, this machine, or a private network such as Tailscale.
func isHome(a netip.Addr) bool {
	return a.IsLoopback() || a.IsPrivate() || a.IsLinkLocalUnicast() || tailnet.Contains(a)
}

func outside(r *http.Request) bool {
	a := clientAddr(r)
	return a.IsValid() && !isHome(a)
}

// ---- wrong guesses ----

const (
	maxWrongKeys   = 10
	wrongKeyWindow = 15 * time.Minute
	lockout        = 15 * time.Minute
)

type guesses struct {
	mu sync.Mutex
	m  map[netip.Addr]*guessCount
}

type guessCount struct {
	n            int
	first, until time.Time
}

var wrongKeys = &guesses{m: map[netip.Addr]*guessCount{}}

// locked reports whether an address is shut out, and for how much longer.
func (g *guesses) locked(a netip.Addr, now time.Time) (bool, time.Duration) {
	g.mu.Lock()
	defer g.mu.Unlock()
	c := g.m[a]
	if c == nil || !now.Before(c.until) {
		return false, 0
	}
	return true, c.until.Sub(now)
}

// wrong counts a wrong key; true when this one shuts the address out.
func (g *guesses) wrong(a netip.Addr, now time.Time) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.m) > 10000 { // someone trying from very many addresses: forget the old ones
		for k, c := range g.m {
			if now.Sub(c.first) > wrongKeyWindow && !now.Before(c.until) {
				delete(g.m, k)
			}
		}
	}
	c := g.m[a]
	if c == nil || now.Sub(c.first) > wrongKeyWindow {
		c = &guessCount{first: now}
		g.m[a] = c
	}
	c.n++
	if c.n >= maxWrongKeys {
		c.until = now.Add(lockout)
		c.n, c.first = 0, now
		return true
	}
	return false
}

func (g *guesses) right(a netip.Addr) {
	g.mu.Lock()
	delete(g.m, a)
	g.mu.Unlock()
}

// ---- signed links ----

// signPath makes the ?t= for a path: when it expires, and an HMAC of path and expiry under the
// API key. Live TV Home makes the same one itself (DvrClient.sign), so the key never travels.
func signPath(key, path string, exp int64) string {
	e := strconv.FormatInt(exp, 10)
	m := hmac.New(sha256.New, []byte(key))
	m.Write([]byte(path + "\n" + e))
	return e + "." + base64.RawURLEncoding.EncodeToString(m.Sum(nil)[:18])
}

func validSignature(key, path, t string, now time.Time) bool {
	e, _, ok := strings.Cut(t, ".")
	if !ok {
		return false
	}
	exp, err := strconv.ParseInt(e, 10, 64)
	if err != nil || now.Unix() > exp {
		return false
	}
	return hmac.Equal([]byte(t), []byte(signPath(key, path, exp)))
}

// linkParam: "?t=…" (or "&t=…") for a link the server hands out, good for a week (a player keeps
// a playlist for a day or so). Nothing without a key.
func (a *App) linkParam(sep, path string) string {
	if a.apiKey == "" {
		return ""
	}
	return sep + "t=" + url.QueryEscape(signPath(a.apiKey, path, time.Now().Add(7*24*time.Hour).Unix()))
}

// ---- streams from outside ----

// outsideStreams counts what's playing outside the home: open live and recording streams, and
// small-stream sessions (those count until they end).
var outsideStreams atomic.Int32

func (a *App) outsideLimit() int {
	n, err := strconv.Atoi(env("DVR_OUTSIDE_STREAMS", "2"))
	if err != nil || n < 0 {
		return 2
	}
	return n
}

// isStream: a request that plays something (and so holds a tuner, an IPTV connection or upload).
func isStream(r *http.Request) bool {
	p := r.URL.Path
	switch {
	case strings.HasPrefix(p, "/live/"):
		return !strings.HasSuffix(p, ".m3u8") // an HLS channel's playlist: the player fetches the video from the provider
	case strings.HasPrefix(p, "/api/recordings/") && strings.HasSuffix(p, "/stream"):
		return true
	}
	return false
}

// takeOutsideStream reserves one outside stream; false when they're all in use.
func (a *App) takeOutsideStream() bool {
	limit := int32(a.outsideLimit())
	for {
		n := outsideStreams.Load()
		if n >= limit {
			return false
		}
		if outsideStreams.CompareAndSwap(n, n+1) {
			return true
		}
	}
}

func (a *App) outsideFull(w http.ResponseWriter) {
	http.Error(w, fmt.Sprintf("Already playing on %d devices away from home (DVR_OUTSIDE_STREAMS). Stop one first.", a.outsideLimit()),
		http.StatusServiceUnavailable)
}

// ---- the gate every request passes ----

// auth: with DVR_API_KEY set, every request needs it, as an X-Api-Key header, a signed link (?t=)
// or, as older players send it, ?key=. The page and its app files load without it (they carry no
// data, and the page asks for the key), and so do a browser stream's files (/watch/…, under a
// long random id). From outside the home, a server without a key answers nothing at all.
func (a *App) auth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		out := outside(r)
		if out && a.apiKey == "" {
			http.Error(w, "This DVR can only be used from its home network. To use it from outside, set DVR_API_KEY on the server.", http.StatusForbidden)
			return
		}
		who := clientAddr(r)
		if out {
			if locked, left := wrongKeys.locked(who, time.Now()); locked {
				w.Header().Set("Retry-After", strconv.Itoa(int(left.Seconds())+1))
				http.Error(w, "Too many wrong API keys from this address. Try again in "+left.Round(time.Minute).String()+".", http.StatusTooManyRequests)
				return
			}
		}
		open := a.apiKey == "" || r.URL.Path == "/" || appTypes[r.URL.Path] != "" || strings.HasPrefix(r.URL.Path, "/watch/")
		if !open {
			ok := false
			if got := r.Header.Get("X-Api-Key"); got != "" {
				ok = subtle.ConstantTimeCompare([]byte(got), []byte(a.apiKey)) == 1
			} else if t := r.URL.Query().Get("t"); t != "" {
				ok = validSignature(a.apiKey, r.URL.Path, t, time.Now())
			} else if got := r.URL.Query().Get("key"); got != "" {
				ok = subtle.ConstantTimeCompare([]byte(got), []byte(a.apiKey)) == 1
			}
			if !ok {
				if out && wrongKeys.wrong(who, time.Now()) {
					ev("WARN", "Shut out %s for %s after %d wrong API keys", who, lockout, maxWrongKeys)
				}
				http.Error(w, "This server needs its API key (X-Api-Key header, or a link from the server).", http.StatusUnauthorized)
				return
			}
			if out {
				wrongKeys.right(who)
			}
		}
		if out && isStream(r) {
			if !a.takeOutsideStream() {
				a.outsideFull(w)
				return
			}
			defer outsideStreams.Add(-1)
		}
		next.ServeHTTP(w, r)
	})
}
