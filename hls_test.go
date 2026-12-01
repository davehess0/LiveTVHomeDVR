package main

import (
	"bytes"
	"context"
	"io"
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

// Some providers put a fake image header ahead of the video in each segment: the joined stream
// leaves it out, so it's MPEG-TS from its first byte.
func TestSegmentJunkLeftOut(t *testing.T) {
	ts := make([]byte, 188*4)
	for i := 0; i < len(ts); i += 188 {
		ts[i] = 0x47
		ts[i+1] = byte(i / 188)
	}
	junk := append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 60)...)
	mux := http.NewServeMux()
	mux.HandleFunc("/p.m3u8", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("#EXTM3U\n#EXT-X-TARGETDURATION:2\n#EXTINF:2,\na.png\n#EXTINF:2,\nb.png\n#EXT-X-ENDLIST\n"))
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { w.Write(append(append([]byte{}, junk...), ts...)) })
	srv := httptest.NewServer(mux)
	defer srv.Close()
	var out bytes.Buffer
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	copyStream(ctx, srv.URL+"/p.m3u8", &out, nil)
	want := append(append([]byte{}, ts...), ts...)
	if !bytes.Equal(out.Bytes(), want) {
		t.Errorf("wrote %d bytes starting %x, want the %d bytes of video only", out.Len(), out.Bytes()[:8], len(want))
	}
}

func TestFFLog(t *testing.T) {
	l := newFFLog()
	io.WriteString(l, `[info] Input #0, mpegts, from 'http://127.0.0.1:8866/live/hd-4.1':
[info]   Stream #0:0[0x31]: Video: mpeg2video (Main) ([2][0][0][0] / 0x0002), yuv420p(tv, top first), 1920x1080 [SAR 1:1 DAR 16:9], 29.97 fps
[info]   Stream #0:1[0x34](eng): Audio: ac3 ([129][0][0][0] / 0x0081), 48000 Hz, 5.1(side), fltp, 384 kb/s
[info] Stream mapping:
[info]   Stream #0:0 -> #0:0 (mpeg2video (native) -> h264 (libx264))
[info]   Stream #0:1 -> #0:1 (ac3 (native) -> aac (native))
[in#0 @ 0x7f] [error] Error opening input: Invalid data found when processing input
[fatal] Error opening input files: Invalid data found when processing input
`)
	if got, want := l.found(), "video mpeg2video, audio ac3 (mpeg2video → h264 (libx264); ac3 → aac)"; got != want {
		t.Errorf("found() = %q, want %q", got, want)
	}
	if got := l.errors(); !strings.HasPrefix(got, "[in#0 @ 0x7f] Error opening input") || !strings.Contains(got, "Error opening input files") || strings.Contains(got, "Stream") {
		t.Errorf("errors() = %q", got)
	}
}
