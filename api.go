package main

import (
	"embed"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

//go:embed web/index.html
var indexHTML []byte

// The installable-app files (manifest, service worker, icons, offline page), served as they are.
//
//go:embed web/manifest.webmanifest web/sw.js web/offline.html web/icon-192.png web/icon-512.png web/icon-maskable-512.png web/apple-touch-icon.png web/hls.light.min.js
var appFiles embed.FS

var appTypes = map[string]string{
	"/manifest.webmanifest":  "application/manifest+json",
	"/sw.js":                 "text/javascript; charset=utf-8",
	"/offline.html":          "text/html; charset=utf-8",
	"/icon-192.png":          "image/png",
	"/icon-512.png":          "image/png",
	"/icon-maskable-512.png": "image/png",
	"/apple-touch-icon.png":  "image/png",
	"/hls.light.min.js":      "text/javascript; charset=utf-8", // hls.js 1.5.17 (Apache-2.0), the browser player
}

func (a *App) routes() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache") // always check for a newer page after an update
		w.Write(indexHTML)
	})
	for p, ct := range appTypes {
		p, ct := p, ct
		m.HandleFunc("GET "+p, func(w http.ResponseWriter, r *http.Request) {
			b, err := appFiles.ReadFile("web" + p)
			if err != nil {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", ct)
			if p == "/sw.js" {
				w.Header().Set("Cache-Control", "no-cache") // so a new version of the app is picked up
			}
			w.Write(b)
		})
	}
	m.HandleFunc("POST /api/watch", a.apiWatch)
	m.HandleFunc("DELETE /api/watch/{id}", a.apiStopWatch)
	m.HandleFunc("GET /api/watch/{id}", a.apiWatchStatus)
	m.HandleFunc("POST /api/watch/{id}/report", a.apiWatchReport)
	m.HandleFunc("GET /watch/{id}/{file}", a.serveWatch)
	m.HandleFunc("GET /api/status", a.apiStatus)
	m.HandleFunc("GET /api/channels", a.apiChannels)
	m.HandleFunc("PUT /api/channels/{id}/favorite", a.apiSetFavorite)
	m.HandleFunc("GET /api/guide", a.apiGuide)
	m.HandleFunc("GET /api/scores", a.apiScores)
	m.HandleFunc("GET /api/recordings", a.apiRecordings)
	m.HandleFunc("POST /api/recordings", a.apiRecord)
	m.HandleFunc("DELETE /api/recordings/{id}", a.apiDeleteRecording)
	m.HandleFunc("POST /api/recordings/{id}/alternative", a.apiAlternative)
	m.HandleFunc("GET /api/recordings/{id}/stream", a.apiRecordingStream)
	m.HandleFunc("GET /api/recordings/{id}/poster", a.apiPoster)
	m.HandleFunc("GET /api/img/{h}", a.apiImage)
	m.HandleFunc("PUT /api/recordings/{id}/progress", a.apiProgress)
	m.HandleFunc("GET /api/rules", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, a.rules.list()) })
	m.HandleFunc("POST /api/rules", a.apiAddRule)
	m.HandleFunc("PUT /api/rules/{id}", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			KeepLast int `json:"keepLast"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<12)).Decode(&req); err != nil || req.KeepLast < 0 {
			fail(w, 400, "send JSON: {\"keepLast\": n} (0 = keep all)")
			return
		}
		if !a.setKeepLast(r.PathValue("id"), req.KeepLast) {
			fail(w, 404, "no such rule")
			return
		}
		writeJSON(w, map[string]string{"status": "saved"})
	})
	m.HandleFunc("DELETE /api/rules/{id}", func(w http.ResponseWriter, r *http.Request) {
		if !a.removeRule(r.PathValue("id")) {
			fail(w, 404, "no such rule")
			return
		}
		writeJSON(w, map[string]string{"status": "removed"})
	})
	m.HandleFunc("GET /api/events", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, recentEvents(50)) })
	m.HandleFunc("GET /api/settings", func(w http.ResponseWriter, r *http.Request) {
		a.mu.RLock()
		defer a.mu.RUnlock()
		writeJSON(w, map[string]any{"padBeforeSec": a.settings.PadBeforeSec, "padAfterSec": a.settings.PadAfterSec, "sportsPadAfterSec": a.settings.SportsPadAfterSec, "minFreeGB": a.settings.MinFreeGB,
			"detectCommercials": a.settings.DetectCommercials, "cutCommercials": a.settings.CutCommercials, "convert": a.settings.Convert, "ffmpeg": ffmpegPath() != "",
			"gpu": deviceExists("/dev/dri/renderD128")})
	})
	m.HandleFunc("PUT /api/settings", a.apiSettings)
	m.HandleFunc("GET /api/sources", a.apiSources)
	m.HandleFunc("POST /api/sources", a.apiAddSource)
	m.HandleFunc("DELETE /api/sources/{id}", a.apiDeleteSource)
	m.HandleFunc("GET /api/sources/{id}/categories", a.apiCategories)
	m.HandleFunc("PUT /api/sources/{id}/categories", a.apiSetCategories)
	m.HandleFunc("POST /api/refresh", func(w http.ResponseWriter, r *http.Request) {
		a.requestRefresh()
		writeJSON(w, map[string]string{"status": "refreshing"})
	})
	m.HandleFunc("GET /live/{id}", a.live)
	m.HandleFunc("GET /small/{kind}/{id}", a.smallStream)
	m.HandleFunc("GET /channels.m3u", a.playlist)
	m.HandleFunc("GET /xmltv.xml", a.xmltv)
	return a.auth(m)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

func (a *App) apiStatus(w http.ResponseWriter, r *http.Request) {
	a.mu.RLock()
	type src struct {
		Source
		*SourceStatus
		InUse int `json:"inUse"`
	}
	leases := a.tuners.snapshot()
	sources := []src{}
	for _, s := range a.settings.Sources {
		st := a.srcStatus[s.ID]
		if st == nil {
			st = &SourceStatus{}
		}
		n := 0
		for _, l := range leases {
			if l.Source == s.ID {
				n++
			}
		}
		sources = append(sources, src{s, st, n})
	}
	channels := len(a.channels)
	a.mu.RUnlock()
	recording := 0
	for _, x := range a.recs.all() {
		if x.Status == "recording" {
			recording++
		}
	}
	free, total := diskSpace(a.recDir)
	writeJSON(w, map[string]any{
		"name": "Live TV Home DVR", "version": version, "uptimeSec": int64(time.Since(a.started).Seconds()),
		"channels": channels, "recordingNow": recording, "sources": sources, "streams": leases,
		"diskFreeBytes": free, "diskTotalBytes": total, "time": time.Now().Unix(),
		// What Live TV Home can use: signed links (?t=) and small streams (/small/…) for away from home.
		"features": []string{"signed", "small"}, "outside": outside(r),
	})
}

func (a *App) apiChannels(w http.ResponseWriter, r *http.Request) {
	a.mu.RLock()
	out := make([]Channel, len(a.channels))
	for i, c := range a.channels {
		out[i] = a.servedChannel(c)
	}
	a.mu.RUnlock()
	writeJSON(w, out)
}

// servedChannel: a copy of a channel to send, with its logo through the DVR and the favorite mark
// chosen in the DVR, if any. Call with a.mu held.
func (a *App) servedChannel(c *Channel) Channel {
	x := *c
	x.guideKeys = nil
	x.Favorite = a.isFavorite(c)
	x.LogoImg = a.imgLink(c.Logo)
	return x
}

// GET /api/guide?start=<unix>&hours=<n>&channel=<id>: each channel with its airings in that window.
func (a *App) apiGuide(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	start, _ := strconv.ParseInt(q.Get("start"), 10, 64)
	if start == 0 {
		start = time.Now().Unix()
	}
	hours, _ := strconv.Atoi(q.Get("hours"))
	if hours <= 0 {
		hours = 6
	}
	if hours > 24*14 {
		hours = 24 * 14
	}
	end := start + int64(hours)*3600
	only := q.Get("channel")
	type row struct {
		Channel Channel  `json:"channel"`
		Airings []Airing `json:"airings"`
	}
	a.mu.RLock()
	out := []row{}
	for _, c := range a.channels {
		if only != "" && c.ID != only {
			continue
		}
		list := []Airing{}
		for _, x := range a.guide[c.ID] {
			if x.End > start && x.Start < end {
				x.Img = a.imgLink(x.Image)
				list = append(list, x)
			}
		}
		out = append(out, row{a.servedChannel(c), list})
	}
	a.mu.RUnlock()
	// Scores are looked up outside the lock: the first look at a day's games waits for ESPN.
	var airings []*Airing
	var channelOf []string
	for _, r := range out {
		for i := range r.Airings {
			airings = append(airings, &r.Airings[i])
			channelOf = append(channelOf, r.Channel.ID)
		}
	}
	a.addScores(airings, channelOf)
	writeJSON(w, out)
}

func (a *App) apiRecordings(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, a.withConflicts(a.withPosters(r, a.recs.all())))
}

// POST /api/recordings/{id}/alternative: a recording that won't get a tuner is recorded at the
// later airing its conflict suggests instead.
func (a *App) apiAlternative(w http.ResponseWriter, r *http.Request) {
	got, err := a.moveToAlternative(r.PathValue("id"))
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	writeJSON(w, got)
}

// POST /api/recordings {"channelId": "...", "start": <unix>} records the show on at that time;
// add "end" and "title" to record a stretch of time the guide doesn't list.
func (a *App) apiRecord(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ChannelID string `json:"channelId"`
		Start     int64  `json:"start"`
		End       int64  `json:"end"`
		Title     string `json:"title"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&req); err != nil {
		fail(w, 400, "send JSON: {\"channelId\": ..., \"start\": unix seconds}")
		return
	}
	if req.Start == 0 {
		req.Start = time.Now().Unix()
	}
	rec, err := a.schedule(req.ChannelID, req.Start, req.End, req.Title)
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	a.tick() // something on now starts right away
	a.reportConflicts()
	rec, _ = a.recs.get(rec.ID)
	if c := a.conflicts()[rec.ID]; c != nil {
		rec.Conflict = c
	}
	writeJSON(w, rec)
}

