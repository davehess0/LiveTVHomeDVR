package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Segment addresses as Pluto's Comedy Central sent them (Dec 2026): the episode's two acts, and the
// ads between them.
const (
	act1 = "https://siloh-ns1.plutotv.net/119_Comedy_Central_RS/clip/5f061604b7598e001a74f848_South_Park_Fat_Camp_S4E415/720pDRM/20230607_100001/hls/0-496748/hls_600-00026.ts"
	act2 = "https://siloh-ns1.plutotv.net/119_Comedy_Central_RS/clip/5f061604b7598e001a74f848_South_Park_Fat_Camp_S4E415/720pDRM/20230607_100001/hls/496749-813387/hls_600-00001.ts"
	ad1  = "https://siloh-ns1.plutotv.net/mp4/v1/c(ts)/h(default)/max(6)/rev(1)/p(d50%2F6aff82939d3acb8ab6b03e9f%2F720p%2Fvideo_600)/seg-1.ts"
	ad2  = "https://siloh-ns1.plutotv.net/v1/mp4/c(ts)/h(default)/max(6)/rev(1)/p(5_ad%2Fcreative%2F69a7804067af2df1a00bea49_ad%2Fvideo_600.m)/seg-3.ts"
	prev = "https://siloh-ns1.plutotv.net/119_Comedy_Central_RS/clip/5f0615f7b7598e001a74f845_South_Park_Trapper_Keeper_S4E413/720pDRM/20230607_100001/hls/1100000-1340000/hls_600-00030.ts"
)

func TestClipOf(t *testing.T) {
	if a, b := clipOf(act1), clipOf(act2); a != b || a != "5f061604b7598e001a74f848_South_Park_Fat_Camp_S4E415" {
		t.Errorf("the two acts: %q and %q, want the same clip", a, b)
	}
	if c := clipOf(ad1); c == clipOf(act1) || c[:4] != "dir:" {
		t.Errorf("an ad: %q, want a folder, not the show's clip", c)
	}
	if clipOf(prev) == clipOf(act1) {
		t.Error("the previous episode should be a different clip")
	}
}

// runsFor builds a recording's clip runs from (address, seconds) pairs, 1000 bytes a second.
func runsFor(start time.Time, parts ...any) []ClipRun {
	var marks []segMark
	off := int64(0)
	at := start
	for i := 0; i < len(parts); i += 2 {
		u, sec := parts[i].(string), parts[i+1].(float64)
		for s := 0.0; s < sec; s += 5 {
			d := 5.0
			if sec-s < 5 {
				d = sec - s
			}
			n := int64(d * 1000)
			marks = append(marks, segMark{off: off, n: n, clip: clipOf(u), dur: d, at: at})
			off += n
			at = at.Add(time.Duration(d * float64(time.Second)))
		}
	}
	return addClipRuns(nil, marks, 0, 0)
}

func TestPlanShow(t *testing.T) {
	h := time.Now().Truncate(time.Hour)
	// Recorded from 3 minutes early: the end of the previous episode (Pluto runs ahead of its guide),
	// then the episode with an ad break after each act.
	r := Recording{Start: h.Unix(), End: h.Add(30 * time.Minute).Unix(), Title: "South Park"}
	r.Clips = runsFor(h.Add(-3*time.Minute), prev, 60.0, ad1, 30.0, act1, 500.0, ad1, 25.0, ad2, 30.0, ad1, 95.0, act2, 320.0, ad2, 60.0)
	var size int64
	for _, c := range r.Clips {
		size = c.To
	}
	p, ok := planShow(r, size)
	if !ok {
		t.Fatal("should plan from the clips")
	}
	if p.showSec != 820 {
		t.Errorf("show: %.0f s, want 820 (both acts)", p.showSec)
	}
	want := [][2]float64{{0, 90}, {590, 740}, {1060, 1120}}
	if len(p.breaks) != len(want) {
		t.Fatalf("breaks %v, want %v", p.breaks, want)
	}
	for i := range want {
		if p.breaks[i] != want[i] {
			t.Errorf("break %d: %v, want %v", i, p.breaks[i], want[i])
		}
	}

	t.Run("cut", func(t *testing.T) {
		// A file whose bytes say which part they are: 's' for the show, 'x' for anything else.
		var file bytes.Buffer
		for i, c := range r.Clips {
			b := byte('x')
			if p.keep[i] {
				b = 's'
			}
			file.Write(bytes.Repeat([]byte{b}, int(c.To-c.From)))
		}
		path := filepath.Join(t.TempDir(), "show.ts")
		if err := os.WriteFile(path, file.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
		n, err := cutToShow(path, r.Clips, p.keep)
		if err != nil {
			t.Fatal(err)
		}
		got, _ := os.ReadFile(path)
		if n != 820_000 || int64(len(got)) != n || bytes.IndexByte(got, 'x') >= 0 {
			t.Errorf("cut file: %d bytes (returned %d), ads left in: %v; want 820000, none", len(got), n, bytes.IndexByte(got, 'x') >= 0)
		}
	})

	t.Run("not split into clips", func(t *testing.T) {
		one := Recording{Start: r.Start, End: r.End, Clips: runsFor(h, act1, 1800.0)}
		if _, ok := planShow(one, 1_800_000); ok {
			t.Error("one clip throughout: nothing to go on, should fall back")
		}
	})

	t.Run("a double bill keeps both episodes", func(t *testing.T) {
		two := Recording{Start: h.Unix(), End: h.Add(time.Hour).Unix(),
			Clips: runsFor(h, act1, 1300.0, ad1, 120.0, prev, 1300.0, ad2, 120.0)}
		p, ok := planShow(two, 2_840_000)
		if !ok || p.showSec != 2600 {
			t.Errorf("show %.0f s (ok %v), want both episodes, 2600 s", p.showSec, ok)
		}
	})
}
