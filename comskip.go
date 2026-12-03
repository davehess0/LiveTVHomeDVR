package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// Comskip finds the commercial breaks in antenna recordings (and IPTV that doesn't mark its own
// ads): it looks at the channel's logo coming and going, black frames, silence and scene changes,
// and has been tuned on years of US broadcast TV. Its breaks are marked for skipping, never cut
// out: unlike the stream's own markers (clips.go), it can be wrong.

// comskipINI: the settings it runs with (the rest are Comskip's defaults).
const comskipINI = `detect_method=111
verbose=0
max_brightness=60
test_brightness=40
max_avg_brightness=25
max_commercialbreak=600
min_commercialbreak=25
max_commercial_size=125
min_commercial_size=4
min_show_segment_length=250
output_edl=1
live_tv=0
`

type comskipStats struct{}

func (comskipStats) String() string { return "Comskip" }

// comskipBreaks runs Comskip on a recording and returns its breaks as [start, end] seconds.
func comskipBreaks(ctx context.Context, comskip, path string) ([][2]float64, error) {
	dir, err := os.MkdirTemp("", "comskip-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	ini := filepath.Join(dir, "comskip.ini")
	if err := os.WriteFile(ini, []byte(comskipINI), 0o644); err != nil {
		return nil, err
	}
	cmd := lowPriority(ctx, comskip, "--ini="+ini, "--output="+dir, "--quiet", path)
	var out strings.Builder
	cmd.Stdout = &limitedWriter{b: &out, max: 4096}
	cmd.Stderr = cmd.Stdout
	err = cmd.Run()
	// Comskip's exit status: 0 when it found no breaks, 1 when it found some.
	var exit *exec.ExitError
	if err != nil && !(errors.As(err, &exit) && exit.ExitCode() == 1) {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		msg := strings.TrimSpace(out.String())
		if i := strings.LastIndexByte(msg, '\n'); i >= 0 {
			msg = msg[i+1:]
		}
		return nil, fmt.Errorf("%v %s", err, msg)
	}
	base := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	f, err := os.Open(filepath.Join(dir, base+".edl"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil // no breaks: Comskip writes no list
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return parseEDL(f), nil
}

// maxBreakSec: no real commercial break is longer. A detector reporting one has been thrown by the
// file's timestamps (a stream whose clock jumps between stitched-in pieces).
const maxBreakSec = 15 * 60

// saneBreaks drops breaks that can't be real: longer than maxBreakSec, or past the end of a
// recording about lengthSec long (with a few minutes' allowance for a late finish).
func saneBreaks(breaks [][2]float64, lengthSec float64) [][2]float64 {
	var out [][2]float64
	for _, b := range breaks {
		if b[0] < 0 || b[1]-b[0] > maxBreakSec || (lengthSec > 0 && b[1] > lengthSec+5*60) {
			continue
		}
		out = append(out, b)
	}
	return out
}

// parseEDL reads an edit list ("start end action" per line, in seconds) into breaks, in order.
func parseEDL(r io.Reader) [][2]float64 {
	var out [][2]float64
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 2 {
			continue
		}
		s, err1 := strconv.ParseFloat(f[0], 64)
		e, err2 := strconv.ParseFloat(f[1], 64)
		if err1 != nil || err2 != nil || e <= s {
			continue
		}
		out = append(out, [2]float64{s, e})
	}
	sort.Slice(out, func(i, j int) bool { return out[i][0] < out[j][0] })
	return out
}
