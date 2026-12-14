package main

import (
	"bytes"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func pngBytes(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.White)
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestImages(t *testing.T) {
	pic := pngBytes(t)
	hits := 0
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		switch r.URL.Path {
		case "/logo.png":
			w.Write(pic)
		case "/page.html":
			w.Write([]byte("<!doctype html><html><body>not a picture</body></html>"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer up.Close()

	a := testApp(t, map[string][]Airing{"rewind": {{Start: 1, End: 1 << 40, Title: "Wings", Image: up.URL + "/logo.png"}}})
	a.byID["rewind"].Logo = up.URL + "/logo.png"
	a.byID["ant"].Logo = up.URL + "/page.html"
	h := a.routes()

	get := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		req := httptest.NewRequest("GET", path, nil)
		req.RemoteAddr = "192.168.1.20:5000" // from home
		h.ServeHTTP(w, req)
		return w
	}

	// The guide hands out addresses through the DVR, for logos and the shows' pictures.
	w := get("/api/guide?start=2&hours=1")
	var rows []struct {
		Channel Channel  `json:"channel"`
		Airings []Airing `json:"airings"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &rows); err != nil {
		t.Fatalf("%v: %d %s", err, w.Code, w.Body.String())
	}
	logo := map[string]string{}
	for _, r := range rows {
		logo[r.Channel.ID] = r.Channel.LogoImg
	}
	if !strings.HasPrefix(logo["rewind"], "/api/img/") || rows[0].Airings[0].Img != logo["rewind"] {
		t.Fatalf("logo %q, picture %q", logo["rewind"], rows[0].Airings[0].Img)
	}

	// The picture comes through, and the second time from the DVR's copy.
	for i := 0; i < 2; i++ {
		w = get(logo["rewind"])
		if w.Code != 200 || !bytes.Equal(w.Body.Bytes(), pic) || w.Header().Get("Content-Type") != "image/png" {
			t.Fatalf("got %d %s", w.Code, w.Header().Get("Content-Type"))
		}
	}
	if hits != 1 {
		t.Fatalf("fetched %d times, want once", hits)
	}

	// Something that isn't a picture isn't passed on.
	if w = get(logo["ant"]); w.Code != http.StatusBadGateway {
		t.Fatalf("a web page as a logo: got %d", w.Code)
	}
	// Only addresses the DVR handed out: an unknown hash, or anything that isn't one, is nothing.
	for _, p := range []string{"/api/img/" + imgHash("http://example.com/x.png"), "/api/img/..%2f..%2fsettings.json", "/api/img/xyz"} {
		if w = get(p); w.Code != 404 {
			t.Fatalf("%s: got %d", p, w.Code)
		}
	}
}

func TestImageLinksSigned(t *testing.T) {
	a := testApp(t, nil)
	a.apiKey = "secret-key"
	l := a.imgLink("http://example.com/logo.png")
	path, q, ok := strings.Cut(l, "?t=")
	if !ok || !validSignature(a.apiKey, path, q, time.Now()) {
		t.Fatalf("link %q isn't signed for its path", l)
	}
	if l != a.imgLink("http://example.com/logo.png") {
		t.Fatal("the same picture got a different address: the browser couldn't keep its copy")
	}
	if a.imgLink("file:///etc/passwd") != "" || a.imgLink("") != "" {
		t.Fatal("only http and https pictures")
	}
}
