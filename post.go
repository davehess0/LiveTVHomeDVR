package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// After a recording finishes, one at a time in the background (ffmpeg, if the image has it):
//   1. Find the commercial breaks, so players can offer to skip them.
//   2. Optionally convert it to H.264, which is about a third the size of broadcast MPEG-2, using the
//      NAS's Intel graphics (VA-API) or the processor.

var postQueue = make(chan string, 4096)

// ffmpegPath is ffmpeg's location ("" if this install has none).
func ffmpegPath() string {
	if p := os.Getenv("DVR_FFMPEG"); p != "" {
		return p
	}
	p, _ := exec.LookPath("ffmpeg")
	return p
}

func (a *App) queuePost(id string) {
	select {
	case postQueue <- id:
	default:
	}
}

// postLoop works through the queue; at start it picks up recordings that still need doing.
func (a *App) postLoop(ctx context.Context) {
	if ffmpegPath() == "" {
		ev("WARN", "ffmpeg isn't installed here: no commercial detection or conversion")
		return
	}
	for _, r := range a.recs.all() {
		if r.Status == "done" && a.needsPost(r) && fileSize(filepath.Join(a.recDir, r.File)) > 0 {
			a.queuePost(r.ID)
		}
	}
	for {
		select {
		case <-ctx.Done():
			return
		case id := <-postQueue:
			a.postProcess(ctx, id)
		}
	}
}

// commercialsVersion: the commercial detector's version. Recordings checked by an older one are
// checked again (2: odd-length promos don't split a break; one-frame black with a logo counts;
// 3: Comskip). Without Comskip installed the built-in detector is version 2, so nothing is checked
// again for no reason.
const commercialsVersion = 3

func detectorVersion() int {
	if comskipPath() == "" {
		return 2
	}
	return commercialsVersion
}

// comskipPath is Comskip's location ("" if this install has none; the Docker image has it).
func comskipPath() string {
	if p := os.Getenv("DVR_COMSKIP"); p != "" {
		return p
	}
	p, _ := exec.LookPath("comskip")
	return p
}

func (a *App) needsPost(r Recording) bool {
	a.mu.RLock()
	detect, convert := a.settings.DetectCommercials, a.settings.Convert
	a.mu.RUnlock()
	return (detect && r.CommercialsVersion < detectorVersion()) || (convert != "" && convert != "off" && !r.Converted && !r.AlreadyH264) ||
		(detect && a.wantsCut(r)) || !r.FrameRateChecked || needsRestamp(r)
}

// needsRestamp: the file is Pluto's pieces joined (cut or not), each with its own clock starting
// again from about 0, and its timestamps haven't been rewritten yet. Uncut ones need it as much as
// cut ones: a player's position jumps back at every ad, so it never matches the marked breaks
// (no "Commercial · OK to skip"), and skipping to the end of a break lands somewhere else.
func needsRestamp(r Recording) bool {
	return (r.Cut || len(r.Clips) > 1) && !r.Restamped
}

// wantsCut: cutting is on, and this recording has the stream's own ad markers and hasn't been cut,
// converted or restamped yet (the markers are byte positions in the original file, and those
// rewrite it).
func (a *App) wantsCut(r Recording) bool {
	a.mu.RLock()
	cut := a.settings.CutCommercials
	a.mu.RUnlock()
	return cut && len(r.Clips) > 1 && !r.Cut && !r.Converted && !r.Restamped
}