// DELETE /api/recordings/{id}: cancel a scheduled one, stop one in progress (what was recorded is
// kept), or remove one from the library (?deleteFile=1 also deletes the file).
func (a *App) apiDeleteRecording(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	rec, ok := a.recs.get(id)
	if !ok {
		fail(w, 404, "no such recording")
		return
	}
	switch rec.Status {
	case "recording":
		a.stopRecording(id)
		writeJSON(w, map[string]string{"status": "stopping"})
		return
	}
	if rec.Status == "scheduled" && rec.RuleID != "" {
		a.rules.skip(rec.ChannelID, rec.Start) // so the series rule doesn't schedule it again
	}
	if r.URL.Query().Get("deleteFile") == "1" {
		if err := a.deleteRecording(id); err != nil {
			fail(w, 500, "couldn't delete the file: "+err.Error())
			return
		}
	} else {
		a.recs.mu.Lock()
		delete(a.recs.items, id)
		a.recs.mu.Unlock()
	}
	a.recs.save()
	writeJSON(w, map[string]string{"status": "removed"})
}

// GET /api/recordings/{id}/stream plays the file, with seeking (HTTP ranges). It works while the
// recording is still going, up to what's been written so far.
func (a *App) apiRecordingStream(w http.ResponseWriter, r *http.Request) {
	rec, ok := a.recs.get(r.PathValue("id"))
	if !ok || rec.File == "" {
		fail(w, 404, "no such recording")
		return
	}
	f, err := os.Open(filepath.Join(a.recDir, rec.File))
	if err != nil {
		fail(w, 404, "the file is missing")
		return
	}
	defer f.Close()
	st, _ := f.Stat()
	w.Header().Set("Content-Type", "video/mp2t")
	http.ServeContent(w, r, filepath.Base(rec.File), st.ModTime(), f)
}

