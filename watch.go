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
	isHLS   bool
	headers string
}

// apiWatch: POST /api/watch {"channelId"} or {"recordingId", "start"} starts a session and answers
// {"id", "url"}; the page plays url (an HLS playlist).
func (a *App) apiWatch(w http.ResponseWriter, r *http.Request) {
	ff := ffmpegPath()
	if ff == "" {
		fail(w, 501, "this install has no ffmpeg, so it can't play in the browser")
		return
	}
	var req struct {
		ChannelID   string  `json:"channelId"`
		RecordingID string  `json:"recordingId"`
		Start       float64 `json:"start"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<12)).Decode(&req); err != nil {
		fail(w, 400, "send JSON: {\"channelId\"} or {\"recordingId\", \"start\"}")
		return
	}
	var in watchInput
	what := ""
	switch {
	case req.ChannelID != "":
		ch, _ := a.channel(req.ChannelID)
		if ch == nil {
			fail(w, 404, "no such channel")
			return
		}
		in.live = true
		what = ch.Number + " " + ch.Name
		if ch.HLS {
			in.url, in.isHLS, in.h264 = ch.Upstream, true, true // IPTV over HLS: almost always H.264
		} else {
			// Through the DVR's own live stream, so the tuner is shared with TVs and recordings.
			in.url = "http://" + a.loopback() + "/live/" + url.PathEscape(ch.ID)
			if a.apiKey != "" {
				in.headers = "X-Api-Key: " + a.apiKey + "\r\n"
			}
			in.h264 = !strings.HasPrefix(ch.Source, "hdhr") && !strings.HasPrefix(ch.Source, "hdhomerun") && probeH264(r.Context(), ff, ch.Upstream)
		}
	case req.RecordingID != "":
		rec, ok := a.recs.get(req.RecordingID)
		if !ok || rec.File == "" {
			fail(w, 404, "no such recording")
			return
		}
		in.url = filepath.Join(a.recDir, rec.File)
		in.seek = req.Start
		in.h264 = rec.Converted || probeH264(r.Context(), ff, in.url)
		what = strings.TrimSpace(rec.Title + " " + rec.Episode)
	default:
		fail(w, 400, "say which channel or recording")
		return
	}

	watching.Lock()
	if len(watching.m) >= maxWatchSessions {
		watching.Unlock()
		fail(w, 503, fmt.Sprintf("already playing in %d browsers: close one first", maxWatchSessions))
		return
	}
	id := randomID()
	dir := filepath.Join(os.TempDir(), "livetvhomedvr-watch", id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		watching.Unlock()
		fail(w, 500, err.Error())
		return
	}
	ctx, cancel := context.WithCancel(a.ctx)
	s := &watchSession{id: id, dir: dir, cancel: cancel, done: make(chan struct{}), lastUsed: time.Now()}
	watching.m[id] = s
	watching.Unlock()

	a.mu.RLock()
	gpu := a.settings.Convert == "gpu" && deviceExists("/dev/dri/renderD128")
	a.mu.RUnlock()
	go s.run(ctx, ff, in, gpu)
	ev("LIVE", "%s → browser (%s)", what, map[bool]string{true: "sound converted", false: "converted to H.264"}[in.h264])
	writeJSON(w, map[string]string{"id": id, "url": "/watch/" + id + "/index.m3u8"})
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
func probeH264(ctx context.Context, ff, src string) bool {
	c, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	b, _ := exec.CommandContext(c, ff, "-hide_banner", "-nostdin", "-t", "0.1", "-i", src).CombinedOutput()
	return h264Re.Match(b)
}

// watchArgs builds the ffmpeg command for a session.
func watchArgs(in watchInput, dir string, gpu bool) []string {
	args := []string{"-hide_banner", "-nostdin", "-loglevel", "error"}
	if in.headers != "" {
		args = append(args, "-headers", in.headers)
	}
	if !in.h264 && gpu {
		args = append(args, "-hwaccel", "vaapi", "-hwaccel_device", "/dev/dri/renderD128", "-hwaccel_output_format", "vaapi")
	}
	if in.seek > 0 {
		args = append(args, "-ss", strconv.FormatFloat(in.seek, 'f', 1, 64))
	}
	if in.live && !in.isHLS {
		args = append(args, "-fflags", "+genpts")
	}
	args = append(args, "-i", in.url, "-map", "0:v:0", "-map", "0:a:0?")
	switch {
	case in.h264:
		args = append(args, "-c:v", "copy")
	case gpu:
		args = append(args, "-vf", "deinterlace_vaapi=auto=1,scale_vaapi=w=-2:h=720", "-c:v", "h264_vaapi", "-qp", "24",
			"-force_key_frames", "expr:gte(t,n_forced*4)")
	default:
		args = append(args, "-vf", "yadif=deint=interlaced,scale=-2:720", "-c:v", "libx264", "-preset", "veryfast",
			"-crf", "23", "-force_key_frames", "expr:gte(t,n_forced*4)")
	}
	args = append(args, "-c:a", "aac", "-ac", "2", "-b:a", "160k", "-f", "hls", "-hls_time", "4",
		"-hls_segment_filename", filepath.Join(dir, "seg%05d.ts"))
	if in.live {
		args = append(args, "-hls_list_size", "12", "-hls_flags", "delete_segments+independent_segments")
	} else {
		args = append(args, "-hls_list_size", "0", "-hls_playlist_type", "event")
	}
	return append(args, filepath.Join(dir, "index.m3u8"))
}

func (s *watchSession) run(ctx context.Context, ff string, in watchInput, gpu bool) {
	defer close(s.done)
	cmd := exec.CommandContext(ctx, ff, watchArgs(in, s.dir, gpu)...)
	var errText strings.Builder
	cmd.Stderr = &limitedWriter{b: &errText, max: 4 << 10}
	err := cmd.Run()
	if err != nil && ctx.Err() == nil {
		s.mu.Lock()
		s.failure = strings.TrimSpace(errText.String())
		if s.failure == "" {
			s.failure = err.Error()
		}
		s.mu.Unlock()
		ev("WARN", "browser playback stopped: %s", s.failure)
	}
}

func (s *watchSession) touch() {
	s.mu.Lock()
	s.lastUsed = time.Now()
	s.mu.Unlock()
}

func (s *watchSession) stop() {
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
