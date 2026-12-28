package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// Recording is one recording: scheduled, in progress, or in the library.
type Recording struct {
	ID            string   `json:"id"`
	ChannelID     string   `json:"channelId"`
	ChannelNumber string   `json:"channelNumber"`
	ChannelName   string   `json:"channelName"`
	Title         string   `json:"title"`
	EpisodeTitle  string   `json:"episodeTitle,omitempty"`
	Episode       string   `json:"episode,omitempty"`
	Synopsis      string   `json:"synopsis,omitempty"`
	Image         string   `json:"image,omitempty"`
	SeriesID      string   `json:"seriesId,omitempty"`
	Categories    []string `json:"categories,omitempty"`
	First         bool     `json:"first,omitempty"`
	Start         int64    `json:"start"` // the show's own times (Unix seconds)
	End           int64    `json:"end"`
	PadBefore     int      `json:"padBefore"` // seconds recorded before and after it
	PadAfter      int      `json:"padAfter"`
	RuleID        string   `json:"ruleId,omitempty"` // the series rule that scheduled it
	// After recording (post.go): commercial breaks as [start, end] seconds into the file, and
	// whether it's been converted to H.264. Post says what's being done to it right now.
	Commercials        [][2]float64 `json:"commercials,omitempty"`
	CommercialsChecked bool         `json:"commercialsChecked,omitempty"`
	CommercialsVersion int          `json:"commercialsVersion,omitempty"` // which detector looked (see commercialsVersion)
	Converted          bool         `json:"converted,omitempty"`
	AlreadyH264        bool         `json:"alreadyH264,omitempty"` // nothing to convert (IPTV is usually H.264 already)
	Post               string       `json:"post,omitempty"`

	Status string `json:"status"` // scheduled · recording · done · failed
	Error  string `json:"error,omitempty"`
	File   string `json:"file,omitempty"` // inside the recordings folder
	Bytes  int64  `json:"bytes"`
	Gaps   int    `json:"gaps,omitempty"` // times the stream broke off and was picked up again

	// HLS recordings: which clip each part of the file came from (see clips.go), so the provider's
	// stitched-in ads (Pluto's) are known exactly. Cut: the ads have been cut out of the file.
	Clips    []ClipRun `json:"clips,omitempty"`
	Cut      bool      `json:"cut,omitempty"`
	// Restamped: the timestamps of Pluto's joined pieces (cut or not) were rewritten to run straight through (see restampTS).
	Restamped bool    `json:"restamped,omitempty"`
	Duration  float64 `json:"duration,omitempty"` // the file's length in seconds, once it's known to differ from the guide's

	// The video's frame rate (0 if ffmpeg couldn't tell), so a player can switch the TV's refresh
	// rate before the picture starts rather than a few seconds in.
	FrameRate        float64 `json:"frameRate,omitempty"`
	FrameRateChecked bool    `json:"frameRateChecked,omitempty"`

	Position int64 `json:"position,omitempty"` // where playback stopped (seconds)
	Watched  bool  `json:"watched,omitempty"`
	Created  int64 `json:"created"`

	// Worked out when the list is asked for, never saved: it won't get a tuner (see conflicts).
	Conflict *Conflict `json:"conflict,omitempty"`
}

func (r *Recording) from() int64  { return r.Start - int64(r.PadBefore) }
func (r *Recording) until() int64 { return r.End + int64(r.PadAfter) }

// RecStore keeps the list in <config>/recordings.json.
type RecStore struct {
	path  string
	mu    sync.Mutex
	items map[string]*Recording
	dirty bool
}

func newRecStore(path string) *RecStore { return &RecStore{path: path, items: map[string]*Recording{}} }

func (s *RecStore) load() error {
	var list []*Recording
	if err := loadJSON(s.path, &list); err != nil {
		return err
	}
	for _, r := range list {
		if r.Status == "recording" { // the server stopped part-way: carry on if there's time left
			r.Status = "scheduled"
		}
		s.items[r.ID] = r
	}
	return nil
}

func (s *RecStore) save() {
	s.mu.Lock()
	list := make([]*Recording, 0, len(s.items))
	for _, r := range s.items {
		c := *r
		list = append(list, &c)
	}
	s.dirty = false
	s.mu.Unlock()
	sort.Slice(list, func(i, j int) bool { return list[i].Start < list[j].Start })
	if err := saveJSON(s.path, list); err != nil {
		log.Printf("Can't save the recordings list: %v", err)
	}
}