func (a *App) postProcess(ctx context.Context, id string) {
	r, ok := a.recs.get(id)
	if !ok || r.Status != "done" || r.File == "" || !a.needsPost(r) {
		return
	}
	path := filepath.Join(a.recDir, r.File)
	// The file can be gone by now (deleted, or a series that keeps only its newest episodes): say
	// so plainly, rather than as ffmpeg's "No such file or directory".
	missing := func() bool {
		if _, err := os.Stat(path); err == nil {
			return false
		}
		if _, ok := a.recs.get(id); ok {
			ev("WARN", "%s %s: its file isn't in the recordings folder (%s), so it wasn't checked for commercials or converted", r.Title, r.Episode, r.File)
		}
		a.recs.update(id, func(x *Recording) { x.Post = "" })
		return true
	}
	if missing() {
		return
	}
	ff := ffmpegPath()
	a.mu.RLock()
	detect, convert := a.settings.DetectCommercials, a.settings.Convert
	a.mu.RUnlock()

	if !r.FrameRateChecked {
		fps := frameRate(ctx, ff, path)
		if ctx.Err() != nil {
			return
		}
		a.recs.update(id, func(x *Recording) { x.FrameRate, x.FrameRateChecked = fps, true })
		a.recs.save()
	}

	// The stream's own markers (Pluto): exact, so the ads can be cut out, not just skipped.
	fromClips := false
	if detect && (r.CommercialsVersion < detectorVersion() || a.wantsCut(r)) && len(r.Clips) > 1 {
		size := fileSize(path)
		if n := len(r.Clips); r.Restamped && n > 0 && r.Clips[n-1].To > size {
			size = r.Clips[n-1].To // the markers are positions in the file as recorded, before restamping
		}
		if plan, ok := planShow(r, size); ok {
			fromClips = true
			if a.wantsCut(r) {
				a.recs.update(id, func(x *Recording) { x.Post = "Cutting out the commercials" })
				n, err := cutToShow(path, r.Clips, plan.keep)
				if err != nil {
					ev("WARN", "%s: couldn't cut the commercials out (%v) · the recording is as it was, and it's tried again when the DVR next starts", r.Title, err)
					a.recs.update(id, func(x *Recording) {
						x.Post, x.CommercialsChecked, x.Commercials = "", true, plan.breaks
						x.CommercialsVersion = detectorVersion()
					})
					a.recs.save()
					// Leave the file alone, so the cut can be tried again: restamping or converting
					// it would move the markers for good (wantsCut).
					return
				} else {
					a.recs.update(id, func(x *Recording) {
						x.Post, x.Cut, x.Bytes, x.Duration = "", true, n, plan.showSec
						x.CommercialsChecked, x.Commercials, x.CommercialsVersion = true, nil, detectorVersion()
						x.Position = 0
					})
					ev("DONE", "%s %s · cut out %d stretches of ads and padding (%s), %s of the show kept", r.Title, r.Episode,
						plan.pieces, fmtDur(plan.cutSec), fmtDur(plan.showSec))
				}
			} else {
				a.recs.update(id, func(x *Recording) {
					x.Post, x.CommercialsChecked, x.Commercials = "", true, plan.breaks
					x.CommercialsVersion = detectorVersion()
				})
				ev("DONE", "%s %s · %d stretches of ads and padding marked from the stream (%s), %s of the show", r.Title, r.Episode,
					plan.pieces, fmtDur(plan.cutSec), fmtDur(plan.showSec))
			}
			a.recs.save()
		}
	}

	// Pluto's pieces (show and ads, or after cutting just the show's) each start their clock again
	// from about 0: a player reading the file sees time jump back every few minutes. It works out
	// the length from the first and last timestamps (a two-hour film came out as 5 minutes) and
	// stops there, and its position doesn't match the marked commercial breaks, so they can't be
	// skipped. ffmpeg rewrites the timestamps to run straight through, without re-encoding. Runs
	// after cutting (if that's on): once restamped, a recording isn't cut any more (wantsCut).
	if cur, ok := a.recs.get(id); ok && needsRestamp(cur) {
		if missing() {
			return
		}
		a.recs.update(id, func(x *Recording) { x.Post = "Fixing the timestamps" })
		err := restampTS(ctx, ff, path)
		if ctx.Err() != nil {
			return
		}
		a.recs.update(id, func(x *Recording) {
			// Once, even if ffmpeg can't remux the file: it won't do better next time. But if only
			// replacing the original failed (on Windows, someone is watching it), try again later.
			x.Post, x.Restamped = "", !errors.Is(err, errNotReplaced)
			if err == nil {
				x.Bytes = fileSize(path)
			}
		})
		if err != nil {
			ev("WARN", "%s %s: couldn't fix the timestamps (%v) · players may stop early or not offer to skip the ads", r.Title, r.Episode, err)
		} else {
			ev("DONE", "%s %s · timestamps fixed", r.Title, r.Episode)
		}
		a.recs.save()
	}

	if detect && r.CommercialsVersion < detectorVersion() && !fromClips {
		a.recs.update(id, func(x *Recording) { x.Post = "Finding commercials" })
		t0 := time.Now()
		var breaks [][2]float64
		var stats fmt.Stringer
		var err error
		if cs := comskipPath(); cs != "" {
			breaks, err = comskipBreaks(ctx, cs, path)
			stats = comskipStats{}
			if err != nil && ctx.Err() == nil {
				ev("WARN", "%s: Comskip didn't finish (%v) · using the built-in detector", r.Title, err)
			}
		}
		if comskipPath() == "" || (err != nil && ctx.Err() == nil) {
			var ds detectStats
			breaks, ds, err = detectCommercials(ctx, ff, path)
			stats = ds
		}
		if ctx.Err() != nil {
			return
		}
		breaks = saneBreaks(breaks, float64(r.End-r.Start)+float64(r.PadBefore+r.PadAfter))
		a.recs.update(id, func(x *Recording) {
			x.Post, x.CommercialsChecked, x.Commercials = "", true, breaks
			x.CommercialsVersion = detectorVersion()
		})
		if err != nil {
			ev("WARN", "%s: couldn't look for commercials (%v)", r.Title, err)
		} else {
			ev("DONE", "%s %s · %d commercial breaks found in %s (%s)", r.Title, r.Episode, len(breaks),
				time.Since(t0).Round(time.Second), stats)
		}
		a.recs.save()
	}

	if convert != "" && convert != "off" && !r.Converted && !r.AlreadyH264 {
		if missing() {
			return
		}
		// IPTV (Pluto and most others) is H.264 already: converting would only lose quality, and a
		// stream with ads stitched in can mix stream layouts that ffmpeg won't write back out.
		if probeH264(ctx, ff, path, "") {
			a.recs.update(id, func(x *Recording) { x.AlreadyH264 = true })
			a.recs.save()
			return
		}
		a.recs.update(id, func(x *Recording) { x.Post = "Converting to H.264" })
		t0 := time.Now()
		before := fileSize(path)
		err := convertH264(ctx, ff, path, convert, func(pct int) {
			a.recs.update(id, func(x *Recording) { x.Post = fmt.Sprintf("Converting to H.264 · %d%%", pct) })
		})
		if ctx.Err() != nil {
			return
		}
		a.recs.update(id, func(x *Recording) {
			x.Post = ""
			if err == nil {
				x.Converted = true
				x.Bytes = fileSize(path)
			}
		})
		if err != nil {
			ev("WARN", "%s: conversion to H.264 failed (%v) · the original is kept", r.Title, err)
		} else {
			ev("DONE", "%s %s converted to H.264 · %.1f GB → %.1f GB in %s", r.Title, r.Episode,
				float64(before)/1e9, float64(fileSize(path))/1e9, time.Since(t0).Round(time.Second))
		}
		a.recs.save()
	}
}

