package main

import (
	"context"
	"math"
	"os/exec"
	"path/filepath"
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
	breaks, err := detectCommercials(ctx, ff, src)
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