// POST /api/rules {"channelId", "start", "mode": "new"|"all", "anyChannel": bool} records the
// series of the show on at that time: "new" = new episodes only, "all" = every episode not
// recorded yet. Answers with the rule and how many recordings it scheduled.
func (a *App) apiAddRule(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ChannelID  string `json:"channelId"`
		Start      int64  `json:"start"`
		Mode       string `json:"mode"`
		AnyChannel bool   `json:"anyChannel"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&req); err != nil {
		fail(w, 400, "send JSON: {\"channelId\": ..., \"start\": unix seconds, \"mode\": \"new\" or \"all\"}")
		return
	}
	rule, err := a.addRule(req.ChannelID, req.Start, req.Mode, req.AnyChannel)
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	n := a.applyRules()
	a.tick()
	a.reportConflicts()
	writeJSON(w, map[string]any{"rule": rule, "scheduled": n})
}

// PUT /api/settings {"padBeforeSec", "padAfterSec"}: how early recordings start and how late they
// run (0 to 30 minutes each). Applies to recordings scheduled from now on, and to ones already
// scheduled that haven't started.
func (a *App) apiSettings(w http.ResponseWriter, r *http.Request) {
	var req struct {
		PadBefore *int    `json:"padBeforeSec"`
		PadAfter  *int    `json:"padAfterSec"`
		Sports    *int    `json:"sportsPadAfterSec"`
		MinFree   *int    `json:"minFreeGB"`
		Detect    *bool   `json:"detectCommercials"`
		Cut       *bool   `json:"cutCommercials"`
		Convert   *string `json:"convert"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<12)).Decode(&req); err != nil {
		fail(w, 400, "send JSON: {\"padBeforeSec\": n, \"padAfterSec\": n}")
		return
	}
	ok := func(p *int) bool { return p == nil || (*p >= 0 && *p <= 1800) }
	if !ok(req.PadBefore) || !ok(req.PadAfter) {
		fail(w, 400, "padding must be between 0 and 30 minutes")
		return
	}
	if req.Sports != nil && (*req.Sports < 0 || *req.Sports > 3*3600) {
		fail(w, 400, "extra time after sports must be between 0 and 3 hours")
		return
	}
	if req.MinFree != nil && (*req.MinFree < 0 || *req.MinFree > 100000) {
		fail(w, 400, "free space must be between 0 and 100000 GB")
		return
	}
	a.mu.Lock()
	if req.PadBefore != nil {
		a.settings.PadBeforeSec = *req.PadBefore
	}
	if req.PadAfter != nil {
		a.settings.PadAfterSec = *req.PadAfter
	}
	if req.Sports != nil {
		a.settings.SportsPadAfterSec = *req.Sports
	}
	if req.MinFree != nil {
		a.settings.MinFreeGB = *req.MinFree
	}
	if req.Cut != nil {
		a.settings.CutCommercials = *req.Cut
	}
	if req.Detect != nil {
		a.settings.DetectCommercials = *req.Detect
	}
	if req.Convert != nil && (*req.Convert == "off" || *req.Convert == "gpu" || *req.Convert == "cpu") {
		a.settings.Convert = *req.Convert
	}
	before, after, sports := a.settings.PadBeforeSec, a.settings.PadAfterSec, a.settings.SportsPadAfterSec
	cur := a.settings
	a.mu.Unlock()
	if err := a.saveSettings(); err != nil {
		fail(w, 500, err.Error())
		return
	}
	a.recs.mu.Lock()
	for _, x := range a.recs.items {
		if x.Status == "scheduled" {
			x.PadBefore, x.PadAfter = before, padAfterFor(cur, x.Categories)
		}
	}
	a.recs.mu.Unlock()
	a.recs.save()
	ev("RULE", "recordings now start %d s early and run %d s late (%d min more for sports)", before, after, sports/60)
	a.reportConflicts()
	go a.cleanup()
	a.mu.RLock()
	minFree := a.settings.MinFreeGB
	a.mu.RUnlock()
	if req.Detect != nil || req.Convert != nil || req.Cut != nil { // recordings that the new choice applies to
		for _, x := range a.recs.all() {
			if x.Status == "done" && a.needsPost(x) {
				a.queuePost(x.ID)
			}
		}
	}
	writeJSON(w, map[string]int{"padBeforeSec": before, "padAfterSec": after, "sportsPadAfterSec": sports, "minFreeGB": minFree})
}