func fileSize(p string) int64 {
	st, err := os.Stat(p)
	if err != nil {
		return 0
	}
	return st.Size()
}

// lowPriority runs ffmpeg niced where nice exists, so recording and live TV come first.
func lowPriority(ctx context.Context, ff string, args ...string) *exec.Cmd {
	if n, err := exec.LookPath("nice"); err == nil {
		return exec.CommandContext(ctx, n, append([]string{"-n", "15", ff}, args...)...)
	}
	return exec.CommandContext(ctx, ff, args...)
}

// ---- commercials ----

var (
	blackRe   = regexp.MustCompile(`black_start:\s*([\d.]+)\s+black_end:\s*([\d.]+)`)
	silStart  = regexp.MustCompile(`silence_start:\s*(-?[\d.]+)`)
	silEnd    = regexp.MustCompile(`silence_end:\s*([\d.]+)`)
	spotSizes = []float64{10, 15, 20, 30, 45, 60, 90, 120}
)

// detectCommercials finds commercial breaks the way broadcast TV marks them: each ad starts and
// ends on a moment of black picture and silence, and ads run standard lengths (15, 30, 60 s…).
// A run of such moments spaced at ad lengths, a minute or more in all, is a break.
// Returns [start, end] pairs in seconds from the start of the file.
// detectStats: what the detector saw, for the event log (to tell "no ads" from "no markers").
type detectStats struct{ blacks, silences, both int }

