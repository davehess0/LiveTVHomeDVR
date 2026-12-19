package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Watching in the browser. Browsers can't play broadcast TV as it arrives (MPEG-2 video, AC-3
// sound), so a viewing session runs ffmpeg to make a browser-friendly HLS stream (H.264 + AAC) in
// a temporary folder, which the page plays. H.264 sources (IPTV, converted recordings) only have
// their sound converted. A session ends when nobody has asked for it for 45 seconds.

type watchSession struct {
	id       string
	dir      string
	cancel   context.CancelFunc
	done     chan struct{}
	mu       sync.Mutex
	lastUsed time.Time
	failure  string
	what     string // "4.1 WDAF-DT (converted to H.264)", for the event log
	owner    string // who started it, for a small stream: the next one from them replaces it
	outside  bool   // started from outside the home: counts against DVR_OUTSIDE_STREAMS until it ends
	released atomic.Bool
}

var watching = struct {
	sync.Mutex
	m map[string]*watchSession
}{m: map[string]*watchSession{}}

const maxWatchSessions = 3

// watchInput is what ffmpeg reads, and whether its video is already H.264.
type watchInput struct {
	url     string
	seek    float64 // recordings: start this far in (seconds)
	live    bool
	h264    bool
	headers string
	// fallback: an HLS channel's own playlist, read directly if the DVR's joined stream won't open
	fallback string
	onFail   func() // called if it doesn't play
}

