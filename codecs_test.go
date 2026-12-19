package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"testing"
	"time"
)

// A channel's video is remembered when it's watched, kept for 30 days, and forgotten if it turns
// out wrong; nothing is saved for a stream that didn't open.
func TestRememberCodec(t *testing.T) {
	a := &App{cfgDir: t.TempDir()}
	if err := a.loadCodecs(); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if _, ok := knownH264("m3u-1-1", now); ok {
		t.Fatal("a channel never watched has no answer")
	}
	a.rememberCodec("m3u-1-1", true)
	a.rememberCodec("m3u-1-2", false)
	codecs.Lock()
	codecs.m = nil
	codecs.Unlock()
	if err := a.loadCodecs(); err != nil { // saved and read back
		t.Fatal(err)
	}
	if h, ok := knownH264("m3u-1-1", now); !ok || !h {
		t.Errorf("m3u-1-1: %v %v, want H.264", h, ok)
	}
	if h, ok := knownH264("m3u-1-2", now); !ok || h {
		t.Errorf("m3u-1-2: %v %v, want converted", h, ok)
	}
	if _, ok := knownH264("m3u-1-1", now.Add(codecRecheck+time.Hour)); ok {
		t.Error("after 30 days a channel is looked at again")
	}
	a.forgetCodec("m3u-1-1")
	if _, ok := knownH264("m3u-1-1", now); ok {
		t.Error("forgotten, but still known")
	}
}

// With ffmpeg: the look at a stream tells H.264 from other video, and a stream that doesn't open.
func TestProbeCodec(t *testing.T) {
	ff := ffmpegPath()
	if ff == "" {
		t.Skip("ffmpeg isn't installed")
	}
	dir := t.TempDir()
	ctx := context.Background()
	if h, found := probeCodec(ctx, ff, sample(t, ff, dir, "h264.ts", "libx264", 2), ""); !h || !found {
		t.Errorf("H.264 sample: %v %v", h, found)
	}
	if h, found := probeCodec(ctx, ff, sample(t, ff, dir, "mpeg2.ts", "mpeg2video", 2), ""); h || !found {
		t.Errorf("MPEG-2 sample: %v %v", h, found)
	}
	if _, found := probeCodec(ctx, ff, filepath.Join(dir, "missing.ts"), ""); found {
		t.Error("a stream that didn't open has no answer")
	}
}

func sample(t *testing.T, ff, dir, name, codec string, secs int) string {
	t.Helper()
	path := filepath.Join(dir, name)
	args := []string{"-hide_banner", "-nostdin", "-y", "-f", "lavfi", "-i", "testsrc2=size=320x180:rate=30:duration=" + strconv.Itoa(secs),
		"-f", "lavfi", "-i", "sine=frequency=440:duration=" + strconv.Itoa(secs), "-c:v", codec}
	if codec == "libx264" {
		args = append(args, "-g", "30")
	}
	if out, err := exec.Command(ff, append(args, "-c:a", "aac", "-f", "mpegts", path)...).CombinedOutput(); err != nil {
		t.Fatalf("making %s: %v\n%s", name, err, out)
	}
	return path
}

// With ffmpeg: live video starts with 1-second pieces, then 4-second ones.
func TestShortFirstSegments(t *testing.T) {
	ff := ffmpegPath()
	if ff == "" {
		t.Skip("ffmpeg isn't installed")
	}
	dir := t.TempDir()
	for _, in := range []watchInput{
		{url: sample(t, ff, dir, "mpeg2.ts", "mpeg2video", 14), live: true},         // converted
		{url: sample(t, ff, dir, "h264.ts", "libx264", 14), live: true, h264: true}, // passed on (key frame each second)
	} {
		out := filepath.Join(dir, "out"+strconv.FormatBool(in.h264))
		os.MkdirAll(out, 0o755)
		if b, err := exec.Command(ff, watchArgs(in, out, false)...).CombinedOutput(); err != nil {
			t.Fatalf("%v\n%s", err, b)
		}
		pl, _ := os.ReadFile(filepath.Join(out, "index.m3u8"))
		var durs []float64
		for _, m := range regexp.MustCompile(`#EXTINF:([\d.]+)`).FindAllStringSubmatch(string(pl), -1) {
			d, _ := strconv.ParseFloat(m[1], 64)
			durs = append(durs, d)
		}
		if len(durs) < 3 || durs[0] > 1.5 || durs[1] > 1.5 {
			t.Errorf("h264=%v: the first pieces should be about a second: %v", in.h264, durs)
		}
		if !in.h264 && (len(durs) < 6 || durs[4] < 3.5) {
			t.Errorf("converted: after 4 seconds the pieces should be 4 seconds long: %v", durs)
		}
	}
}