// update changes a recording under the lock; mark it saved soon.
func (s *RecStore) update(id string, f func(r *Recording)) {
	s.mu.Lock()
	if r := s.items[id]; r != nil {
		f(r)
		s.dirty = true
	}
	s.mu.Unlock()
}

func (s *RecStore) get(id string) (Recording, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[id]
	if !ok {
		return Recording{}, false
	}
	return *r, true
}

func (s *RecStore) all() []Recording {
	s.mu.Lock()
	out := make([]Recording, 0, len(s.items))
	for _, r := range s.items {
		out = append(out, *r)
	}
	s.mu.Unlock()
	sort.Slice(out, func(i, j int) bool {
		if out[i].Start != out[j].Start {
			return out[i].Start < out[j].Start
		}
		if out[i].Created != out[j].Created { // scheduled first, started (and given a tuner) first
			return out[i].Created < out[j].Created
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func newID() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// schedule adds a recording of what's on a channel at a time (the guide's airing when there is one,
// otherwise start–end with the given title). Asking twice for the same show returns the first one.
func (a *App) schedule(channelID string, start, end int64, title string) (Recording, error) {
	ch, guide := a.channel(channelID)
	if ch == nil {
		return Recording{}, errors.New("no such channel")
	}
	var r *Recording
	if ai := airingAt(guide, start); ai != nil && (end == 0 || ai.Start == start) {
		r = a.recordingFor(ch, *ai)
	} else {
		if end <= start {
			return Recording{}, errors.New("nothing in the guide then: give an end time and a title")
		}
		r = a.recordingFor(ch, Airing{Title: firstNonEmpty(title, ch.Name), Start: start, End: end})
	}
	if r.End < time.Now().Unix() {
		return Recording{}, errors.New("that show has already ended")
	}
	got, isNew := a.add(r)
	if isNew {
		a.recs.save()
	}
	return got, nil
}

// recordingFor is a scheduled recording of one airing, with the padding from settings.
func (a *App) recordingFor(ch *Channel, ai Airing) *Recording {
	r := &Recording{ID: newID(), ChannelID: ch.ID, ChannelNumber: ch.Number, ChannelName: ch.Name, Created: time.Now().Unix(),
		Title: ai.Title, EpisodeTitle: ai.EpisodeTitle, Episode: ai.Episode, Synopsis: ai.Synopsis, Image: ai.Image,
		SeriesID: ai.SeriesID, Categories: ai.Categories, First: ai.First, Start: ai.Start, End: ai.End, Status: "scheduled"}
	a.mu.RLock()
	r.PadBefore, r.PadAfter = a.settings.PadBeforeSec, padAfterFor(a.settings, ai.Categories)
	a.mu.RUnlock()
	return r
}

// add puts a recording on the list, unless that airing is already on it (then it returns that one).
func (a *App) add(r *Recording) (Recording, bool) {
	a.recs.mu.Lock()
	for _, x := range a.recs.items {
		if x.ChannelID == r.ChannelID && x.Start == r.Start && x.Status != "failed" {
			a.recs.mu.Unlock()
			return *x, false
		}
	}
	a.recs.items[r.ID] = r
	a.recs.mu.Unlock()
	ev("SCHED", "%s %s on %s %s at %s", r.Title, r.Episode, r.ChannelNumber, r.ChannelName, time.Unix(r.Start, 0).Format("Mon 3:04 PM"))
	return *r, true
}

// ---- running recordings ----

var running = struct {
	sync.Mutex
	cancel map[string]context.CancelFunc
	wg     sync.WaitGroup
}{cancel: map[string]context.CancelFunc{}}

func (a *App) schedulerLoop(ctx context.Context) {
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	lastSave := time.Now()
	lastClean := time.Time{}
	for {
		a.tick()
		if time.Since(lastClean) > time.Minute {
			a.cleanup()
			lastClean = time.Now()
		}
		if a.recs.isDirty() && time.Since(lastSave) > 15*time.Second {
			a.recs.save()
			lastSave = time.Now()
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (a *App) tick() {
	// At startup, wait (up to a minute) for the channel list, so a recording that's due doesn't
	// start before its channel is known.
	if !a.loaded.Load() && time.Since(a.started) < time.Minute {
		return
	}
	now := time.Now().Unix()
	for _, r := range a.recs.all() {
		if r.Status != "scheduled" {
			continue
		}
		switch {
		case now >= r.until():
			a.recs.update(r.ID, func(x *Recording) {
				if x.Bytes > 0 {
					x.Status = "done"
				} else {
					x.Status, x.Error = "failed", "missed: the server wasn't running at the time"
				}
			})
		case now >= r.from():
			a.startRecording(r.ID)
		}
	}
}

func (a *App) startRecording(id string) {
	r, ok := a.recs.get(id)
	if !ok {
		return
	}
	running.Lock()
	if _, busy := running.cancel[id]; busy {
		running.Unlock()
		return
	}
	ctx, cancel := context.WithDeadline(a.ctx, time.Unix(r.until(), 0))
	running.cancel[id] = cancel
	running.wg.Add(1)
	running.Unlock()

	if r.File == "" {
		r.File = recordingFile(r)
	}
	a.recs.update(id, func(x *Recording) { x.Status, x.File, x.Error = "recording", r.File, "" })
	a.recs.save()
	ev("REC", "start %s %s on %s · until %s", r.Title, r.Episode, r.ChannelNumber, time.Unix(r.until(), 0).Format("3:04 PM"))
	go func() {
		defer crashReport()
		defer running.wg.Done()
		defer func() {
			running.Lock()
			delete(running.cancel, id)
			running.Unlock()
			cancel()
		}()
		a.record(ctx, r)
	}()
}

func (a *App) record(ctx context.Context, r Recording) {
	path := filepath.Join(a.recDir, r.File)
	var f *os.File
	err := os.MkdirAll(filepath.Dir(path), 0o755)
	if err == nil {
		f, err = os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	}
	if err != nil {
		a.recs.update(r.ID, func(x *Recording) { x.Status, x.Error = "failed", "can't write the file: "+err.Error() })
		ev("WARN", "%s: can't write %s: %v", r.Title, path, err)
		return
	}
	defer f.Close()

	problem := ""
	note := func(msg string) {
		if msg != problem {
			ev("WARN", "%s: %s", r.Title, msg)
			problem = msg
		}
		a.recs.update(r.ID, func(x *Recording) { x.Error = msg })
	}
	started := false
	for ctx.Err() == nil {
		ch, _ := a.channel(r.ChannelID)
		if ch == nil {
			note("channel " + r.ChannelNumber + " isn't in the channel list right now")
			sleepCtx(ctx, 15*time.Second)
			continue
		}
		// On the channel's shared stream: a TV already watching it costs no extra tuner.
		s, h, jerr := a.join(ch, "record", strings.TrimSpace(r.Title+" "+r.Episode))
		if jerr != nil {
			if a.tuners.preemptLive(ch.Source) {
				note("took a tuner from a TV that was watching live")
				sleepCtx(ctx, time.Second)
				continue
			}
			note("no tuner free (all in use by other recordings)")
			sleepCtx(ctx, 10*time.Second)
			continue
		}
		if started {
			a.recs.update(r.ID, func(x *Recording) { x.Gaps++ })
		}
		started = true
		fileBase := int64(0) // where this stretch begins in the file
		if st, serr := f.Stat(); serr == nil {
			fileBase = st.Size()
		}
		err := drain(ctx, s, h, func(b []byte) error {
			if _, err := f.Write(b); err != nil {
				return err
			}
			n := int64(len(b))
			a.recs.update(r.ID, func(x *Recording) {
				x.Bytes += n
				if x.Error != "" {
					x.Error = ""
				}
			})
			problem = ""
			return nil
		})
		h.leave(s)
		if marks := h.marksFrom(s.from); len(marks) > 0 { // which clip each part of it came from
			a.recs.update(r.ID, func(x *Recording) { x.Clips = addClipRuns(x.Clips, marks, s.from, fileBase) })
		}
		if err == nil {
			err = errors.New("stopped")
		}
		if ctx.Err() != nil {
			break
		}
		note("stream stopped (" + err.Error() + "), picking it up again")
		sleepCtx(ctx, 3*time.Second)
	}

	stoppedEarly := errors.Is(ctx.Err(), context.Canceled)
	a.recs.update(r.ID, func(x *Recording) {
		switch {
		case x.Bytes == 0:
			x.Status = "failed"
			if x.Error == "" {
				x.Error = "nothing was recorded"
			}
		case stoppedEarly:
			x.Status, x.Error = "done", "stopped early"
		default:
			x.Status = "done"
			x.Error = ""
		}
	})
	a.recs.save()
	got, _ := a.recs.get(r.ID)
	if got.Status == "done" { // "episodes I don't have" now counts this one, even if it's deleted later
		a.rules.remember(episodeKey(got.Title, got.Episode, got.EpisodeTitle))
		defer a.cleanup() // a series that keeps only its newest episodes
		a.queuePost(got.ID)
		go func() { defer crashReport(); a.fetchPoster(a.ctx, got) }()
	}
	kind := "DONE"
	if got.Status != "done" {
		kind = "WARN"
	}
	ev(kind, "%s %s · %s · %.1f GB · %d gaps", r.Title, r.Episode, got.Status, float64(got.Bytes)/1e9, got.Gaps)
}

func (a *App) stopRecording(id string) {
	running.Lock()
	c := running.cancel[id]
	running.Unlock()
	if c != nil {
		c()
	}
}

// stopAllRecordings ends every recording cleanly (on shutdown); they carry on when the server
// starts again, if their show is still on.
func (a *App) stopAllRecordings() {
	running.Lock()
	ids := make([]string, 0, len(running.cancel))
	for id, c := range running.cancel {
		ids = append(ids, id)
		c()
	}
	running.Unlock()
	done := make(chan struct{})
	go func() { running.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
	}
	for _, id := range ids { // still on the clock: pick it up on the next start
		a.recs.update(id, func(x *Recording) {
			if time.Now().Unix() < x.until() {
				x.Status = "scheduled"
			}
		})
	}
}

func sleepCtx(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

// streamClient opens tuner and IPTV streams: no overall time limit (they run for hours), but a
// stream that doesn't start within 15 s, or stops sending for 20 s, counts as broken.
var streamClient = &http.Client{Transport: &http.Transport{
	Proxy:                 http.ProxyFromEnvironment,
	ResponseHeaderTimeout: 15 * time.Second,
	IdleConnTimeout:       30 * time.Second,
}}

const stallTimeout = 20 * time.Second

// copyStream copies a live stream into w until ctx ends or the stream breaks. onBytes is told
// about each chunk written.
func copyStream(ctx context.Context, upstream string, w io.Writer, onBytes func(int64)) error {
	sctx, cancel := context.WithCancel(ctx)
	defer cancel()
	req, err := http.NewRequestWithContext(sctx, "GET", upstream, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "LiveTVHomeDVR/"+version)
	resp, err := streamClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		if resp.StatusCode == 503 {
			return errors.New("the tuner says it's busy (HTTP 503): another device may be using it directly")
		}
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	// An HLS playlist (most IPTV): follow it and write its segments one after another.
	br := bufio.NewReaderSize(resp.Body, 64<<10)
	head, _ := br.Peek(16)
	if isHLS(resp.Request.URL, resp.Header.Get("Content-Type"), head) {
		body, err := io.ReadAll(io.LimitReader(br, 4<<20))
		if err != nil {
			return err
		}
		return copyHLS(ctx, string(body), resp.Request.URL, w, onBytes)
	}
	stalled := time.AfterFunc(stallTimeout, cancel)
	defer stalled.Stop()
	buf := make([]byte, 188*1024) // whole MPEG-TS packets
	for {
		n, rerr := br.Read(buf)
		if n > 0 {
			stalled.Reset(stallTimeout)
			if _, werr := w.Write(buf[:n]); werr != nil {
				return werr
			}
			if onBytes != nil {
				onBytes(int64(n))
			}
		}
		if rerr != nil {
			if ctx.Err() == nil && sctx.Err() != nil {
				return errors.New("no data for 20 s")
			}
			if rerr == io.EOF {
				return errors.New("the stream ended")
			}
			return rerr
		}
	}
}

var unsafeChars = regexp.MustCompile(`[<>:"/\\|?*\x00-\x1f]`)

func safeName(s string) string {
	s = strings.TrimSpace(unsafeChars.ReplaceAllString(s, ""))
	s = strings.Trim(s, ". ")
	if s == "" {
		return "Recording"
	}
	if len(s) > 80 {
		s = strings.TrimSpace(s[:80])
	}
	return s
}

// recordingFile names the file the way media servers expect:
// "Show/Show - S02E05 - Episode title (2026-11-30 2000).ts".
func recordingFile(r Recording) string {
	show := safeName(r.Title)
	name := show
	if r.Episode != "" {
		name += " - " + r.Episode
	}
	if r.EpisodeTitle != "" {
		name += " - " + safeName(r.EpisodeTitle)
	}
	name += " (" + time.Unix(r.Start, 0).Format("2006-01-02 1504") + ").ts"
	return filepath.Join(kindFolder(r), show, name)
}