// apiWatch: POST /api/watch {"channelId"} or {"recordingId", "start"} starts a session and answers
// {"id", "url"}; the page plays url (an HLS playlist).
func (a *App) apiWatch(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ChannelID   string  `json:"channelId"`
		RecordingID string  `json:"recordingId"`
		Start       float64 `json:"start"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<12)).Decode(&req); err != nil {
		fail(w, 400, "send JSON: {\"channelId\"} or {\"recordingId\", \"start\"}")
		return
	}
	s, code, msg := a.startWatch(r, req.ChannelID, req.RecordingID, req.Start, "")
	if s == nil {
		fail(w, code, msg)
		return
	}
	writeJSON(w, map[string]string{"id": s.id, "url": "/watch/" + s.id + "/index.m3u8"})
}

// smallStream: GET /small/live/{id}.m3u8 (and /small/recordings/{id}.m3u8?start=<s>): the same
// session as the web player's, made for a player that only takes a link. It answers with the
// session's playlist address. Live TV Home uses these away from home, where a channel as it
// arrives from the antenna (MPEG-2, up to 19 Mbit/s) is too big for a home's upload: this one is
// H.264 at 720p, about 3 Mbit/s. A new one from the same device (?c=, or its address) ends that
// device's last one, so changing channels doesn't pile up conversions.
func (a *App) smallStream(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSuffix(r.PathValue("id"), ".m3u8")
	owner := clientAddr(r).String() + "|" + r.URL.Query().Get("c")
	var s *watchSession
	var code int
	var msg string
	if r.PathValue("kind") == "recordings" {
		start, _ := strconv.ParseFloat(r.URL.Query().Get("start"), 64)
		s, code, msg = a.startWatch(r, "", id, start, owner)
	} else {
		s, code, msg = a.startWatch(r, id, "", 0, owner)
	}
	if s == nil {
		http.Error(w, msg, code)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, "/watch/"+s.id+"/index.m3u8", http.StatusFound)
}

// startWatch starts a session for a channel or a recording. On failure it returns nil and the
// HTTP status and message to answer with.
func (a *App) startWatch(r *http.Request, channelID, recordingID string, start float64, owner string) (*watchSession, int, string) {
	ff := ffmpegPath()
	if ff == "" {
		return nil, 501, "this install has no ffmpeg, so it can't convert streams"
	}
	var in watchInput
	what := ""
	switch {
	case channelID != "":
		ch, _ := a.channel(channelID)
		if ch == nil {
			return nil, 404, "no such channel"
		}
		in.live = true
		what = ch.Number + " " + ch.Name
		// Through the DVR's own live stream (HLS channels arrive joined into one continuous
		// stream), so the tuner or IPTV connection is shared with TVs and recordings, and the
		// provider sees the same requests as when recording.
		in.url = "http://" + a.loopback() + "/live/" + url.PathEscape(ch.ID)
		in.headers = "X-Watch: browser\r\n"
		if a.apiKey != "" {
			in.headers += "X-Api-Key: " + a.apiKey + "\r\n"
		}
		if !isTunerSource(ch.Source) { // IPTV: usually H.264, but not always
			id := ch.ID
			if h, ok := knownH264(id, time.Now()); ok { // found when it was last watched (codecs.go)
				in.h264 = h
				in.onFail = func() { a.forgetCodec(id) } // the channel changed: look again next time
			} else if h, found := probeCodec(r.Context(), ff, in.url, in.headers); found {
				in.h264 = h
				a.rememberCodec(id, h)
			}
		}
		if ch.HLS {
			in.fallback = ch.Upstream
		}
	case recordingID != "":
		rec, ok := a.recs.get(recordingID)
		if !ok || rec.File == "" {
			return nil, 404, "no such recording"
		}
		in.url = filepath.Join(a.recDir, rec.File)
		in.seek = start
		in.h264 = rec.Converted || rec.AlreadyH264 || probeH264(r.Context(), ff, in.url, "")
		what = strings.TrimSpace(rec.Title + " " + rec.Episode)
	default:
		return nil, 400, "say which channel or recording"
	}

	out := outside(r)
	watching.Lock()
	if owner != "" { // this device's previous small stream (the channel it just left)
		for id, old := range watching.m {
			if old.owner == owner {
				delete(watching.m, id)
				old.release()
				go old.stop()
			}
		}
	}
	if len(watching.m) >= maxWatchSessions {
		watching.Unlock()
		return nil, 503, fmt.Sprintf("already converting %d streams: stop one first", maxWatchSessions)
	}
	if out && !a.takeOutsideStream() {
		watching.Unlock()
		return nil, 503, fmt.Sprintf("Already playing on %d devices away from home (DVR_OUTSIDE_STREAMS). Stop one first.", a.outsideLimit())
	}
	id := randomID()
	dir := filepath.Join(os.TempDir(), "livetvhomedvr-watch", id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		if out {
			outsideStreams.Add(-1)
		}
		watching.Unlock()
		return nil, 500, err.Error()
	}
	ctx, cancel := context.WithCancel(a.ctx)
	mode := map[bool]string{true: "sound converted", false: "converted to H.264"}[in.h264]
	s := &watchSession{id: id, dir: dir, cancel: cancel, done: make(chan struct{}), lastUsed: time.Now(), what: what + " (" + mode + ")",
		owner: owner, outside: out}
	watching.m[id] = s
	watching.Unlock()

	a.mu.RLock()
	gpu := a.settings.Convert == "gpu" && deviceExists("/dev/dri/renderD128")
	a.mu.RUnlock()
	go s.run(ctx, ff, in, gpu)
	to := "browser"
	if owner != "" {
		to = "small stream for " + clientName(r)
	}
	if out {
		to += ", away from home"
	}
	ev("LIVE", "%s → %s (%s)", what, to, mode)
	return s, 0, ""
}

func randomID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// loopback is the DVR's own address from inside the container.
func (a *App) loopback() string {
	host, port, err := net.SplitHostPort(a.listen)
	if err != nil || port == "" {
		return "127.0.0.1:8866"
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	return net.JoinHostPort(host, port)
}

var h264Re = regexp.MustCompile(`Stream #\d+:\d+[^:]*: Video: h264`)

// probeH264 reports whether a source's video is H.264 (a few seconds' look at it).
func probeH264(ctx context.Context, ff, src, headers string) bool {
	h, _ := probeCodec(ctx, ff, src, headers)
	return h
}

var videoRe = regexp.MustCompile(`Stream #\d+:\d+[^:]*: Video: `)

// probeCodec is probeH264, also telling whether any video was found at all (false: the stream
// didn't open, so there's no answer worth keeping).
func probeCodec(ctx context.Context, ff, src, headers string) (h264, found bool) {
	c, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	args := []string{"-hide_banner", "-nostdin"}
	if headers != "" {
		args = append(args, "-headers", headers)
	}
	b, _ := exec.CommandContext(c, ff, append(args, "-t", "0.1", "-i", src)...).CombinedOutput()
	return h264Re.Match(b), videoRe.Match(b)
}

// vaapiSEI: the extra data the Intel-graphics encoder writes into the video. Not "a53_cc" (the
// broadcast's closed captions): those overflow its 8 KB header buffer and every frame fails
// ("Access unit too large", error -28, which ffmpeg reports as "No space left on device").
const vaapiSEI = "timing+recovery_point"

// keyFrames: converted video gets a key frame each second for its first 4 seconds (where the short
// first pieces of live video are cut, see watchArgs), then every 4 seconds (one per piece).
const keyFrames = "expr:if(lt(t,4),gte(t,n_forced),gte(t,4*(n_forced-3)))"

// watchArgs builds the ffmpeg command for a session.
func watchArgs(in watchInput, dir string, gpu bool) []string {
	args := []string{"-hide_banner", "-nostdin", "-nostats", "-loglevel", "level+info"}
	if in.headers != "" {
		args = append(args, "-headers", in.headers)
	}
	if !in.h264 && gpu {
		args = append(args, "-hwaccel", "vaapi", "-hwaccel_device", "/dev/dri/renderD128", "-hwaccel_output_format", "vaapi")
	}
	if in.seek > 0 {
		args = append(args, "-ss", strconv.FormatFloat(in.seek, 'f', 1, 64))
	}
	if in.live {
		args = append(args, "-fflags", "+genpts")
	}
	args = append(args, "-i", in.url, "-map", "0:v:0", "-map", "0:a:0?")
	switch {
	case in.h264:
		args = append(args, "-c:v", "copy")
	case gpu:
		args = append(args, "-vf", "deinterlace_vaapi=auto=1,scale_vaapi=w=-2:h=720", "-c:v", "h264_vaapi", "-qp", "24",
			"-sei", vaapiSEI,
			"-force_key_frames", keyFrames)
	default:
		args = append(args, "-vf", "yadif=deint=interlaced,scale=-2:720", "-c:v", "libx264", "-preset", "veryfast",
			"-crf", "23", "-force_key_frames", keyFrames)
	}
	args = append(args, "-c:a", "aac", "-ac", "2", "-b:a", "160k", "-f", "hls", "-hls_time", "4",
		"-hls_segment_filename", filepath.Join(dir, "seg%05d.ts"))
	if in.live {
		// The first pieces are 1 second long, so the picture starts about 3 seconds sooner: the
		// page can't play anything until the first piece is whole. (Converted video has a key frame
		// each second to cut at for its first 4 seconds; H.264 passed on cuts at its own.)
		args = append(args, "-hls_init_time", "1")
		args = append(args, "-hls_list_size", "12", "-hls_flags", "delete_segments+independent_segments")
	} else {
		args = append(args, "-hls_list_size", "0", "-hls_playlist_type", "event")
	}
	return append(args, filepath.Join(dir, "index.m3u8"))
}

func (s *watchSession) run(ctx context.Context, ff string, in watchInput, gpu bool) {
	defer crashReport()
	defer close(s.done)
	msg, started := s.runOnce(ctx, ff, in, gpu)
	if msg != "" && !started && in.fallback != "" && ctx.Err() == nil {
		// The DVR's joined stream wouldn't open: read the provider's playlist directly instead.
		ev("LIVE", "browser: trying the provider's own playlist (%s)", firstLine(msg))
		_ = os.RemoveAll(s.dir)
		_ = os.MkdirAll(s.dir, 0o755)
		in.url, in.headers, in.fallback = in.fallback, "User-Agent: LiveTVHomeDVR/"+version+"\r\n", ""
		msg, _ = s.runOnce(ctx, ff, in, gpu)
	}
	if msg != "" {
		if in.onFail != nil {
			in.onFail()
		}
		s.fail(msg)
	}
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > 160 {
		s = s[:160] + "…"
	}
	return s
}

// ffLog keeps the start of ffmpeg's output (what it found and how it's converting it) and its
// latest lines (why it stopped).
type ffLog struct {
	mu   sync.Mutex
	head strings.Builder
	tail limitedWriter
}

func newFFLog() *ffLog {
	l := &ffLog{}
	l.tail.b = &strings.Builder{}
	l.tail.max = 8 << 10
	return l
}

func (l *ffLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.head.Len() < 16<<10 {
		l.head.Write(p)
	}
	return l.tail.Write(p)
}

// errors: ffmpeg's error lines (it runs with "level+info", so each line says its level).
func (l *ffLog) errors() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for _, line := range strings.Split(l.tail.b.String(), "\n") {
		if i := strings.Index(line, "[error] "); i >= 0 {
			out = append(out, strings.TrimSpace(line[:i]+line[i+len("[error] "):]))
		} else if i := strings.Index(line, "[fatal] "); i >= 0 {
			out = append(out, strings.TrimSpace(line[:i]+line[i+len("[fatal] "):]))
		}
	}
	return strings.Join(out, " ")
}

