package main

import (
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

	Status string `json:"status"` // scheduled · recording · done · failed
	Error  string `json:"error,omitempty"`
	File   string `json:"file,omitempty"` // inside the recordings folder
	Bytes  int64  `json:"bytes"`
	Gaps   int    `json:"gaps,omitempty"` // times the stream broke off and was picked up again

	Position int64 `json:"position,omitempty"` // where playback stopped (seconds)
	Watched  bool  `json:"watched,omitempty"`
	Created  int64 `json:"created"`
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
	sort.Slice(out, func(i, j int) bool { return out[i].Start < out[j].Start })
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
	r := &Recording{ID: newID(), ChannelID: ch.ID, ChannelNumber: ch.Number, ChannelName: ch.Name, Created: time.Now().Unix()}
	if ai := airingAt(guide, start); ai != nil && (end == 0 || ai.Start == start) {
		r.Title, r.EpisodeTitle, r.Episode, r.Synopsis = ai.Title, ai.EpisodeTitle, ai.Episode, ai.Synopsis
		r.Image, r.SeriesID, r.Categories, r.First = ai.Image, ai.SeriesID, ai.Categories, ai.First
		r.Start, r.End = ai.Start, ai.End
	} else {
		if end <= start {
			return Recording{}, errors.New("nothing in the guide then: give an end time and a title")
		}
		r.Title, r.Start, r.End = firstNonEmpty(title, ch.Name), start, end
	}
	if r.End < time.Now().Unix() {
		return Recording{}, errors.New("that show has already ended")
	}
	a.mu.RLock()
	r.PadBefore, r.PadAfter = a.settings.PadBeforeSec, a.settings.PadAfterSec
	a.mu.RUnlock()
	r.Status = "scheduled"

	a.recs.mu.Lock()
	for _, x := range a.recs.items {
		if x.ChannelID == r.ChannelID && x.Start == r.Start && x.Status != "failed" {
			a.recs.mu.Unlock()
			return *x, nil
		}
	}
	a.recs.items[r.ID] = r
	a.recs.mu.Unlock()
	a.recs.save()
	log.Printf("Scheduled %s on %s %s at %s", r.Title, ch.Number, ch.Name, time.Unix(r.Start, 0).Format("Mon 15:04"))
	return *r, nil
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
	for {
		a.tick()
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
	log.Printf("Recording %s (%s) on %s until %s", r.Title, r.Episode, r.ChannelNumber, time.Unix(r.until(), 0).Format("15:04"))
	go func() {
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
		log.Printf("%s: can't write %s: %v", r.Title, path, err)
		return
	}
	defer f.Close()

	problem := ""
	note := func(msg string) {
		if msg != problem {
			log.Printf("%s: %s", r.Title, msg)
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
		lease := a.tuners.acquire(ch.Source, "record", r.Title, nil)
		if lease == nil {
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
		err := copyStream(ctx, ch.Upstream, f, func(n int64) {
			a.recs.update(r.ID, func(x *Recording) {
				x.Bytes += n
				if x.Error != "" {
					x.Error = ""
				}
			})
			problem = ""
		})
		a.tuners.release(lease)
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
	log.Printf("Finished %s: %s, %d MB, %d gaps", r.Title, got.Status, got.Bytes>>20, got.Gaps)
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
	stalled := time.AfterFunc(stallTimeout, cancel)
	defer stalled.Stop()
	buf := make([]byte, 188*1024) // whole MPEG-TS packets
	for {
		n, rerr := resp.Body.Read(buf)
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
	return filepath.Join(show, name)
}