func (d detectStats) String() string {
	return fmt.Sprintf("%d black, %d silent, %d both moments", d.blacks, d.silences, d.both)
}

func detectCommercials(ctx context.Context, ff, path string) ([][2]float64, detectStats, error) {
	cmd := lowPriority(ctx, ff, "-hide_banner", "-nostdin", "-nostats", "-i", path,
		"-map", "0:v:0", "-map", "0:a:0?", "-vf", "scale=320:-2,blackdetect=d=0.03:pix_th=0.12:pic_th=0.90",
		"-af", "silencedetect=noise=-45dB:d=0.05", "-f", "null", "-")
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, detectStats{}, err
	}
	if err := cmd.Start(); err != nil {
		return nil, detectStats{}, err
	}
	var blacks, silences [][2]float64
	open := math.NaN() // start of the silence being read
	sc := bufio.NewScanner(stderr)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		if m := blackRe.FindStringSubmatch(line); m != nil {
			s, _ := strconv.ParseFloat(m[1], 64)
			e, _ := strconv.ParseFloat(m[2], 64)
			blacks = append(blacks, [2]float64{s, e})
		}
		if m := silStart.FindStringSubmatch(line); m != nil {
			open, _ = strconv.ParseFloat(m[1], 64)
		}
		if m := silEnd.FindStringSubmatch(line); m != nil && !math.IsNaN(open) {
			e, _ := strconv.ParseFloat(m[1], 64)
			silences = append(silences, [2]float64{math.Max(open, 0), e})
			open = math.NaN()
		}
	}
	if err := cmd.Wait(); err != nil && ctx.Err() == nil && len(blacks) == 0 {
		return nil, detectStats{}, fmt.Errorf("ffmpeg: %v", err)
	}
	points := boundaries(blacks, silences)
	return breaksFrom(points), detectStats{len(blacks), len(silences), len(points)}, nil
}

// boundaries: moments that are both black and silent (where one ad, or the show, ends and the
// next begins), in order.
func boundaries(blacks, silences [][2]float64) []float64 {
	var points []float64
	for _, b := range blacks {
		for _, s := range silences {
			if s[0] <= b[1]+0.3 && s[1] >= b[0]-0.3 {
				p := (b[0] + b[1]) / 2
				if len(points) == 0 || p-points[len(points)-1] > 1 {
					points = append(points, p)
				}
				break
			}
		}
	}
	sort.Float64s(points)
	return points
}

// findBreaks turns black and silent moments into commercial breaks (see detectCommercials).
func findBreaks(blacks, silences [][2]float64) [][2]float64 {
	return breaksFrom(boundaries(blacks, silences))
}