// PUT /api/recordings/{id}/progress {"position": seconds, "watched": bool}
func (a *App) apiProgress(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Position int64 `json:"position"`
		Watched  *bool `json:"watched"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<12)).Decode(&req); err != nil {
		fail(w, 400, "send JSON: {\"position\": seconds}")
		return
	}
	id := r.PathValue("id")
	if _, ok := a.recs.get(id); !ok {
		fail(w, 404, "no such recording")
		return
	}
	a.recs.update(id, func(x *Recording) {
		x.Position = req.Position
		if req.Watched != nil {
			x.Watched = *req.Watched
		}
	})
	writeJSON(w, map[string]string{"status": "saved"})
}

func (a *App) apiSources(w http.ResponseWriter, r *http.Request) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	writeJSON(w, append([]Source{}, a.settings.Sources...))
}

// POST /api/sources {"kind": "m3u", "name": ..., "url": ..., "guide": ..., "tuners": n}
// or {"kind": "hdhomerun", "url": "http://192.168.1.50"} for a tuner discovery can't see.
func (a *App) apiAddSource(w http.ResponseWriter, r *http.Request) {
	var s Source
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&s); err != nil {
		fail(w, 400, "send JSON with kind, name and url")
		return
	}
	s.URL = strings.TrimSpace(s.URL)
	if s.Kind == "hdhomerun" && s.URL != "" && !strings.Contains(s.URL, "://") {
		s.URL = "http://" + s.URL
	}
	if u, err := url.Parse(s.URL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		fail(w, 400, "the address must start with http:// or https://")
		return
	}
	if s.Kind != "m3u" && s.Kind != "hdhomerun" {
		fail(w, 400, "kind must be m3u or hdhomerun")
		return
	}
	if s.Name == "" {
		s.Name = map[string]string{"m3u": "IPTV", "hdhomerun": "HDHomeRun"}[s.Kind]
	}
	s.ID = s.Kind + "-" + newID()
	a.mu.Lock()
	if s.Kind == "m3u" {
		for _, existing := range a.settings.Sources {
			if existing.Kind == "m3u" {
				a.mu.Unlock()
				fail(w, 409, "only one IPTV source is allowed; remove the existing one first")
				return
			}
		}
	}
	a.settings.Sources = append(a.settings.Sources, s)
	a.mu.Unlock()
	if err := a.saveSettings(); err != nil {
		fail(w, 500, err.Error())
		return
	}
	a.requestRefresh()
	writeJSON(w, s)
}

// GET /api/sources/{id}/categories: an IPTV source's categories (playlist groups), with channel
// counts and which are left out, as of its last load.
func (a *App) apiCategories(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	a.mu.RLock()
	var src *Source
	for i := range a.settings.Sources {
		if a.settings.Sources[i].ID == id {
			src = &a.settings.Sources[i]
		}
	}
	hidden := map[string]bool{}
	if src != nil {
		for _, g := range src.Hidden {
			hidden[g] = true
		}
	}
	a.mu.RUnlock()
	if src == nil || src.Kind != "m3u" {
		fail(w, 404, "no such IPTV source")
		return
	}
	categoriesMu.Lock()
	cats := append([]Category{}, categoriesBySource[id]...)
	categoriesMu.Unlock()
	for i := range cats {
		cats[i].Hidden = hidden[cats[i].Name]
	}
	writeJSON(w, map[string]any{"categories": cats, "maxChannels": maxIPTVChannels})
}

// PUT /api/sources/{id}/categories {"hidden": ["Sports", ...]}: which categories to leave out.
// Categories the playlist adds later are included until they're left out here.
func (a *App) apiSetCategories(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Hidden []string `json:"hidden"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4<<20)).Decode(&req); err != nil {
		fail(w, 400, "send JSON: {\"hidden\": [category names]}")
		return
	}
	id := r.PathValue("id")
	a.mu.Lock()
	found := false
	for i := range a.settings.Sources {
		if a.settings.Sources[i].ID == id && a.settings.Sources[i].Kind == "m3u" {
			a.settings.Sources[i].Hidden = req.Hidden
			found = true
		}
	}
	a.mu.Unlock()
	if !found {
		fail(w, 404, "no such IPTV source")
		return
	}
	if err := a.saveSettings(); err != nil {
		fail(w, 500, err.Error())
		return
	}
	ev("GUIDE", "IPTV categories changed: %d left out · reloading channels", len(req.Hidden))
	a.requestRefresh()
	writeJSON(w, map[string]any{"status": "saved", "hidden": len(req.Hidden)})
}

