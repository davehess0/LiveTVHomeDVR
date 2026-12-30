package main

import (
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
)

// Commercials from the stream itself. Pluto (and IPTV services like it) stitch their ads into the
// stream: the show's segments come from its own clip (".../clip/<id>_South_Park_Fat_Camp_S4E415/...")
// and every ad, bumper and promo from somewhere else. While recording, the hub notes which clip each
// segment came from (segmentMarker); here that becomes which parts of the file are the show. That's
// exact, where finding breaks from black frames and silence is a guess, and it also tells the end
// of the previous episode and the start of the next one (in the padding) from this one.

// ClipRun is a stretch of a recording that came from one clip.
type ClipRun struct {
	Clip string  `json:"clip"`
	From int64   `json:"from"` // bytes into the file
	To   int64   `json:"to"`
	Sec  float64 `json:"sec"` // its length
	At   int64   `json:"at"`  // when it was recorded (Unix seconds)
}

// addClipRuns adds a stretch of recording's segments to runs: marks are from the hub's stream,
// which the recording joined at subFrom; fileBase is where that stretch begins in the file.
func addClipRuns(runs []ClipRun, marks []segMark, subFrom, fileBase int64) []ClipRun {
	for _, m := range marks {
		from := fileBase + (m.off - subFrom)
		to := from + m.n
		if n := len(runs); n > 0 && runs[n-1].Clip == m.clip && runs[n-1].To == from {
			runs[n-1].To = to
			runs[n-1].Sec += m.dur
			continue
		}
		runs = append(runs, ClipRun{Clip: m.clip, From: from, To: to, Sec: m.dur, At: m.at.Unix()})
	}
	return runs
}

// showPlan is which parts of a recording are the show.
type showPlan struct {
	keep    []bool       // per clip run
	breaks  [][2]float64 // everything else, as seconds into the file
	showSec float64
	cutSec  float64
	pieces  int // stretches of something else (ad breaks, and the padding at each end)
}

// minShowSec: a clip at least this long, mostly within the guide's times, is part of the show (a
// second episode of a double bill, say). Ads, promos and bumpers are far shorter.
const minShowSec = 8 * 60

// planShow works out the show from a recording's clip runs. ok is false when the runs don't look
// like one show with things stitched in (a stream that isn't split into clips, or one that names
// its folders differently every few segments): then the usual detector is used instead.
func planShow(r Recording, fileSize int64) (showPlan, bool) {
	runs := r.Clips
	if len(runs) < 2 || fileSize <= 0 {
		return showPlan{}, false
	}
	total := 0.0
	byClip := map[string]float64{}
	first, last := map[string]int64{}, map[string]int64{}
	for _, c := range runs {
		total += c.Sec
		byClip[c.Clip] += c.Sec
		if t, ok := first[c.Clip]; !ok || c.At < t {
			first[c.Clip] = c.At
		}
		if end := c.At + int64(c.Sec); end > last[c.Clip] {
			last[c.Clip] = end
		}
	}
	main := ""
	for c, sec := range byClip {
		if main == "" || sec > byClip[main] || (sec == byClip[main] && c < main) {
			main = c
		}
	}
	if total <= 0 || byClip[main] < 0.4*total || len(byClip) > len(runs)/2+2 && byClip[main] < 0.6*total {
		return showPlan{}, false
	}
	// Where each clip first and last comes up, to spot filler: Pluto's own animation, played in breaks
	// it has no ads for, is a named clip like a show's, and over a film adds up to a programme's length.
	// But it comes up between the pieces of something longer, which a programme never does.
	firstRun, lastRun := map[string]int{}, map[string]int{}
	for i, c := range runs {
		if _, ok := firstRun[c.Clip]; !ok {
			firstRun[c.Clip] = i
		}
		lastRun[c.Clip] = i
	}
	filler := func(clip string) bool {
		for i, c := range runs {
			if c.Clip != clip {
				continue
			}
			for d, sec := range byClip {
				if sec > byClip[clip] && firstRun[d] < i && i < lastRun[d] {
					return true
				}
			}
		}
		return false
	}
	isShow := map[string]bool{main: true}
	named := !strings.HasPrefix(main, "dir:") // the show is a named clip: so is any more of it
	for c, sec := range byClip {
		if c == main || sec < minShowSec || (named && strings.HasPrefix(c, "dir:")) || filler(c) {
			continue
		}
		// Long enough to be a programme: part of this show if it mostly aired within its times.
		lo, hi := first[c], last[c]
		if lo < r.Start {
			lo = r.Start
		}
		if hi > r.End {
			hi = r.End
		}
		if float64(hi-lo) >= 0.5*sec {
			isShow[c] = true
		}
	}

	// Seconds into the file: the bytes before the first segment (the end of one already under way
	// when the recording joined) at the stream's average rate, then each run's length.
	var bytes int64
	for _, c := range runs {
		bytes += c.To - c.From
	}
	lead := 0.0
	if bytes > 0 && runs[0].From > 0 {
		lead = float64(runs[0].From) / (float64(bytes) / total)
	}
	p := showPlan{keep: make([]bool, len(runs))}
	t := lead
	var open *[2]float64
	if lead > 0 {
		p.breaks = append(p.breaks, [2]float64{0, lead})
		open = &p.breaks[len(p.breaks)-1]
		p.pieces++
		p.cutSec += lead
	}
	for i, c := range runs {
		p.keep[i] = isShow[c.Clip] && c.From < fileSize
		if p.keep[i] {
			p.showSec += c.Sec
			open = nil
		} else {
			p.cutSec += c.Sec
			if open == nil {
				p.breaks = append(p.breaks, [2]float64{t, t + c.Sec})
				open = &p.breaks[len(p.breaks)-1]
				p.pieces++
			} else {
				open[1] = t + c.Sec
			}
		}
		t += c.Sec
	}
	if p.showSec < 0.4*total {
		return showPlan{}, false
	}
	return p, true
}

// cutToShow rewrites a recording with only the show's parts (MPEG-TS can be cut between segments
// as it is: each begins with its own tables and a keyframe). The original is replaced once the copy
// is complete.
func cutToShow(path string, runs []ClipRun, keep []bool) (int64, error) {
	in, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer in.Close()
	st, err := in.Stat()
	if err != nil {
		return 0, err
	}
	size := st.Size()
	type span struct{ from, to int64 }
	var spans []span
	for i, c := range runs {
		if !keep[i] || c.From >= size {
			continue
		}
		to := c.To
		if to > size {
			to = size
		}
		if n := len(spans); n > 0 && spans[n-1].to == c.From {
			spans[n-1].to = to
		} else {
			spans = append(spans, span{c.From, to})
		}
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i].from < spans[j].from })
	if len(spans) == 0 {
		return 0, fmt.Errorf("nothing of the show to keep")
	}
	tmp := path + ".cut"
	out, err := os.Create(tmp)
	if err != nil {
		return 0, err
	}
	var written int64
	for _, s := range spans {
		n, err := io.Copy(out, io.NewSectionReader(in, s.from, s.to-s.from))
		written += n
		if err != nil {
			out.Close()
			os.Remove(tmp)
			return 0, err
		}
	}
	if err := out.Close(); err != nil {
		os.Remove(tmp)
		return 0, err
	}
	in.Close() // Windows won't replace a file that's still open
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return 0, err
	}
	return written, nil
}