var streamLine = regexp.MustCompile(`Stream #0:\d+[^:]*: (Video|Audio): ([^,\s]+)`)
var mapLine = regexp.MustCompile(`(?m)Stream #0:\d+ -> #0:\d+ \((.*)\)\s*$`)

// found: "video h264, audio ac3 (ac3 → aac)" from what ffmpeg printed on starting.
func (l *ffLog) found() string {
	l.mu.Lock()
	h := l.head.String()
	l.mu.Unlock()
	var parts []string
	for _, m := range streamLine.FindAllStringSubmatch(h, 6) {
		parts = append(parts, strings.ToLower(m[1])+" "+m[2])
	}
	var maps []string
	for _, m := range mapLine.FindAllStringSubmatch(h, 4) {
		maps = append(maps, strings.ReplaceAll(strings.ReplaceAll(m[1], " (native)", ""), " -> ", " → "))
	}
	out := strings.Join(parts, ", ")
	if len(maps) > 0 {
		out += " (" + strings.Join(maps, "; ") + ")"
	}
	if !strings.Contains(h, ": Audio: ") && strings.Contains(h, ": Video: ") {
		out += "; no sound found"
	}
	return out
}

// runOnce runs ffmpeg once: msg says why it failed ("" if it didn't), started whether it got as far
// as making video.
func (s *watchSession) runOnce(ctx context.Context, ff string, in watchInput, gpu bool) (msg string, started bool) {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	cmd := exec.CommandContext(ctx, ff, watchArgs(in, s.dir, gpu)...)
	log := newFFLog()
	cmd.Stderr = log
	if err := cmd.Start(); err != nil {
		return err.Error(), false
	}
	var startedFlag atomic.Bool
	// Nothing playable within 45 s: stop, and say so (rather than the page waiting forever).
	stalled := make(chan struct{})
	go func() {
		start := time.Now()
		for time.Since(start) < startLimit {
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Second):
			}
			if _, err := os.Stat(filepath.Join(s.dir, "index.m3u8")); err == nil {
				startedFlag.Store(true)
				ev("LIVE", "browser: %s", log.found())
				return
			}
		}
		close(stalled)
		stop()
	}()
	err := cmd.Wait()
	select {
	case <-stalled:
		msg := fmt.Sprintf("nothing arrived from the channel in %d seconds", int(startLimit/time.Second))
		if t := log.errors(); t != "" {
			msg += ": " + t
		}
		return msg, false
	default:
	}
	if err != nil && ctx.Err() == nil {
		msg := log.errors()
		if msg == "" {
			msg = err.Error()
		}
		return msg, startedFlag.Load()
	}
	return "", startedFlag.Load()
}