func (a *App) apiDeleteSource(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	a.mu.Lock()
	found := false
	for i, s := range a.settings.Sources {
		if s.ID == id {
			a.settings.Sources = append(a.settings.Sources[:i], a.settings.Sources[i+1:]...)
			found = true
			// A tuner removed by hand shouldn't come straight back from discovery.
			if s.Kind == "hdhomerun" {
				a.settings.AutoHDHomeRun = false
			}
			break
		}
	}
	a.mu.Unlock()
	if !found {
		fail(w, 404, "no such source")
		return
	}
	if err := a.saveSettings(); err != nil {
		fail(w, 500, err.Error())
		return
	}
	a.requestRefresh()
	writeJSON(w, map[string]string{"status": "removed"})
}

// ---- live TV ----

// GET /live/{id}: the channel's stream, through one of the server's tuners. A recording that needs
// the tuner takes it back, which ends this stream.
func (a *App) live(w http.ResponseWriter, r *http.Request) {
	if id, ok := strings.CutSuffix(r.PathValue("id"), ".m3u8"); ok {
		a.liveHLS(w, r, id)
		return
	}
	ch, _ := a.channel(r.PathValue("id"))
	if ch == nil {
		http.Error(w, "No such channel", 404)
		return
	}
	// Everyone on this channel shares one tuner (see share.go).
	s, h, err := a.join(ch, "live", clientName(r))
	if err != nil {
		http.Error(w, "All tuners are busy recording", http.StatusServiceUnavailable)
		return
	}
	defer h.leave(s)
	ev("LIVE", "%s %s → %s", ch.Number, ch.Name, clientName(r))
	w.Header().Set("Content-Type", "video/mp2t")
	w.Header().Set("Cache-Control", "no-store")
	fl, _ := w.(http.Flusher)
	err = drain(r.Context(), s, h, func(b []byte) error {
		if _, err := w.Write(b); err != nil {
			return err
		}
		if fl != nil {
			fl.Flush()
		}
		return nil
	})
	if err != nil && r.Context().Err() == nil {
		ev("LIVE", "%s ended (%v)", ch.Number, err)
	}
}