// breaksFrom finds the breaks among the boundaries. In a break they come close together (an ad or
// promo every 10 to 60 s), while the show runs minutes between them. So: a run of boundaries no
// more than 65 s apart (or 90 / 120 s, long ads) is a break if it lasts 50 s or more (two ads at
// least), has at least 3 boundaries, and at least half its gaps are standard ad lengths. Odd-length
// promos inside a break no longer split it. A run's ends are trimmed back to standard-length gaps,
// so a scene fade just after a break doesn't stretch it into the show.
func breaksFrom(points []float64) [][2]float64 {
	isSpot := func(g float64) bool {
		for _, s := range spotSizes {
			if math.Abs(g-s) <= 2 {
				return true
			}
		}
		return false
	}
	joins := func(g float64) bool { return g <= 65 || (g <= 125 && isSpot(g)) }
	var out [][2]float64
	for i := 0; i < len(points); {
		j := i
		for j+1 < len(points) && joins(points[j+1]-points[j]) {
			j++
		}
		a, b := i, j
		for a < b && !isSpot(points[a+1]-points[a]) {
			a++
		}
		for b > a && !isSpot(points[b]-points[b-1]) {
			b--
		}
		spots := 0
		for k := a; k < b; k++ {
			if isSpot(points[k+1] - points[k]) {
				spots++
			}
		}
		if span := points[b] - points[a]; b-a >= 2 && span >= 50 && span <= 10*60 && spots*2 >= b-a {
			if n := len(out); n > 0 && points[a]-out[n-1][1] < 10 {
				out[n-1][1] = points[b]
			} else {
				out = append(out, [2]float64{points[a], points[b]})
			}
		}
		i = j + 1
	}
	return out
}

// ---- converting to H.264 ----

var outTimeRe = regexp.MustCompile(`out_time_us=(\d+)`)
var durationRe = regexp.MustCompile(`Duration:\s*(\d+):(\d+):([\d.]+)`)

// convertH264 re-encodes a recording to H.264 in place (audio copied as is). mode "gpu": the Intel
// graphics through VA-API (the container needs /dev/dri); "cpu": the processor (x264, slower).
// The original is replaced only once the new file is complete.
func convertH264(ctx context.Context, ff, path, mode string, progress func(int)) error {
	out := path + ".h264.tmp"
	defer os.Remove(out)
	var args []string
	switch mode {
	case "gpu":
		dev := "/dev/dri/renderD128"
		if _, err := os.Stat(dev); err != nil {
			return errors.New("no Intel graphics device: add /dev/dri to the container (see README), or use the processor")
		}
		args = []string{"-hide_banner", "-nostdin", "-y", "-hwaccel", "vaapi", "-hwaccel_device", dev,
			"-hwaccel_output_format", "vaapi", "-i", path, "-map", "0:v:0", "-map", "0:a?",
			"-vf", "deinterlace_vaapi=auto=1", "-c:v", "h264_vaapi", "-qp", "23", "-sei", vaapiSEI,
			"-c:a", "copy", "-f", "mpegts", "-progress", "pipe:1", out}
	default:
		args = []string{"-hide_banner", "-nostdin", "-y", "-i", path, "-map", "0:v:0", "-map", "0:a?",
			"-vf", "yadif=deint=interlaced", "-c:v", "libx264", "-preset", "veryfast", "-crf", "22",
			"-c:a", "copy", "-f", "mpegts", "-progress", "pipe:1", out}
	}
	cmd := lowPriority(ctx, ff, args...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	var errText strings.Builder
	cmd.Stderr = &limitedWriter{b: &errText, max: 8 << 10}
	if err := cmd.Start(); err != nil {
		return err
	}
	total := mediaDuration(ctx, ff, path)
	sc := bufio.NewScanner(stdout)
	last := -1
	for sc.Scan() {
		if m := outTimeRe.FindStringSubmatch(sc.Text()); m != nil && total > 0 {
			us, _ := strconv.ParseFloat(m[1], 64)
			if pct := int(us / 1e6 / total * 100); pct != last && pct >= 0 && pct <= 100 {
				last = pct
				progress(pct)
			}
		}
	}
	if err := cmd.Wait(); err != nil {
		msg := strings.TrimSpace(errText.String())
		if i := strings.LastIndex(msg, "\n"); i >= 0 {
			msg = msg[i+1:]
		}
		return fmt.Errorf("ffmpeg: %v · %s", err, msg)
	}
	if n := fileSize(out); n == 0 || n < fileSize(path)/50 {
		return errors.New("ffmpeg made an almost empty file")
	}
	return os.Rename(out, path)
}

// errNotReplaced: the new file was made, but couldn't take the original's place.
var errNotReplaced = errors.New("couldn't replace the original")

// restampTS rewrites an MPEG-TS file's timestamps to run on without jumps, copying the video and
// audio as they are. ffmpeg treats a jump of more than 10 s in a TS input as a discontinuity and
// carries the clock on across it. The original is replaced only once the new file is complete.
func restampTS(ctx context.Context, ff, path string) error {
	out := path + ".restamp.tmp"
	defer os.Remove(out)
	cmd := lowPriority(ctx, ff, "-hide_banner", "-nostdin", "-y", "-i", path,
		"-map", "0:v:0", "-map", "0:a?", "-c", "copy", "-f", "mpegts", out)
	var errText strings.Builder
	cmd.Stderr = &limitedWriter{b: &errText, max: 8 << 10}
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errText.String())
		if i := strings.LastIndex(msg, "\n"); i >= 0 {
			msg = msg[i+1:]
		}
		return fmt.Errorf("ffmpeg: %v · %s", err, msg)
	}
	// Remuxing changes the size a little (its own tables and padding), never by much.
	if n, was := fileSize(out), fileSize(path); n < was*8/10 || n > was*12/10 {
		return fmt.Errorf("ffmpeg made a file of %d bytes from %d", n, was)
	}
	if err := os.Rename(out, path); err != nil {
		return fmt.Errorf("%w: %v", errNotReplaced, err)
	}
	return nil
}

