package main

import (
	"strings"
	"testing"
)

func TestParseEDL(t *testing.T) {
	got := parseEDL(strings.NewReader("612.41\t733.20\t0\n0.00\t31.50\t0\n\nbad line\n900\t880\t0\n1400.1 1520.9 3\n"))
	want := [][2]float64{{0, 31.5}, {612.41, 733.2}, {1400.1, 1520.9}}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("break %d: %v, want %v", i, got[i], want[i])
		}
	}
}

func TestSaneBreaks(t *testing.T) {
	// A 35-minute recording: a detector thrown by Pluto's jumping clock reported a 26-hour break.
	got := saneBreaks([][2]float64{{0, 95}, {34.67, 95353.55}, {600, 780}, {1900, 2500}, {2300, 2390}}, 2100)
	want := [][2]float64{{0, 95}, {600, 780}, {2300, 2390}}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("break %d: %v, want %v", i, got[i], want[i])
		}
	}
}

func TestParseFrameRate(t *testing.T) {
	cases := []struct {
		out  string
		want float64
	}{
		{"Input #0, mpegts, from 'x.ts':\n  Duration: 00:35:01.20, start: 1.4, bitrate: 2100 kb/s\n" +
			"  Program 1\n    Stream #0:0[0x102]: Video: h264 (High) ([27][0][0][0] / 0x001B), yuv420p(tv, bt709, progressive), 1280x720 [SAR 1:1 DAR 16:9], 29.97 fps, 29.97 tbr, 90k tbn\n" +
			"    Stream #0:1[0x101](und): Audio: aac (LC), 48000 Hz, stereo, fltp\n" +
			"    Stream #0:2[0x100]: Video: h264 (Main), yuv420p, 1920x1080, 30 fps, 30 tbr, 90k tbn\n", 29.97},
		{"  Stream #0:0: Video: mpeg2video (Main), yuv420p(tv, top first), 1920x1080 [SAR 1:1 DAR 16:9], 59.94 fps, 59.94 tbr, 90k tbn\n", 59.94},
		{"  Stream #0:0[0x100]: Video: h264, none, 90k tbn\n  Stream #0:1: Audio: aac, 48000 Hz, 25 fps\n", 0},
		{"No such file or directory\n", 0},
	}
	for _, c := range cases {
		if got := parseFrameRate(c.out); got != c.want {
			t.Errorf("parseFrameRate(%q) = %v, want %v", c.out, got, c.want)
		}
	}
}
