package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"testing"
	"time"
)

// A video check holds a connection only until someone else wants one: it doesn't count against the
// source's limit, and it's stopped the moment a viewer or recording takes a tuner there.
func TestCheckGivesWay(t *testing.T) {
	tu := newTuners()
	tu.setLimits(map[string]int{"m3u-1": 1})
	stopped := false
	check := tu.acquire("m3u-1", checkKind, "1 One", "checking the video", func() { stopped = true })
	if check == nil {
		t.Fatal("no tuner for the check")
	}
	if l := tu.acquire("m3u-1", "live", "2 Two", "web player", nil); l == nil {
		t.Fatal("the check stood in a viewer's way")
	}
	if !stopped {
		t.Error("the check wasn't stopped for the viewer")
	}
	if l := tu.acquire("m3u-1", "record", "3 Three", "show", nil); l != nil {
		t.Error("two streams on a source with one")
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

// With ffmpeg: after the channels load, each IPTV channel's video is looked at once and saved;
// Watch then uses the saved answer.
func TestCodecChecks(t *testing.T) {
	ff := ffmpegPath()
	if ff == "" {
		t.Skip("ffmpeg isn't installed")
	}
	dir := t.TempDir()
	sample(t, ff, dir, "h264.ts", "libx264", 4)
	sample(t, ff, dir, "mpeg2.ts", "mpeg2video", 4)
	provider := httptest.NewServer(http.FileServer(http.Dir(dir)))
	defer provider.Close()

	a := testApp(t, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a.ctx = ctx
	codecs.Lock()
	codecs.m = nil
	codecs.Unlock()
	a.channels, a.byID = nil, map[string]*Channel{} // only this test's channels
	for _, c := range []*Channel{
		{ID: "m3u-1-1", Number: "1001", Name: "H264", Source: "m3u-1", Upstream: provider.URL + "/h264.ts"},
		{ID: "m3u-1-2", Number: "1002", Name: "MPEG2", Source: "m3u-1", Upstream: provider.URL + "/mpeg2.ts"},
		{ID: "m3u-1-3", Number: "1003", Name: "Gone", Source: "m3u-1", Upstream: provider.URL + "/missing.ts"},
		{ID: "hdhr-X-4.1", Number: "4.1", Name: "Antenna", Source: "hdhr-X", Upstream: provider.URL + "/mpeg2.ts"},
	} {
		a.channels = append(a.channels, c)
		a.byID[c.ID] = c
	}
	a.checkCodecs(ctx)

	codecs.Lock()
	got := codecs.m
	codecs.Unlock()
	if !got["m3u-1-1"].H264 || got["m3u-1-1"].Failed {
		t.Errorf("H.264 channel: %+v", got["m3u-1-1"])
	}
	if x, ok := got["m3u-1-2"]; !ok || x.H264 || x.Failed {
		t.Errorf("MPEG-2 channel: %+v (found %v)", x, ok)
	}
	if !got["m3u-1-3"].Failed {
		t.Errorf("a stream that doesn't open: %+v", got["m3u-1-3"])
	}
	if _, ok := got["hdhr-X-4.1"]; ok {
		t.Error("antenna channels needn't be checked")
	}
	if h, ok := knownH264("m3u-1-3"); ok || h {
		t.Error("a failed check shouldn't count as an answer")
	}

	// Saved, and nothing is checked again until it's due.
	b := testApp(t, nil)
	b.cfgDir = a.cfgDir
	if err := b.loadCodecs(); err != nil {
		t.Fatal(err)
	}
	if h, ok := knownH264("m3u-1-1"); !ok || !h {
		t.Error("the H.264 answer wasn't saved")
	}
	if due := a.codecsDue(time.Now()); len(due) != 0 {
		t.Errorf("due again straight away: %d", len(due))
	}
	if due := a.codecsDue(time.Now().Add(codecRetry + time.Hour)); len(due) != 1 || due[0].ID != "m3u-1-3" {
		t.Errorf("after a day only the failed one is tried again: %v", due)
	}
	if a.tuners.inUse("m3u-1") != 0 {
		t.Error("a check kept its connection")
	}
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
