package main

import (
	"bytes"
	"encoding/json"
	"strings"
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
	// Pluto's newer ad addresses: a folder per segment, after the ad's name.
	a1 := "https://siloh-ns1.plutotv.net/mp4/v1/c(ts)/h(default)/max(6)/rev(1)/p(818%2F6b0e7e8185e0342a0168b955%2F720p%2F20261201_080001_917253863_x_f202233a%2Fvideo_2400.mp4)/id3(p=clik,id=6b0e7e8185e0342a0168b955)/head(0-1299)/frag(1299-1424789)/sign/v1/Os7NPCeGeBPXRIPvtSoOkvxHa_VsXB1E4QC9IUnb-uo=/seg.ts"
	a2 := "https://siloh-ns1.plutotv.net/mp4/v1/c(ts)/h(default)/max(6)/rev(1)/p(818%2F6b0e7e8185e0342a0168b955%2F720p%2F20261201_080001_917253863_x_f202233a%2Fvideo_2400.mp4)/id3(p=clik,id=6b0e7e8185e0342a0168b955)/head(0-1299)/frag(1426088-1478713)/sign/v1/6D2nUVXsTB43wZEj_LH_Qqb19rZRv4CiZpCIDi2ccwM=/seg.ts"
	if a, b := clipOf(a1), clipOf(a2); a != b || !strings.HasSuffix(a, "video_2400.mp4)") {
		t.Errorf("one ad's segments: %q and %q, want the same, ending at the ad's name", a, b)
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

// A South Park recording from Pluto (Dec 2026), whose ads came with a folder per segment: before
// clipOf named the ad, 44 "clips" in 59 runs looked like a stream with no clips, and the recording
// went to Comskip instead (which a clock jumping between ads and show threw completely).
func TestPlanShowPlutoAdsDec2026(t *testing.T) {
	b, err := os.ReadFile("testdata/pluto-ads-dec2026.json")
	if err != nil {
		t.Fatal(err)
	}
	var r Recording
	if err := json.Unmarshal(b, &r); err != nil {
		t.Fatal(err)
	}
	for i, c := range r.Clips { // as clipOf names them now
		if rest, ok := strings.CutPrefix(c.Clip, "dir:"); ok {
			r.Clips[i].Clip = clipOf("https://" + rest + "/seg.ts")
		}
	}
	p, ok := planShow(r, r.Clips[len(r.Clips)-1].To)
	if !ok {
		t.Fatal("should plan from the clips")
	}
	// The episode's acts (about 20 minutes); not the next episode in the padding, nor the ads.
	if p.showSec < 1200 || p.showSec > 1250 {
		t.Errorf("show: %.0f s, want the episode's 1224 s", p.showSec)
	}
	for i, c := range r.Clips {
		if p.keep[i] != strings.Contains(c.Clip, "A_Very_Crappy_Christmas") {
			t.Errorf("run %d (%s): keep %v", i, c.Clip[:40], p.keep[i])
		}
	}
}

// Tommy Boy from Pluto's Paramount Movie Channel (Dec 2026): with no ads to show, Pluto filled every
// break with its own animation, which is a named clip like a show's. Over a film's ten breaks it adds
// up to 20 minutes, long enough to pass for a programme, so it was kept and no breaks were found.
func TestPlanShowPlutoFiller(t *testing.T) {
	const (
		movie  = "https://siloh-ns1.plutotv.net/861_Paramount_Pictures_LF/clip/624dd688d555610013885934_Tommy_Boy/1080pDRM/20250129_132400/hls/4543837-4927511/hls_300-00000.ts"
		filler = "https://siloh-ns1.plutotv.net/clip/58e5371aad8e9c364d55f5d3_ptv-7424adbumperanimationdotsinverted30_30fps/720p/hls_300-00000.ts"
	)
	h := time.Now().Truncate(time.Hour)
	acts := []float64{781, 490, 558, 562, 564, 595, 642, 353, 384, 632, 262}
	var parts []any
	for i, sec := range acts {
		if i > 0 {
			parts = append(parts, filler, 120.0)
		}
		parts = append(parts, movie, sec)
	}
	check := func(t *testing.T, r Recording, wantShow float64, wantPieces int) {
		t.Helper()
		p, ok := planShow(r, r.Clips[len(r.Clips)-1].To)
		if !ok {
			t.Fatal("should plan from the clips")
		}
		if p.showSec != wantShow || len(p.breaks) != wantPieces {
			t.Errorf("show %.0f s with %d breaks, want %.0f s with %d", p.showSec, len(p.breaks), wantShow, wantPieces)
		}
	}
	check(t, Recording{Start: h.Unix(), End: h.Add(2 * time.Hour).Unix(), Clips: runsFor(h, parts...)}, 5823, 10)

	// A double bill with the filler only in the shorter episode's breaks: both episodes stay.
	r := Recording{Start: h.Unix(), End: h.Add(2 * time.Hour).Unix(), Clips: runsFor(h,
		act1, 1500.0, ad1, 120.0, prev, 700.0, filler, 300.0, prev, 700.0, filler, 300.0)}
	check(t, r, 2900, 3)
}
