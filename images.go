package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Channel logos and the guide's pictures, through the DVR: GET /api/img/{h}.
//
// The page can't load them from where they are: many are plain http:// addresses, which a browser
// won't load on the DVR's https:// address, and loading them directly would tell every logo host
// who is watching. So the guide hands out /api/img/<hash of the address> instead, and the DVR
// fetches the picture once, keeps a copy in the config folder (images/) and serves that.
//
// Only addresses the DVR itself handed out can be asked for (the hash is looked up, never an
// address from the request), and only pictures are passed on.

const (
	imgMaxBytes = 2 << 20
	imgFresh    = 7 * 24 * time.Hour  // fetched again after a week
	imgUnused   = 30 * 24 * time.Hour // copies nobody asked for in a month are deleted
	imgMaxKnown = 200000
)

var imgClient = &http.Client{Timeout: 15 * time.Second}

var images = struct {
	sync.Mutex
	known  map[string]string // hash → the picture's address
	pruned time.Time
}{known: map[string]string{}}

func imgHash(u string) string {
	s := sha256.Sum256([]byte(u))
	return hex.EncodeToString(s[:12])
}

// imgLink: the page's address for a picture ("" for none): signed when the server has a key, since
// an <img> can't send the key as a header. The signature lasts until the end of the day after next
// week, so the address stays the same all day and the browser's copy is used.
func (a *App) imgLink(u string) string {
	if !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") {
		return ""
	}
	h := imgHash(u)
	images.Lock()
	if len(images.known) >= imgMaxKnown {
		images.known = map[string]string{}
	}
	images.known[h] = u
	images.Unlock()
	path := "/api/img/" + h
	if a.apiKey == "" {
		return path
	}
	day := int64(86400)
	exp := (time.Now().Unix()/day + 8) * day
	return path + "?t=" + signPath(a.apiKey, path, exp)
}

func (a *App) apiImage(w http.ResponseWriter, r *http.Request) {
	h := r.PathValue("h")
	if len(h) != 24 || strings.Trim(h, "0123456789abcdef") != "" {
		http.NotFound(w, r)
		return
	}
	dir := filepath.Join(a.cfgDir, "images")
	path := filepath.Join(dir, h)
	st, err := os.Stat(path)
	if err != nil || time.Since(st.ModTime()) > imgFresh {
		images.Lock()
		u := images.known[h]
		images.Unlock()
		if u == "" {
			if err == nil { // an old copy of a picture the guide no longer lists: still fine to show
				a.sendImage(w, r, path)
				return
			}
			http.NotFound(w, r)
			return
		}
		if ferr := fetchImage(u, dir, path); ferr != nil {
			if err == nil {
				a.sendImage(w, r, path) // couldn't refresh it: the copy we have will do
				return
			}
			http.Error(w, "Couldn't get the picture: "+ferr.Error(), http.StatusBadGateway)
			return
		}
	}
	a.sendImage(w, r, path)
	go pruneImages(dir)
}

func (a *App) sendImage(w http.ResponseWriter, r *http.Request, path string) {
	f, err := os.Open(path)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	head := make([]byte, 512)
	n, _ := f.Read(head)
	ct := http.DetectContentType(head[:n])
	if bytesLookLikeSVG(head[:n]) {
		ct = "image/svg+xml"
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Cache-Control", "private, max-age=86400")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	// An SVG can carry script: as a picture in an <img> it never runs, and this stops it running
	// if someone opens the address itself.
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; sandbox")
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return
	}
	st, _ := f.Stat()
	http.ServeContent(w, r, "", st.ModTime(), f)
}

func bytesLookLikeSVG(b []byte) bool {
	s := strings.ToLower(string(b))
	return strings.Contains(s, "<svg")
}

// fetchImage saves the picture at u as path, if it is one.
func fetchImage(u, dir, path string) error {
	req, err := http.NewRequest("GET", u, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "LiveTVHomeDVR/"+version)
	resp, err := imgClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, imgMaxBytes+1))
	if err != nil {
		return err
	}
	if len(b) > imgMaxBytes {
		return fmt.Errorf("bigger than %d MB", imgMaxBytes>>20)
	}
	ct := http.DetectContentType(b)
	if !strings.HasPrefix(ct, "image/") && !bytesLookLikeSVG(b[:min(len(b), 512)]) {
		return fmt.Errorf("not a picture (%s)", ct)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp" + strconv.Itoa(os.Getpid())
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// pruneImages deletes copies nobody has asked for in a month (at most once a day).
func pruneImages(dir string) {
	images.Lock()
	if time.Since(images.pruned) < 24*time.Hour {
		images.Unlock()
		return
	}
	images.pruned = time.Now()
	images.Unlock()
	list, _ := os.ReadDir(dir)
	for _, e := range list {
		if info, err := e.Info(); err == nil && time.Since(info.ModTime()) > imgUnused {
			// ModTime is last fetched; a picture still in use was fetched again within a week.
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}
