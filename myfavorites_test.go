package main

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

// A ☆ in the DVR marks any channel a favorite; it wins over the HDHomeRun app's mark, choosing the same
// as the tuner hands it back, and the choices are kept across a restart.
func TestMyFavorites(t *testing.T) {
	a := testApp(t, map[string][]Airing{})
	a.byID["ant"].Favorite = true // marked in the HDHomeRun app
	h := a.routes()
	do := func(method, path, body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.RemoteAddr = "192.168.1.20:5000"
		h.ServeHTTP(w, req)
		return w
	}
	favs := func() map[string]bool {
		var cs []Channel
		if err := json.Unmarshal(do("GET", "/api/channels", "").Body.Bytes(), &cs); err != nil {
			t.Fatal(err)
		}
		m := map[string]bool{}
		for _, c := range cs {
			m[c.ID] = c.Favorite
		}
		return m
	}

	if f := favs(); f["rewind"] || !f["ant"] {
		t.Fatalf("to start: %v; want only ant", f)
	}
	if w := do("PUT", "/api/channels/rewind/favorite", `{"favorite": true}`); w.Code != 200 || !strings.Contains(w.Body.String(), `"favorite":true`) {
		t.Fatalf("star rewind: %d %s", w.Code, w.Body)
	}
	if w := do("PUT", "/api/channels/ant/favorite", `{"favorite": false}`); w.Code != 200 {
		t.Fatalf("unstar ant: %d %s", w.Code, w.Body)
	}
	if f := favs(); !f["rewind"] || f["ant"] {
		t.Fatalf("after: %v; want only rewind", f)
	}
	// The guide says the same.
	if g := do("GET", "/api/guide?start=1&hours=1", "").Body.String(); !strings.Contains(g, `"id":"rewind"`) || strings.Count(g, `"favorite":true`) != 1 {
		t.Errorf("guide: %s", g)
	}

	// Kept across a restart.
	b := testApp(t, nil)
	b.cfgDir = a.cfgDir
	b.byID["ant"].Favorite = true
	if err := b.loadFavorites(); err != nil {
		t.Fatal(err)
	}
	b.mu.RLock()
	if !b.isFavorite(b.byID["rewind"]) || b.isFavorite(b.byID["ant"]) {
		t.Errorf("after a restart: %v", b.myFavs)
	}
	b.mu.RUnlock()

	// Starring ant again matches the tuner: the DVR forgets its own choice, so the HDHomeRun app rules again.
	do("PUT", "/api/channels/ant/favorite", `{"favorite": true}`)
	if _, ok := a.myFavs["ant"]; ok {
		t.Errorf("ant still has its own choice: %v", a.myFavs)
	}
	a.byID["ant"].Favorite = false // unmarked in the HDHomeRun app
	if favs()["ant"] {
		t.Error("ant should follow the HDHomeRun app again")
	}

	if w := do("PUT", "/api/channels/nope/favorite", `{"favorite": true}`); w.Code != 404 {
		t.Errorf("unknown channel: %d", w.Code)
	}
	if w := do("PUT", "/api/channels/rewind/favorite", `{}`); w.Code != 400 {
		t.Errorf("no value: %d", w.Code)
	}
}
