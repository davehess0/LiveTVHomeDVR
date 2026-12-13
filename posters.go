package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Posters: the guide's pictures are often wide or square, which tall poster tiles crop badly. When
// a show is recorded, the DVR looks up a real poster (TV series: TVmaze; movies: Wikipedia; both
// free, no account, sent only the title) and saves it as poster.jpg in the show's
// folder, where Plex and Jellyfin find it too. The recordings list then points at it
// (/api/recordings/{id}/poster), so Live TV Home and the web page show it. No sure match: the
// guide's picture stays.

const posterFile = "poster.jpg"

// posterSearch is where lookups go (tests point it at a fake).
var posterSearch = struct {
	tvmaze, wikipedia string
}{"https://api.tvmaze.com", "https://en.wikipedia.org"}

// wikiAgent: Wikipedia asks automated clients to say who they are.
var wikiAgent = "LiveTVHomeDVR/" + version + " (https://github.com/davehess0/LiveTVHomeDVR)"

// getJSONAs is getJSON with a User-Agent of its own.
func getJSONAs(ctx context.Context, u, agent string, v any) error {
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", agent)
	resp, err := apiClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(v)
}

var posterMisses = struct {
	sync.Mutex
	m map[string]time.Time // show folder → when no poster was found (tried again after a day)
}{m: map[string]time.Time{}}

// posterPath: where a recording's show keeps its poster.
func (a *App) posterPath(r Recording) string {
	if r.File == "" {
		return ""
	}
	return filepath.Join(a.recDir, filepath.Dir(r.File), posterFile)
}

func (a *App) hasPoster(r Recording) bool {
	p := a.posterPath(r)
	if p == "" {
		return false
	}
	st, err := os.Stat(p)
	return err == nil && st.Size() > 0
}

// fetchPoster finds and saves the poster for a recording's show, unless it has one already.
func (a *App) fetchPoster(ctx context.Context, r Recording) {
	path := a.posterPath(r)
	if path == "" || a.hasPoster(r) {
		return
	}
	folder := filepath.Dir(path)
	if _, err := os.Stat(folder); err != nil {
		return // nothing recorded there (yet)
	}
	posterMisses.Lock()
	missed, tried := posterMisses.m[folder]
	posterMisses.Unlock()
	if tried && time.Since(missed) < 24*time.Hour {
		return
	}
	movie := isMovie(Airing{Categories: r.Categories, SeriesID: r.SeriesID})
	src, err := findPoster(ctx, r.Title, movie)
	if err == nil && src != "" {
		err = savePoster(ctx, src, path)
	}
	if err != nil || src == "" {
		posterMisses.Lock()
		posterMisses.m[folder] = time.Now()
		posterMisses.Unlock()
		if err != nil && ctx.Err() == nil {
			ev("INFO", "%s: no poster (%v); the guide's picture is used", r.Title, err)
		}
		return
	}
	ev("DONE", "%s: poster saved", r.Title)
}

// backfillPosters looks up posters for shows recorded before there were posters (once at start,
// gently: a couple of seconds between lookups).
func (a *App) backfillPosters(ctx context.Context) {
	seen := map[string]bool{}
	for _, r := range a.recs.all() {
		if r.Status != "done" || r.File == "" || seen[filepath.Dir(r.File)] || a.hasPoster(r) {
			continue
		}
		seen[filepath.Dir(r.File)] = true
		a.fetchPoster(ctx, r)
		select {
		case <-ctx.Done():
			return
		case <-time.After(2 * time.Second):
		}
	}
}

var nonWord = regexp.MustCompile(`[^a-z0-9]+`)

// sameTitle compares titles loosely: case, punctuation and a leading "The" don't matter.
func sameTitle(a, b string) bool {
	n := func(s string) string {
		s = nonWord.ReplaceAllString(strings.ToLower(s), " ")
		s = strings.TrimSpace(s)
		s = strings.TrimPrefix(s, "the ")
		return strings.ReplaceAll(s, " ", "")
	}
	return n(a) != "" && n(a) == n(b)
}

