package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// A favorite added in the HDHomeRun app shows on the DVR within minutes, without a full reload.
func TestSyncFavorites(t *testing.T) {
	fav := 0
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/discover.json":
			json.NewEncoder(w).Encode(map[string]any{"DeviceID": "ABC", "LineupURL": srv.URL + "/lineup.json"})
		case "/lineup.json":
			json.NewEncoder(w).Encode([]map[string]any{
				{"GuideNumber": "4.1", "GuideName": "WDAF", "Favorite": fav, "URL": "http://x/auto/v4.1"},
				{"GuideNumber": "5.1", "GuideName": "KCTV", "Favorite": 1, "URL": "http://x/auto/v5.1"},
			})
		}
	}))
	defer srv.Close()
	a := testApp(t, nil)
	a.settings.Sources = []Source{{ID: "hd1", Kind: "hdhomerun", Name: "HDHomeRun", URL: srv.URL}}
	a.channels = []*Channel{
		{ID: "hdhr-ABC-4.1", Number: "4.1", Name: "WDAF", Source: "hd1"},
		{ID: "hdhr-ABC-5.1", Number: "5.1", Name: "KCTV", Source: "hd1", Favorite: true},
	}
	if a.syncFavorites(context.Background()) {
		t.Error("asked for a reload, but the tuner's channels are the same")
	}
	if a.channels[0].Favorite {
		t.Fatal("4.1 isn't a favorite yet")
	}
	fav = 1
	a.syncFavorites(context.Background())
	if !a.channels[0].Favorite || !a.channels[1].Favorite {
		t.Errorf("favorites now: 4.1 %v, 5.1 %v; want both", a.channels[0].Favorite, a.channels[1].Favorite)
	}
	a.channels = a.channels[:1] // the tuner has a channel the DVR doesn't: a rescan
	if !a.syncFavorites(context.Background()) {
		t.Error("a new channel on the tuner should ask for a full reload")
	}
}
