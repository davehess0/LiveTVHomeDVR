package main

import (
	"maps"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// What each IPTV channel's video is, kept in <config>/codecs.json once the channel has been
// watched in the browser, so the next Watch needn't open the stream once just to look (H.264 is
// passed on as it is; anything else is converted).
//
// Nothing is checked in the background: TVs play most IPTV channels straight from the provider,
// where the DVR can't see them, so a background look could take the connection a TV is using.

type codecInfo struct {
	H264    bool  `json:"h264"`
	Checked int64 `json:"checked"` // Unix seconds
}

const codecRecheck = 30 * 24 * time.Hour // channels change their video now and then

var codecs = struct {
	sync.Mutex
	m map[string]codecInfo
}{}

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

// knownH264: what a channel's video was found to be, if it was looked at in the last 30 days.
func knownH264(id string, now time.Time) (h264, ok bool) {
	codecs.Lock()
	defer codecs.Unlock()
	c, ok := codecs.m[id]
	return c.H264, ok && now.Sub(time.Unix(c.Checked, 0)) < codecRecheck
}

// rememberCodec keeps what a channel's video was found to be when it was watched.
func (a *App) rememberCodec(id string, h264 bool) {
	codecs.Lock()
	if codecs.m == nil {
		codecs.m = map[string]codecInfo{}
	}
	codecs.m[id] = codecInfo{H264: h264, Checked: time.Now().Unix()}
	codecs.Unlock()
	a.saveCodecs()
}

// forgetCodec: a channel didn't play as its saved answer said; it's looked at again when next watched.
func (a *App) forgetCodec(id string) {
	codecs.Lock()
	delete(codecs.m, id)
	codecs.Unlock()
	a.saveCodecs()
}

func isTunerSource(src string) bool {
	return strings.HasPrefix(src, "hdhr") || strings.HasPrefix(src, "hdhomerun")
}