// findPoster returns a poster's address for a title, or "" if there's no sure match (the title
// must match exactly, ignoring case and punctuation).
func findPoster(ctx context.Context, title string, movie bool) (string, error) {
	if movie {
		// Wikipedia's article on a film leads with its theatrical poster. "<title> (film)" first;
		// a disambiguation page (several films by that name) is no sure match.
		for _, page := range []string{title + " (film)", title} {
			var p struct {
				Type          string `json:"type"`
				Title         string `json:"title"`
				Description   string `json:"description"`
				OriginalImage *struct {
					Source        string `json:"source"`
					Width, Height int
				} `json:"originalimage"`
			}
			u := posterSearch.wikipedia + "/api/rest_v1/page/summary/" + url.PathEscape(strings.ReplaceAll(page, " ", "_"))
			if err := getJSONAs(ctx, u, wikiAgent, &p); err != nil {
				continue // no such page
			}
			name := strings.TrimSuffix(p.Title, " (film)")
			if i := strings.Index(name, " ("); i > 0 && strings.HasSuffix(name, " film)") {
				name = name[:i] // "A Star Is Born (2018 film)"
			}
			if p.Type != "standard" || !strings.Contains(strings.ToLower(p.Description), "film") || !sameTitle(name, title) {
				continue
			}
			if im := p.OriginalImage; im != nil && im.Source != "" && im.Height > im.Width {
				return im.Source, nil
			}
		}
		return "", nil
	}
	var shows []struct {
		Show struct {
			Name  string `json:"name"`
			Image *struct {
				Original string `json:"original"`
				Medium   string `json:"medium"`
			} `json:"image"`
		} `json:"show"`
	}
	if err := getJSON(ctx, posterSearch.tvmaze+"/search/shows?q="+url.QueryEscape(title), &shows); err != nil {
		return "", err
	}
	for _, s := range shows { // best match first
		if sameTitle(s.Show.Name, title) && s.Show.Image != nil {
			if s.Show.Image.Original != "" {
				return s.Show.Image.Original, nil
			}
			return s.Show.Image.Medium, nil
		}
	}
	return "", nil
}

// savePoster downloads an image to path (via a temporary file, so a half-written one never shows).
func savePoster(ctx context.Context, src, path string) error {
	req, err := http.NewRequestWithContext(ctx, "GET", src, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", wikiAgent)
	resp, err := apiClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("image: HTTP %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "" && !strings.HasPrefix(ct, "image/") {
		return errors.New("not an image: " + ct)
	}
	tmp := path + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	n, err := io.Copy(f, io.LimitReader(resp.Body, 10<<20))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil && n < 1000 {
		err = errors.New("the image was empty")
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}

// apiPoster: GET /api/recordings/{id}/poster, the show's poster.jpg.
func (a *App) apiPoster(w http.ResponseWriter, r *http.Request) {
	rec, ok := a.recs.get(r.PathValue("id"))
	if !ok || !a.hasPoster(rec) {
		http.NotFound(w, r)
		return
	}
	path := a.posterPath(rec)
	// poster.jpg can hold a PNG (some posters are): say what it really is.
	if f, err := os.Open(path); err == nil {
		head := make([]byte, 512)
		n, _ := f.Read(head)
		f.Close()
		w.Header().Set("Content-Type", http.DetectContentType(head[:n]))
	}
	w.Header().Set("Cache-Control", "max-age=86400")
	http.ServeFile(w, r, path)
}

// withPosters: the recordings list, with each recording that has a poster pointing at it (an
// address a player can load as is: absolute, with the API key if the server has one).
func (a *App) withPosters(r *http.Request, list []Recording) []Recording {
	base := baseURL(r)
	out := make([]Recording, len(list))
	for i, x := range list {
		if x.Status == "done" || x.Status == "recording" {
			if a.hasPoster(x) {
				x.Image = base + "/api/recordings/" + url.PathEscape(x.ID) + "/poster" + a.linkParam("?", "/api/recordings/"+x.ID+"/poster")
			}
		}
		out[i] = x
	}
	return out
}
