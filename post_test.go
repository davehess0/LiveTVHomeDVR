package main

import (
	"context"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// With ffmpeg installed (the GitHub test run installs it): a made-up "broadcast" with a commercial
// break (black, silent moments every 30 s from 60 s to 180 s) is found, and converts to H.264.
func TestCommercialsAndConversion(t *testing.T) {
	ff := ffmpegPath()
	if ff == "" {
		t.Skip("ffmpeg isn't installed")
	}
	dir := t.TempDir()
	src := filepath.Join(dir, "show.ts")
	ad := "between(t,59.5,180.5)*lt(mod(t+0.3,30),0.6)" // black + silent for 0.6 s at 60, 90 … 180 s
	cmd := exec.Command(ff, "-hide_banner", "-nostdin", "-y",
		"-f", "lavfi", "-i", "testsrc2=size=320x240:rate=25:duration=240",
		"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000:duration=240",
		"-vf", "drawbox=c=black:t=fill:enable='"+ad+"'", "-af", "volume=volume=0:enable='"+ad+"'",
		"-c:v", "mpeg2video", "-q:v", "8", "-c:a", "ac3", "-f", "mpegts", src)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("making the sample: %v\n%s", err, out)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	breaks, _, err := detectCommercials(ctx, ff, src)
	if err != nil {
		t.Fatal(err)
	}
	if len(breaks) != 1 || math.Abs(breaks[0][0]-60) > 2 || math.Abs(breaks[0][1]-180) > 2 {
		t.Errorf("breaks = %v, want one from about 60 to 180 s", breaks)
	}
	before := fileSize(src)
	if err := convertH264(ctx, ff, src, "cpu", func(int) {}); err != nil {
		t.Fatal(err)
	}
	if fileSize(src) == 0 || fileSize(src) == before {
		t.Errorf("not converted: %d bytes before, %d after", before, fileSize(src))
	}
	if d := mediaDuration(ctx, ff, src); math.Abs(d-240) > 2 {
		t.Errorf("converted file is %.1f s long, want 240", d)
	}
}

// A cut Pluto recording is pieces whose clocks each start again near 0, joined byte for byte.
// After restampTS the file's timestamps run straight through, so its length is the pieces' total.
func TestRestampJoinedPieces(t *testing.T) {
	ff := ffmpegPath()
	if ff == "" {
		t.Skip("ffmpeg isn't installed")
	}
	dir := t.TempDir()
	var joined []byte
	for i, sec := range []string{"40", "30", "50"} {
		p := filepath.Join(dir, fmt.Sprintf("piece%d.ts", i))
		cmd := exec.Command(ff, "-hide_banner", "-nostdin", "-y",
			"-f", "lavfi", "-i", "testsrc2=size=320x240:rate=30:duration="+sec,
			"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000:duration="+sec,
			"-c:v", "libx264", "-preset", "ultrafast", "-g", "30", "-c:a", "aac", "-f", "mpegts", p)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("making piece %d: %v\n%s", i, err, out)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		joined = append(joined, b...)
	}
	src := filepath.Join(dir, "cut.ts")
	if err := os.WriteFile(src, joined, 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if d := mediaDuration(ctx, ff, src); math.Abs(d-120) < 5 {
		t.Fatalf("the joined sample already reads as %.1f s: it doesn't test anything", d)
	}
	if err := restampTS(ctx, ff, src); err != nil {
		t.Fatal(err)
	}
	if d := mediaDuration(ctx, ff, src); math.Abs(d-120) > 3 {
		t.Errorf("restamped file is %.1f s long, want 120", d)
	}
}

// A recording whose file is gone isn't run through ffmpeg: the event log says the file is missing.
func TestPostProcessMissingFile(t *testing.T) {
	a := testApp(t, nil)
	a.settings.DetectCommercials = true
	a.recs.items["r1"] = &Recording{ID: "r1", Title: "South Park", Episode: "S04E07", Status: "done", File: "South Park/gone.ts", Start: 1, End: 2}
	a.postProcess(context.Background(), "r1")
	found := false
	for _, e := range recentEvents(5) {
		if strings.Contains(e.Text, "South Park S04E07: its file isn't in the recordings folder") {
			found = true
		}
		if strings.Contains(e.Text, "couldn't look for commercials") {
			t.Errorf("ran ffmpeg on a missing file: %s", e.Text)
		}
	}
	if !found {
		t.Error("no event saying the file is missing")
	}
	if r, _ := a.recs.get("r1"); r.Post != "" {
		t.Errorf("still shows %q", r.Post)
	}
}

// Pluto recordings with the ads only marked (not cut) are restamped too, and once restamped they're
// not cut any more: the markers are byte positions in the file as it was recorded.
func TestRestampUncutPluto(t *testing.T) {
	clips := []ClipRun{{Clip: "show", From: 0, To: 100}, {Clip: "ad", From: 100, To: 120}}
	if !needsRestamp(Recording{Clips: clips}) {
		t.Error("an uncut recording of Pluto's pieces should be restamped")
	}
	if !needsRestamp(Recording{Cut: true}) {
		t.Error("a cut recording should be restamped")
	}
	if needsRestamp(Recording{Clips: clips, Restamped: true}) || needsRestamp(Recording{}) {
		t.Error("restamped, or not Pluto's pieces: nothing to do")
	}
	a := &App{}
	a.settings.CutCommercials = true
	if !a.wantsCut(Recording{Clips: clips}) {
		t.Error("should cut an uncut recording with markers")
	}
	if a.wantsCut(Recording{Clips: clips, Restamped: true}) {
		t.Error("shouldn't cut a restamped recording: its markers no longer match the file")
	}
}