// startLimit: how long a session may take to make its first piece of video.
var startLimit = 45 * time.Second

func (s *watchSession) fail(msg string) {
	s.mu.Lock()
	s.failure = msg
	s.mu.Unlock()
	ev("WARN", "browser playback stopped: %s", msg)
}

func (s *watchSession) touch() {
	s.mu.Lock()
	s.lastUsed = time.Now()
	s.mu.Unlock()
}

// release gives back its outside-stream place (once).
func (s *watchSession) release() {
	if s.outside && s.released.CompareAndSwap(false, true) {
		outsideStreams.Add(-1)
	}
}

func (s *watchSession) stop() {
	s.release()
	s.cancel()
	select {
	case <-s.done:
	case <-time.After(5 * time.Second):
	}
	_ = os.RemoveAll(s.dir)
}

// serveWatch: GET /watch/{id}/{file}: the session's playlist and segments. The playlist waits up to
// 20 s for ffmpeg's first segments. (The id is long and random, so these need no API key.)
func (a *App) serveWatch(w http.ResponseWriter, r *http.Request) {
	watching.Lock()
	s := watching.m[r.PathValue("id")]
	watching.Unlock()
	file := r.PathValue("file")
	if s == nil || file != filepath.Base(file) || !(file == "index.m3u8" || strings.HasSuffix(file, ".ts")) {
		http.NotFound(w, r)
		return
	}
	s.touch()
	path := filepath.Join(s.dir, file)
	deadline := time.Now().Add(20 * time.Second)
	for {
		if _, err := os.Stat(path); err == nil {
			break
		}
		s.mu.Lock()
		failure := s.failure
		s.mu.Unlock()
		select {
		case <-s.done:
			if failure == "" {
				failure = "the stream ended"
			}
			http.Error(w, "Couldn't play this: "+failure, http.StatusBadGateway)
			return
		case <-r.Context().Done():
			return
		case <-time.After(250 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			http.Error(w, "The stream didn't start in time", http.StatusGatewayTimeout)
			return
		}
	}
	if file == "index.m3u8" {
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		w.Header().Set("Cache-Control", "no-store")
	} else {
		w.Header().Set("Content-Type", "video/mp2t")
	}
	http.ServeFile(w, r, path)
}

// apiWatchStatus: GET /api/watch/{id}: whether a session is still going, and why it stopped if not
// (the player shows this instead of the browser's short error code).
func (a *App) apiWatchStatus(w http.ResponseWriter, r *http.Request) {
	watching.Lock()
	s := watching.m[r.PathValue("id")]
	watching.Unlock()
	if s == nil {
		writeJSON(w, map[string]any{"running": false, "error": "The stream ended (closed, or idle for 45 s)."})
		return
	}
	s.mu.Lock()
	failure := s.failure
	s.mu.Unlock()
	select {
	case <-s.done:
		if failure == "" {
			failure = "The stream ended."
		}
		writeJSON(w, map[string]any{"running": false, "error": failure})
	default:
		writeJSON(w, map[string]any{"running": true})
	}
}

// apiWatchReport: POST /api/watch/{id}/report {"error"}: the browser couldn't play a session that
// the DVR made fine. Into the event log, with what was playing and how it was converted.
func (a *App) apiWatchReport(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Error   string `json:"error"`
		Browser string `json:"browser"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 1<<12)).Decode(&req)
	watching.Lock()
	s := watching.m[r.PathValue("id")]
	watching.Unlock()
	what := "a stream"
	if s != nil {
		what = s.what
	}
	clip := func(t string, n int) string {
		t = strings.TrimSpace(t)
		if len(t) > n {
			t = t[:n] + "…"
		}
		return t
	}
	ev("WARN", "web player couldn't play %s: %s [%s]", what, clip(req.Error, 300), clip(req.Browser, 120))
	writeJSON(w, map[string]string{"status": "noted"})
}

// apiStopWatch: DELETE /api/watch/{id}, when the page closes its player.
func (a *App) apiStopWatch(w http.ResponseWriter, r *http.Request) {
	watching.Lock()
	s := watching.m[r.PathValue("id")]
	delete(watching.m, r.PathValue("id"))
	watching.Unlock()
	if s != nil {
		go s.stop()
	}
	writeJSON(w, map[string]string{"status": "stopped"})
}

// watchReaper ends sessions nobody has asked for in 45 s (a closed tab, a phone gone to sleep).
func (a *App) watchReaper(ctx context.Context) {
	_ = os.RemoveAll(filepath.Join(os.TempDir(), "livetvhomedvr-watch")) // left from a previous run
	t := time.NewTicker(10 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			watching.Lock()
			for id, s := range watching.m {
				delete(watching.m, id)
				go s.stop()
			}
			watching.Unlock()
			return
		case <-t.C:
		}
		watching.Lock()
		for id, s := range watching.m {
			s.mu.Lock()
			idle := time.Since(s.lastUsed) > 45*time.Second
			s.mu.Unlock()
			if idle {
				delete(watching.m, id)
				go s.stop()
			}
		}
		watching.Unlock()
	}
}