// mediaDuration is a file's length in seconds, from ffmpeg's description of it (0 if unknown).
func mediaDuration(ctx context.Context, ff, path string) float64 {
	b, _ := exec.CommandContext(ctx, ff, "-hide_banner", "-nostdin", "-i", path).CombinedOutput()
	m := durationRe.FindStringSubmatch(string(b))
	if m == nil {
		return 0
	}
	h, _ := strconv.ParseFloat(m[1], 64)
	mi, _ := strconv.ParseFloat(m[2], 64)
	s, _ := strconv.ParseFloat(m[3], 64)
	return h*3600 + mi*60 + s
}

// frameRate is the video's frame rate, from ffmpeg's description of the file (0 if unknown).
func frameRate(ctx context.Context, ff, path string) float64 {
	c, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	b, _ := exec.CommandContext(c, ff, "-hide_banner", "-nostdin", "-i", path).CombinedOutput()
	return parseFrameRate(string(b))
}

// fpsRe: the first video stream's "NN fps" ("29.97 fps", "30 fps"). A stream with ads stitched in
// can list more than one video stream; the first is the one the file starts with.
var fpsRe = regexp.MustCompile(`(?m)^\s*Stream #\d+:\d+[^:\n]*: Video: [^\n]*?(\d+(?:\.\d+)?) fps\b`)

func parseFrameRate(ffmpegOut string) float64 {
	m := fpsRe.FindStringSubmatch(ffmpegOut)
	if m == nil {
		return 0
	}
	f, _ := strconv.ParseFloat(m[1], 64)
	return f
}

type limitedWriter struct {
	b   *strings.Builder
	max int
}

func (l *limitedWriter) Write(p []byte) (int, error) {
	if l.b.Len() > l.max {
		s := l.b.String()
		l.b.Reset()
		l.b.WriteString(s[len(s)/2:])
	}
	l.b.Write(p)
	return len(p), nil
}

func deviceExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// fmtDur: "6 min 40 s", "45 s".
func fmtDur(sec float64) string {
	s := int(sec + 0.5)
	if s < 60 {
		return fmt.Sprintf("%d s", s)
	}
	return fmt.Sprintf("%d min %d s", s/60, s%60)
}