// GET /live/{id}.m3u8: an HLS channel's playlist, with every link made absolute, so the player
// streams it the normal HLS way (adaptive quality, the provider's own ad breaks) straight from the
// provider. Other channels: their continuous stream.
func (a *App) liveHLS(w http.ResponseWriter, r *http.Request, id string) {
	ch, _ := a.channel(id)
	if ch == nil {
		http.Error(w, "No such channel", 404)
		return
	}
	if !ch.HLS {
		http.Redirect(w, r, "/live/"+url.PathEscape(id)+a.linkParam("?", "/live/"+id), http.StatusFound)
		return
	}
	text, from, err := fetchText(r.Context(), ch.Upstream)
	if err != nil {
		ev("WARN", "%s %s: the provider didn't answer (%v)", ch.Number, ch.Name, err)
		http.Error(w, "The provider didn't answer: "+err.Error(), http.StatusBadGateway)
		return
	}
	ev("LIVE", "%s %s → %s (HLS)", ch.Number, ch.Name, clientName(r))
	w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
	w.Header().Set("Cache-Control", "no-store")
	io.WriteString(w, rewriteHLS(text, from))
}

type flushWriter struct {
	w http.ResponseWriter
	f http.Flusher
}

func (fw flushWriter) Write(p []byte) (int, error) {
	n, err := fw.w.Write(p)
	if fw.f != nil {
		fw.f.Flush()
	}
	return n, err
}

