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

// The installable-app files are there, with the types browsers want, even with an API key set.
func TestAppFiles(t *testing.T) {
	a := testApp(t, nil)
	a.apiKey = "secret"
	h := a.routes()
	for p, ct := range appTypes {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", p, nil))
		if w.Code != 200 || w.Header().Get("Content-Type") != ct || w.Body.Len() == 0 {
			t.Errorf("%s: %d %q (%d bytes)", p, w.Code, w.Header().Get("Content-Type"), w.Body.Len())
		}
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/api/status", nil))
	if w.Code != 401 {
		t.Errorf("the API answered without its key: %d", w.Code)
	}
}
