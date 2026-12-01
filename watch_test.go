package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// With ffmpeg (the GitHub test run installs it): a broadcast-style recording (MPEG-2 + AC-3) plays in
// the browser as HLS with H.264 video and AAC sound, from where it was left off.
func TestWatchRecordingInBrowser(t *testing.T) {
	ff := ffmpegPath()
	if ff == "" {
		t.Skip("ffmpeg isn't installed")
	}
	a := testApp(t, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a.ctx = ctx
	src := filepath.Join(a.recDir, "show.ts")
	if out, err := exec.Command(ff, "-hide_banner", "-nostdin", "-y", "-f", "lavfi", "-i", "testsrc2=size=640x360:rate=30:duration=40",
		"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000:duration=40",
		"-c:v", "mpeg2video", "-q:v", "6", "-c:a", "ac3", "-f", "mpegts", src).CombinedOutput(); err != nil {
		t.Fatalf("making the sample: %v\n%s", err, out)
	}
	a.recs.items["r1"] = &Recording{ID: "r1", Title: "Show", Status: "done", File: "show.ts", Start: 1, End: 41}
	srv := httptest.NewServer(a.routes())
	defer srv.Close()

	resp, err := http.Post(srv.URL+"/api/watch", "application/json", strings.NewReader(`{"recordingId":"r1","start":10}`))
	if err != nil {
		t.Fatal(err)
	}
	var started struct{ ID, URL string }
	json.NewDecoder(resp.Body).Decode(&started)
	resp.Body.Close()
	if started.URL == "" {
		t.Fatalf("no stream address (HTTP %d)", resp.StatusCode)
	}

	get := func(u string) (string, int) {
		r, err := http.Get(srv.URL + u)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		b, _ := io.ReadAll(r.Body)
		return string(b), r.StatusCode
	}
	playlist, code := get(started.URL)
	if code != 200 || !strings.Contains(playlist, "seg00000.ts") {
		t.Fatalf("playlist (HTTP %d):\n%s", code, playlist)
	}
	seg, code := get("/watch/" + started.ID + "/seg00000.ts")
	if code != 200 || len(seg) < 1000 {
		t.Fatalf("first segment: HTTP %d, %d bytes", code, len(seg))
	}
	segFile := filepath.Join(t.TempDir(), "seg.ts")
	os.WriteFile(segFile, []byte(seg), 0o644)
	info, _ := exec.Command(ff, "-hide_banner", "-i", segFile).CombinedOutput()
	if !strings.Contains(string(info), "Video: h264") || !strings.Contains(string(info), "Audio: aac") {
		t.Errorf("segment isn't H.264 + AAC:\n%s", info)
	}

	// Closing the player ends the session and removes its files.
	req, _ := http.NewRequest("DELETE", srv.URL+"/api/watch/"+started.ID, nil)
	http.DefaultClient.Do(req)
	time.Sleep(500 * time.Millisecond)
	if _, code := get(started.URL); code != 404 {
		t.Errorf("the stream still answers after closing: HTTP %d", code)
	}
}

func TestWatchArgs(t *testing.T) {
	live := strings.Join(watchArgs(watchInput{url: "http://x/live/a", live: true}, "/tmp/s", false), " ")
	for _, want := range []string{"libx264", "-c:a aac", "delete_segments", "yadif"} {
		if !strings.Contains(live, want) {
			t.Errorf("live antenna command lacks %q: %s", want, live)
		}
	}
	iptv := strings.Join(watchArgs(watchInput{url: "http://127.0.0.1:8866/live/m3u-1", live: true, h264: true}, "/tmp/s", true), " ")
	if !strings.Contains(iptv, "-c:v copy") || strings.Contains(iptv, "vaapi") {
		t.Errorf("an H.264 source should only have its sound converted: %s", iptv)
	}
	gpu := strings.Join(watchArgs(watchInput{url: "/r.ts", seek: 90}, "/tmp/s", true), " ")
	for _, want := range []string{"h264_vaapi", "-ss 90.0", "event", "-sei timing+recovery_point"} {
		if !strings.Contains(gpu, want) {
			t.Errorf("recording on Intel graphics lacks %q: %s", want, gpu)
		}
	}
}

// With ffmpeg: an IPTV channel that sends HLS plays in the browser, through the DVR's own live stream.
func TestWatchHLSChannelInBrowser(t *testing.T) {
	ff := ffmpegPath()
	if ff == "" {
		t.Skip("ffmpeg isn't installed")
	}
	hlsDir := t.TempDir()
	if out, err := exec.Command(ff, "-hide_banner", "-nostdin", "-y", "-f", "lavfi", "-i", "testsrc2=size=640x360:rate=30:duration=30",
		"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000:duration=30",
		"-c:v", "libx264", "-g", "60", "-c:a", "aac", "-f", "hls", "-hls_time", "2", "-hls_list_size", "0",
		filepath.Join(hlsDir, "index.m3u8")).CombinedOutput(); err != nil {
		t.Fatalf("making the sample: %v\n%s", err, out)
	}
	provider := httptest.NewServer(http.FileServer(http.Dir(hlsDir)))
	defer provider.Close()

	a := testApp(t, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a.ctx = ctx
	a.tuners.setLimits(map[string]int{"m3u-1": 2})
	ch := &Channel{ID: "m3u-1-5", Number: "1005", Name: "Pluto Movies", Source: "m3u-1", HLS: true, Upstream: provider.URL + "/index.m3u8"}
	a.channels = append(a.channels, ch)
	a.byID[ch.ID] = ch
	srv := httptest.NewServer(a.routes())
	defer srv.Close()
	a.listen = srv.Listener.Addr().String()

	resp, err := http.Post(srv.URL+"/api/watch", "application/json", strings.NewReader(`{"channelId":"m3u-1-5"}`))
	if err != nil {
		t.Fatal(err)
	}
	var started struct{ ID, URL string }
	json.NewDecoder(resp.Body).Decode(&started)
	resp.Body.Close()
	if started.URL == "" {
		t.Fatalf("no stream address (HTTP %d)", resp.StatusCode)
	}
	r, err := http.Get(srv.URL + started.URL)
	if err != nil {
		t.Fatal(err)
	}
	playlist, _ := io.ReadAll(r.Body)
	r.Body.Close()
	if r.StatusCode != 200 || !strings.Contains(string(playlist), ".ts") {
		t.Fatalf("playlist (HTTP %d):\n%s", r.StatusCode, playlist)
	}
	r, err = http.Get(srv.URL + "/watch/" + started.ID + "/seg00000.ts")
	if err != nil {
		t.Fatal(err)
	}
	seg, _ := io.ReadAll(r.Body)
	r.Body.Close()
	segFile := filepath.Join(t.TempDir(), "seg.ts")
	os.WriteFile(segFile, seg, 0o644)
	info, _ := exec.Command(ff, "-hide_banner", "-i", segFile).CombinedOutput()
	if !strings.Contains(string(info), "Video: h264") || !strings.Contains(string(info), "Audio: aac") {
		t.Errorf("segment isn't H.264 + AAC:\n%s", info)
	}
}

// With ffmpeg: a channel that never sends anything stops with a reason, rather than the page waiting forever.
func TestWatchSaysWhenNothingArrives(t *testing.T) {
	ff := ffmpegPath()
	if ff == "" {
		t.Skip("ffmpeg isn't installed")
	}
	silent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp2t")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer silent.Close()
	defer func(d time.Duration) { startLimit = d }(startLimit)
	startLimit = 3 * time.Second

	a := testApp(t, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a.ctx = ctx
	a.tuners.setLimits(map[string]int{"hdhr1": 1})
	ch := &Channel{ID: "hd-2.1", Number: "2.1", Name: "CBS", Source: "hdhr1", Upstream: silent.URL}
	a.channels = append(a.channels, ch)
	a.byID[ch.ID] = ch
	srv := httptest.NewServer(a.routes())
	defer srv.Close()
	a.listen = srv.Listener.Addr().String()

	resp, err := http.Post(srv.URL+"/api/watch", "application/json", strings.NewReader(`{"channelId":"hd-2.1"}`))
	if err != nil {
		t.Fatal(err)
	}
	var started struct{ ID string }
	json.NewDecoder(resp.Body).Decode(&started)
	resp.Body.Close()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		r, err := http.Get(srv.URL + "/api/watch/" + started.ID)
		if err != nil {
			t.Fatal(err)
		}
		var s struct {
			Running bool
			Error   string
		}
		json.NewDecoder(r.Body).Decode(&s)
		r.Body.Close()
		if !s.Running {
			if !strings.Contains(s.Error, "nothing arrived") {
				t.Errorf("stopped, but the reason is %q", s.Error)
			}
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Error("still waiting after 20 s")
}
