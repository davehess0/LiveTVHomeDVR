package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// A provider with a master playlist (two qualities) whose best variant lists three segments.
func hlsProvider() *httptest.Server {
	mux := http.NewServeMux()
	mux.HandleFunc("/live/master.m3u8", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=800000\nlow/index.m3u8\n#EXT-X-STREAM-INF:BANDWIDTH=4000000,RESOLUTION=1920x1080\nhigh/index.m3u8\n"))
	})
	mux.HandleFunc("/live/high/index.m3u8", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("#EXTM3U\n#EXT-X-TARGETDURATION:2\n#EXT-X-MEDIA-SEQUENCE:10\n#EXTINF:2,\nseg10.ts\n#EXTINF:2,\nseg11.ts\n#EXTINF:2,\n/abs/seg12.ts\n#EXT-X-ENDLIST\n"))
	})
	mux.HandleFunc("/live/high/", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("[" + r.URL.Path + "]")) })
	mux.HandleFunc("/abs/", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("[" + r.URL.Path + "]")) })
	mux.HandleFunc("/live/low/", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("LOW")) })
	return httptest.NewServer(mux)
}

func TestHLSToContinuousStream(t *testing.T) {
	srv := hlsProvider()
	defer srv.Close()
	var out bytes.Buffer
	var counted int64
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err := copyStream(ctx, srv.URL+"/live/master.m3u8", &out, func(n int64) { counted += n })
	if err == nil || !strings.Contains(err.Error(), "ended") {
		t.Fatalf("err = %v, want the stream to end after its last segment", err)
	}
	want := "[/live/high/seg10.ts][/live/high/seg11.ts][/abs/seg12.ts]"
	if out.String() != want {
		t.Errorf("wrote %q, want %q (best quality, segments in order)", out.String(), want)
	}
	if counted != int64(len(want)) {
		t.Errorf("counted %d bytes, wrote %d", counted, len(want))
	}
}

func TestRewriteHLS(t *testing.T) {
	base, _ := url.Parse("https://cdn.example.com/a/b/master.m3u8?token=1")
	in := "#EXTM3U\n#EXT-X-KEY:METHOD=AES-128,URI=\"key.bin\"\n#EXT-X-STREAM-INF:BANDWIDTH=1\nv1/index.m3u8\n"
	got := rewriteHLS(in, base)
	for _, want := range []string{`URI="https://cdn.example.com/a/b/key.bin"`, "https://cdn.example.com/a/b/v1/index.m3u8"} {
		if !strings.Contains(got, want) {
			t.Errorf("rewritten playlist lacks %s:\n%s", want, got)
		}
	}
}
