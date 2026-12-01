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
	iptv := strings.Join(watchArgs(watchInput{url: "https://p/x.m3u8", live: true, h264: true, isHLS: true}, "/tmp/s", true), " ")
	if !strings.Contains(iptv, "-c:v copy") || strings.Contains(iptv, "vaapi") {
		t.Errorf("an H.264 source should only have its sound converted: %s", iptv)
	}
	gpu := strings.Join(watchArgs(watchInput{url: "/r.ts", seek: 90}, "/tmp/s", true), " ")
	for _, want := range []string{"h264_vaapi", "-ss 90.0", "event"} {
		if !strings.Contains(gpu, want) {
			t.Errorf("recording on Intel graphics lacks %q: %s", want, gpu)
		}
	}
}
