package main

import (
	"context"
	"maps"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// What each IPTV channel's video is, found once after the channels load and kept in
// <config>/codecs.json, so pressing Watch needn't open the stream once just to look (H.264 is
// passed on as it is; anything else is converted).
//
// The checks run one at a time, only on a source nothing is using, and give way at once: a
// viewer or a recording that wants the connection stops the check (see Tuners.acquire).

type codecInfo struct {
	H264    bool  `json:"h264"`
	Checked int64 `json:"checked"`          // Unix seconds
	Failed  bool  `json:"failed,omitempty"` // the stream didn't open: try again after a day
}

const (
	codecRecheck   = 30 * 24 * time.Hour // channels change their video now and then
	codecRetry     = 24 * time.Hour      // after a stream that didn't open
	codecCheckTime = 20 * time.Second    // the most one check may take
	codecPause     = time.Second         // between checks, so a provider never sees a burst
	checkKind      = "check"             // a tuner lease that gives way to anyone (tuners.go)
)

var codecs = struct {
	sync.Mutex
	m    map[string]codecInfo
	wake chan struct{}
}{wake: make(chan struct{}, 1)}

func (a *App) codecsPath() string { return filepath.Join(a.cfgDir, "codecs.json") }

func (a *App) loadCodecs() error {
	m := map[string]codecInfo{}
	if err := loadJSON(a.codecsPath(), &m); err != nil {
		return err
	}
	codecs.Lock()
	codecs.m = m
	codecs.Unlock()
	return nil
}

func (a *App) saveCodecs() {
	codecs.Lock()
	m := maps.Clone(codecs.m)
	codecs.Unlock()
	if err := saveJSON(a.codecsPath(), m); err != nil {
		ev("WARN", "couldn't save %s: %v", a.codecsPath(), err)
	}
}

// knownH264: what a channel's video was found to be, if it has been checked.
func knownH264(id string) (h264, ok bool) {
	codecs.Lock()
	defer codecs.Unlock()
	c, ok := codecs.m[id]
	return c.H264, ok && !c.Failed
}

func setCodec(id string, c codecInfo) {
	codecs.Lock()
	if codecs.m == nil {
		codecs.m = map[string]codecInfo{}
	}
	codecs.m[id] = c
	codecs.Unlock()
}

// forgetCodec: a channel didn't play as its saved answer said; it's checked again when next watched.
func (a *App) forgetCodec(id string) {
	codecs.Lock()
	delete(codecs.m, id)
	codecs.Unlock()
	a.saveCodecs()
}

// checkCodecsSoon: after the channels load, look at any IPTV channel not checked yet.
func checkCodecsSoon() {
	select {
	case codecs.wake <- struct{}{}:
	default:
	}
}

func (a *App) codecLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-codecs.wake:
		}
		a.checkCodecs(ctx)
	}
}

// due: the IPTV channels to check now, in channel order.
func (a *App) codecsDue(now time.Time) []*Channel {
	a.mu.RLock()
	defer a.mu.RUnlock()
	codecs.Lock()
	defer codecs.Unlock()
	var out []*Channel
	for _, c := range a.channels {
		if isTunerSource(c.Source) {
			continue // HDHomeRun: broadcast video, converted anyway
		}
		x, ok := codecs.m[c.ID]
		age := now.Sub(time.Unix(x.Checked, 0))
		if !ok || (x.Failed && age > codecRetry) || age > codecRecheck {
			out = append(out, c)
		}
	}
	return out
}

func isTunerSource(src string) bool {
	return strings.HasPrefix(src, "hdhr") || strings.HasPrefix(src, "hdhomerun")
}

func (a *App) checkCodecs(ctx context.Context) {
	ff := ffmpegPath()
	due := a.codecsDue(time.Now())
	if ff == "" || len(due) == 0 {
		return
	}
	ev("GUIDE", "Checking the video of %d IPTV channels, one at a time (so Watch starts sooner)", len(due))
	h264, other, failed, busy := 0, 0, 0, 0
	for i, ch := range due {
		if ctx.Err() != nil {
			break
		}
		if a.tuners.inUse(ch.Source) > 0 {
			busy++ // someone's using this source: left for the next round
			continue
		}
		codec, ok := a.checkCodec(ctx, ff, ch)
		switch {
		case codec == "":
			if !ok {
				busy++ // gave way to a viewer or a recording
				break
			}
			failed++
			setCodec(ch.ID, codecInfo{Checked: time.Now().Unix(), Failed: true})
		case codec == "h264":
			h264++
			setCodec(ch.ID, codecInfo{H264: true, Checked: time.Now().Unix()})
		default:
			other++
			setCodec(ch.ID, codecInfo{Checked: time.Now().Unix()})
		}
		if i%20 == 19 {
			a.saveCodecs()
		}
		select {
		case <-ctx.Done():
		case <-time.After(codecPause):
		}
	}
	a.saveCodecs()
	msg := "Checked the IPTV channels' video: %d H.264 (played as they are), %d to convert, %d didn't open"
	if busy > 0 {
		msg += ", %d left for later (in use)"
		ev("GUIDE", msg, h264, other, failed, busy)
		return
	}
	ev("GUIDE", msg, h264, other, failed)
}

var videoCodecRe = regexp.MustCompile(`Stream #\d+:\d+[^:]*: Video: (\w+)`)

// checkCodec reads the start of a channel's stream, the same way /live/ does (shared connection,
// HLS channels joined into one stream), and returns its video codec ("" if none was found). ok is
// false when the check couldn't run or gave way to someone else.
func (a *App) checkCodec(ctx context.Context, ff string, ch *Channel) (codec string, ok bool) {
	ctx, cancel := context.WithTimeout(ctx, codecCheckTime)
	defer cancel()
	s, h, err := a.join(ch, checkKind, "checking the video")
	if err != nil {
		return "", false
	}
	defer h.leave(s)
	cmd := exec.CommandContext(ctx, ff, "-hide_banner", "-nostdin", "-i", "pipe:0", "-t", "0.1", "-c", "copy", "-f", "null", "-")
	in, err := cmd.StdinPipe()
	if err != nil {
		return "", false
	}
	log := newFFLog()
	cmd.Stderr = log
	if err := cmd.Start(); err != nil {
		return "", false
	}
	go func() {
		_ = drain(ctx, s, h, func(b []byte) error { _, err := in.Write(b); return err })
		in.Close()
	}()
	_ = cmd.Wait()
	if m := videoCodecRe.FindStringSubmatch(log.headText()); m != nil {
		return m[1], true
	}
	// Nothing found: the stream didn't open, or the check was stopped for a viewer.
	return "", h.ctx.Err() == nil && ctx.Err() != context.Canceled
}
