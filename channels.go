package main

import (
	"context"
	"fmt"
	"log"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Channel is one channel, from any source.
type Channel struct {
	ID         string `json:"id"`     // stable: recordings refer to it
	Number     string `json:"number"` // what the remote shows: "4.1", "1003"
	Name       string `json:"name"`
	Logo       string `json:"logo,omitempty"`
	LogoImg    string `json:"logoImg,omitempty"` // the logo through the DVR (images.go), filled in as it is served
	Group      string `json:"group,omitempty"`
	HD         bool   `json:"hd,omitempty"`
	Favorite   bool   `json:"favorite,omitempty"` // marked a favorite in the HDHomeRun app (served: or in the DVR, myfavorites.go)
	HLS        bool   `json:"hls,omitempty"`      // the stream is an HLS playlist (/live/<id>.m3u8 passes it on)
	Source     string `json:"source"`             // Source.ID
	SourceName string `json:"sourceName"`
	Upstream   string `json:"-"` // where the stream really is
	guideKeys  []string
}

// Airing is one showing of a program on a channel.
type Airing struct {
	Start        int64    `json:"start"` // Unix seconds
	End          int64    `json:"end"`
	Title        string   `json:"title"`
	EpisodeTitle string   `json:"episodeTitle,omitempty"`
	Episode      string   `json:"episode,omitempty"` // "S02E05"
	Synopsis     string   `json:"synopsis,omitempty"`
	Image        string   `json:"image,omitempty"`
	Img          string   `json:"img,omitempty"` // the picture through the DVR (images.go), filled in as it is served
	SeriesID     string   `json:"seriesId,omitempty"`
	First        bool     `json:"first,omitempty"` // a new episode, not a rerun
	Categories   []string `json:"categories,omitempty"`
	Movie        bool     `json:"movie,omitempty"` // so the record menus say "movie" and offer no series
	Score        *Score   `json:"score,omitempty"` // a game's score, added as the guide is served (scores.go)
}

var movieCategory = regexp.MustCompile(`(?i)^(movies?|films?|feature films?|tv movies?)$`)

// isMovie: the guide calls it a movie (HDHomeRun: "Movies"; XMLTV: "Movie", "Film"…), or its
// Gracenote id is a movie's (MV…).
func isMovie(a Airing) bool {
	if strings.HasPrefix(a.SeriesID, "MV") {
		return true
	}
	for _, c := range a.Categories {
		if movieCategory.MatchString(strings.TrimSpace(c)) {
			return true
		}
	}
	return false
}

// The categories each IPTV source's playlist had on its last load (source id → categories).
var (
	categoriesMu       sync.Mutex
	categoriesBySource = map[string][]Category{}
)

// SourceStatus is how a source's last load went.
type SourceStatus struct {
	Channels int    `json:"channels"`
	Airings  int    `json:"airings"`
	Tuners   int    `json:"tunerCount"`
	Error    string `json:"error,omitempty"`
	LoadedAt int64  `json:"loadedAt,omitempty"`
}

const refreshEvery = 2 * time.Hour

func (a *App) refreshLoop(ctx context.Context) {
	for {
		a.reload(ctx)
		select {
		case <-ctx.Done():
			return
		case <-a.refresh:
		case <-time.After(refreshEvery):
		}
	}
}

// requestRefresh asks for a reload soon (several requests in a row become one reload).
func (a *App) requestRefresh() {
	select {
	case a.refresh <- struct{}{}:
	default:
	}
}

// reload reads every source again: channels first, then their guides.
func (a *App) reload(ctx context.Context) {
	t0 := time.Now()
	a.mu.RLock()
	auto := a.settings.AutoHDHomeRun
	a.mu.RUnlock()
	if auto {
		a.addFoundTuners(ctx)
	}
	a.mu.RLock()
	sources := append([]Source(nil), a.settings.Sources...)
	a.mu.RUnlock()

	var chans []*Channel
	guide := map[string][]Airing{}
	status := map[string]*SourceStatus{}
	taken := map[string]bool{}
	limits := map[string]int{}
	for _, s := range sources {
		st := &SourceStatus{}
		status[s.ID] = st
		var got []*Channel
		var g map[string][]Airing
		var tuners int
		var err error
		switch s.Kind {
		case "hdhomerun":
			got, g, tuners, err = loadHDHomeRun(ctx, s)
		case "m3u":
			var cats []Category
			got, g, cats, err = loadM3U(ctx, s, taken)
			if cats != nil {
				categoriesMu.Lock()
				categoriesBySource[s.ID] = cats
				categoriesMu.Unlock()
			}
			tuners = s.Tuners
		default:
			err = fmt.Errorf("unknown source type %q", s.Kind)
		}
		st.Tuners = tuners
		limits[s.ID] = tuners
		if err != nil {
			st.Error = err.Error()
			// The source down or unreachable is the provider's or the network's doing: shown in
			// the event log, but not reported as a bug.
			if unreachable(err) {
				evQuiet("WARN", "%s: %v", s.Name, err)
			} else {
				ev("WARN", "%s: %v", s.Name, err)
			}
		}
		if err != nil && len(got) == 0 {
			// Keep what this source had last time, so a short outage doesn't empty the channel list.
			a.mu.RLock()
			for _, c := range a.channels {
				if c.Source == s.ID && !taken[c.Number] {
					taken[c.Number] = true
					chans = append(chans, c)
					guide[c.ID] = a.guide[c.ID]
				}
			}
			a.mu.RUnlock()
			continue
		}
		for _, c := range got {
			if taken[c.Number] {
				continue // the same channel from a second tuner with the same lineup
			}
			taken[c.Number] = true
			chans = append(chans, c)
			if g != nil {
				guide[c.ID] = g[c.ID]
				st.Airings += len(g[c.ID])
			}
			st.Channels++
		}
		st.LoadedAt = time.Now().Unix()
		ev("GUIDE", "%s · %d channels, %d listings", s.Name, st.Channels, st.Airings)
	}
	sort.SliceStable(chans, func(i, j int) bool { return numberLess(chans[i].Number, chans[j].Number) })

	for _, list := range guide {
		for i := range list {
			list[i].Movie = isMovie(list[i])
		}
	}
	byID := make(map[string]*Channel, len(chans))
	for _, c := range chans {
		byID[c.ID] = c
	}
	a.mu.Lock()
	a.channels, a.byID, a.guide, a.srcStatus = chans, byID, guide, status
	a.mu.Unlock()
	a.tuners.setLimits(limits)
	log.Printf("Loaded %d channels from %d sources in %.1f s", len(chans), len(sources), time.Since(t0).Seconds())
	a.loaded.Store(true)
	// Look at the video of IPTV channels not checked yet (codecs.go).
	checkCodecsSoon()
	a.applyRules() // a new guide can hold new episodes for series rules
	a.reportConflicts()
}

// numberLess orders "4.1" < "4.10" < "5.1" < "1003": by each dotted part as a number.
func numberLess(a, b string) bool {
	pa, pb := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < len(pa) && i < len(pb); i++ {
		x, errX := strconv.Atoi(pa[i])
		y, errY := strconv.Atoi(pb[i])
		if errX == nil && errY == nil && x != y {
			return x < y
		}
		if errX != nil || errY != nil {
			if pa[i] != pb[i] {
				return pa[i] < pb[i]
			}
		}
	}
	return len(pa) < len(pb)
}

// channel returns a channel and its guide (nil if there's no such channel).
func (a *App) channel(id string) (*Channel, []Airing) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.byID[id], a.guide[id]
}

// airingAt is the airing on a channel at a time, if the guide has one.
func airingAt(list []Airing, t int64) *Airing {
	for i := range list {
		if list[i].Start <= t && t < list[i].End {
			return &list[i]
		}
	}
	return nil
}