func clientName(r *http.Request) string {
	if r.Header.Get("X-Watch") == "browser" {
		return "web player"
	}
	return clientAddr(r).String()
}

// ---- M3U + XMLTV: any IPTV player (and today's launcher, as an IPTV source) can use these ----

func baseURL(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

func (a *App) playlist(w http.ResponseWriter, r *http.Request) {
	base := baseURL(r)
	w.Header().Set("Content-Type", "audio/x-mpegurl; charset=utf-8")
	// The guide's address carries the key itself: a player keeps it for good, and a signed link expires.
	key := ""
	if a.apiKey != "" {
		key = "?key=" + url.QueryEscape(a.apiKey)
	}
	fmt.Fprintf(w, "#EXTM3U url-tvg=\"%s/xmltv.xml%s\"\n", base, key)
	a.mu.RLock()
	defer a.mu.RUnlock()
	q := func(s string) string { return strings.ReplaceAll(s, `"`, "'") }
	for _, c := range a.channels {
		ext := ""
		if c.HLS {
			ext = ".m3u8" // HLS channels: the provider's playlist, for the player to stream directly
		}
		fmt.Fprintf(w, "#EXTINF:-1 tvg-id=\"%s\" tvg-chno=\"%s\" tvg-name=\"%s\" tvg-logo=\"%s\" group-title=\"%s\",%s\n%s/live/%s%s%s\n",
			q(c.ID), q(c.Number), q(c.Name), q(c.Logo), q(c.SourceName), strings.ReplaceAll(c.Name, "\n", " "),
			base, url.PathEscape(c.ID), ext, a.linkParam("?", "/live/"+c.ID+ext))
	}
}

func (a *App) xmltv(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	io.WriteString(w, xml.Header+"<tv generator-info-name=\"Live TV Home DVR\">\n")
	esc := func(s string) string {
		var b strings.Builder
		_ = xml.EscapeText(&b, []byte(s))
		return b.String()
	}
	ts := func(t int64) string { return time.Unix(t, 0).UTC().Format("20060102150405 -0700") }
	a.mu.RLock()
	defer a.mu.RUnlock()
	for _, c := range a.channels {
		fmt.Fprintf(w, "<channel id=\"%s\"><display-name>%s</display-name><display-name>%s</display-name>",
			esc(c.ID), esc(c.Name), esc(c.Number))
		if c.Logo != "" {
			fmt.Fprintf(w, "<icon src=\"%s\"/>", esc(c.Logo))
		}
		io.WriteString(w, "</channel>\n")
	}
	for _, c := range a.channels {
		for _, p := range a.guide[c.ID] {
			fmt.Fprintf(w, "<programme start=\"%s\" stop=\"%s\" channel=\"%s\"><title>%s</title>",
				ts(p.Start), ts(p.End), esc(c.ID), esc(p.Title))
			if p.EpisodeTitle != "" {
				fmt.Fprintf(w, "<sub-title>%s</sub-title>", esc(p.EpisodeTitle))
			}
			if p.Synopsis != "" {
				fmt.Fprintf(w, "<desc>%s</desc>", esc(p.Synopsis))
			}
			for _, cat := range p.Categories {
				fmt.Fprintf(w, "<category>%s</category>", esc(cat))
			}
			if p.Image != "" {
				fmt.Fprintf(w, "<icon src=\"%s\"/>", esc(p.Image))
			}
			if p.Episode != "" {
				fmt.Fprintf(w, "<episode-num system=\"onscreen\">%s</episode-num>", esc(p.Episode))
			}
			if p.First {
				io.WriteString(w, "<new/>")
			}
			io.WriteString(w, "</programme>\n")
		}
	}
	io.WriteString(w, "</tv>\n")
}
