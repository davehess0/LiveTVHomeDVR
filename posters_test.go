package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSameTitle(t *testing.T) {
	for _, c := range []struct {
		a, b string
		same bool
	}{
		{"Home Improvement", "home improvement", true},
		{"The Office", "Office", true},
		{"Grey's Anatomy", "Greys Anatomy", true},
		{"Creed III", "Creed II", false},
		{"", "", false},
	} {
		if sameTitle(c.a, c.b) != c.same {
			t.Errorf("sameTitle(%q, %q) = %v", c.a, c.b, !c.same)
		}
	}
}

// A recorded series gets TVmaze's poster and a movie iTunes', saved as poster.jpg in the show's
// folder; the recordings list points at it; the folder goes when its last recording does.
func TestPosters(t *testing.T) {
	jpeg := append([]byte{0xFF, 0xD8, 0xFF}, bytes.Repeat([]byte{1}, 2000)...)
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/search/shows":
			json.NewEncoder(w).Encode([]any{
				map[string]any{"show": map[string]any{"name": "Home Improvement 2", "image": map[string]any{"original": srv.URL + "/wrong.jpg"}}},
				map[string]any{"show": map[string]any{"name": "Home Improvement", "image": map[string]any{"original": srv.URL + "/hi.jpg"}}},
			})
		case r.URL.Path == "/search":
			json.NewEncoder(w).Encode(map[string]any{"results": []any{
				map[string]any{"trackName": "Creed III", "artworkUrl100": srv.URL + "/creed/100x100bb.jpg"},
			}})
		case strings.HasSuffix(r.URL.Path, ".jpg"):
			if r.URL.Path == "/wrong.jpg" || r.URL.Path == "/creed/100x100bb.jpg" {
				t.Errorf("fetched %s", r.URL.Path)
			}
			w.Header().Set("Content-Type", "image/jpeg")
			w.Write(jpeg)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	defer func(s struct{ tvmaze, itunes string }) { posterSearch = s }(posterSearch)
	posterSearch.tvmaze, posterSearch.itunes = srv.URL, srv.URL

	a := testApp(t, nil)
	add := func(id, title, file string, cats []string) Recording {
		os.MkdirAll(filepath.Join(a.recDir, filepath.Dir(file)), 0o755)
		os.WriteFile(filepath.Join(a.recDir, file), []byte("ts"), 0o644)
		r := &Recording{ID: id, Title: title, Status: "done", File: file, Categories: cats, Start: 1, End: 2}
		a.recs.items[id] = r
		return *r
	}
	hi := add("r1", "Home Improvement", "Home Improvement/HI - S06E18.ts", []string{"Series"})
	creed := add("r2", "Creed III", "Creed III/Creed III.ts", []string{"Movie"})
	a.fetchPoster(context.Background(), hi)
	a.fetchPoster(context.Background(), creed)
	for _, f := range []string{"Home Improvement/poster.jpg", "Creed III/poster.jpg"} {
		if b, err := os.ReadFile(filepath.Join(a.recDir, f)); err != nil || !bytes.Equal(b, jpeg) {
			t.Errorf("%s not saved (%v)", f, err)
		}
	}

	srv2 := httptest.NewServer(a.routes())
	defer srv2.Close()
	resp, err := http.Get(srv2.URL + "/api/recordings")
	if err != nil {
		t.Fatal(err)
	}
	var list []Recording
	json.NewDecoder(resp.Body).Decode(&list)
	resp.Body.Close()
	for _, r := range list {
		if want := srv2.URL + "/api/recordings/" + r.ID + "/poster"; r.Image != want {
			t.Errorf("%s image = %q, want %q", r.Title, r.Image, want)
			continue
		}
		pr, err := http.Get(r.Image)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(pr.Body)
		pr.Body.Close()
		if !bytes.Equal(b, jpeg) {
			t.Errorf("%s poster: HTTP %d, %d bytes", r.Title, pr.StatusCode, len(b))
		}
	}

	if err := a.deleteRecording("r1"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(a.recDir, "Home Improvement")); !os.IsNotExist(err) {
		t.Errorf("the show's folder is still there (%v)", err)
	}
}
