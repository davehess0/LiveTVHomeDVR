package main

import (
	"encoding/json"
	"maps"
	"net/http"
	"path/filepath"
)

// Favorites marked in the DVR itself (the ☆ next to a channel in the guide), saved in
// <config>/favorites.json. They work for every source, IPTV too. For an HDHomeRun channel the
// choice made here wins over the mark from the HDHomeRun app; choosing the same as the tuner
// clears it, so later changes in the HDHomeRun app show again.

func (a *App) favoritesPath() string { return filepath.Join(a.cfgDir, "favorites.json") }

func (a *App) loadFavorites() error {
	m := map[string]bool{}
	if err := loadJSON(a.favoritesPath(), &m); err != nil {
		return err
	}
	a.mu.Lock()
	a.myFavs = m
	a.mu.Unlock()
	return nil
}

// isFavorite: the DVR's own choice if there is one, otherwise the tuner's. Call with a.mu held.
func (a *App) isFavorite(c *Channel) bool {
	if f, ok := a.myFavs[c.ID]; ok {
		return f
	}
	return c.Favorite
}

// PUT /api/channels/{id}/favorite {"favorite": true|false}
func (a *App) apiSetFavorite(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Favorite *bool `json:"favorite"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&body); err != nil || body.Favorite == nil {
		http.Error(w, `Send {"favorite": true} or {"favorite": false}`, http.StatusBadRequest)
		return
	}
	id := r.PathValue("id")
	a.favMu.Lock() // one change at a time, so the file always ends up with the last one
	defer a.favMu.Unlock()
	a.mu.Lock()
	c := a.byID[id]
	if c == nil {
		a.mu.Unlock()
		http.Error(w, "No such channel", http.StatusNotFound)
		return
	}
	if a.myFavs == nil {
		a.myFavs = map[string]bool{}
	}
	if *body.Favorite == c.Favorite {
		delete(a.myFavs, id)
	} else {
		a.myFavs[id] = *body.Favorite
	}
	save := maps.Clone(a.myFavs)
	served := a.servedChannel(c)
	a.mu.Unlock()
	if err := saveJSON(a.favoritesPath(), save); err != nil {
		http.Error(w, "Couldn't save the favorites: "+err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, served)
}
