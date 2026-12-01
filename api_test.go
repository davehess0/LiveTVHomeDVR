package main

import (
	"net/http/httptest"
	"strings"
	"testing"
)

// The page reads these with .map(): with nothing set up they must be [] (not null).
func TestEmptyListsAreLists(t *testing.T) {
	a := testApp(t, nil)
	a.channels = nil
	h := a.routes()
	for path, want := range map[string]string{
		"/api/rules":      "[]",
		"/api/channels":   "[]",
		"/api/sources":    "[]",
		"/api/recordings": "[]",
		"/api/events":     "[",
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if got := strings.TrimSpace(w.Body.String()); !strings.HasPrefix(got, want) {
			t.Errorf("%s = %s, want it to start %s", path, got, want)
		}
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/api/status", nil))
	if !strings.Contains(w.Body.String(), `"sources":[]`) {
		t.Errorf("status has no empty sources list: %s", w.Body.String())
	}
}
