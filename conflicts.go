package main

import (
	"errors"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ---- Extra time after sports ----

// sportsCategory: the guide calls it a sports event. HDHomeRun's guide says "Sports"; XMLTV guides
// say "Sports event" (and "Sports talk" / "Sports non-event" for shows about sports, which don't run
// over, so they get no extra time).
var sportsCategory = regexp.MustCompile(`(?i)^(sports?|sports? events?|sporting events?)$`)

func isSportsEvent(categories []string) bool {
	for _, c := range categories {
		if sportsCategory.MatchString(strings.TrimSpace(c)) {
			return true
		}
	}
	return false
}

// padAfterFor is how late a recording runs: the usual padding, plus the extra time for a game.
func padAfterFor(s Settings, categories []string) int {
	if isSportsEvent(categories) {
		return s.PadAfterSec + s.SportsPadAfterSec
	}
	return s.PadAfterSec
}

// ---- Conflicts: more recordings at once than a source has tuners ----

// Conflict says why a scheduled recording won't get a tuner, and a later airing of the same
// episode that would.
type Conflict struct {
	With        []string `json:"with"`   // the recordings holding the tuners: "Title (4.1)"
	Tuners      int      `json:"tuners"` // how many the source has
	Alternative *Alt     `json:"alternative,omitempty"`
	// The same episode is already set to record at another time (then this one isn't needed).
	Also *Alt `json:"also,omitempty"`
}

// Alt is another airing of the same episode.
type Alt struct {
	ChannelID     string `json:"channelId"`
	ChannelNumber string `json:"channelNumber"`
	ChannelName   string `json:"channelName"`
	Start         int64  `json:"start"`
	End           int64  `json:"end"`
}

// span is a recording (or a candidate airing) as a tuner sees it.
type span struct {
	id, channel, source string
	from, until         int64
	created             int64 // when it was scheduled: of two starting together, the earlier one gets the tuner
	label               string
}

// conflicts finds the scheduled recordings that won't get a tuner. Recordings take tuners in the
// order they start (padding included), as they do when they run: a recording that starts while
// all of its source's tuners are held by other recordings fails. Recordings of the same channel
// share one tuner.
func (a *App) conflicts() map[string]*Conflict {
	now := time.Now().Unix()
	a.mu.RLock()
	byID, guide := a.byID, a.guide
	a.mu.RUnlock()
	spans := a.activeSpans(byID, now, "")
	out := map[string]*Conflict{}
	held := map[string][]span{} // per source: recordings that got a tuner, in start order
	for _, s := range spans {
		lim := a.tuners.limit(s.source)
		if lim <= 0 {
			continue // no limit
		}
		using := map[string]string{} // channel → the recording holding its tuner at s.from
		for _, h := range held[s.source] {
			if h.from <= s.from && s.from < h.until && h.channel != s.channel {
				if _, ok := using[h.channel]; !ok {
					using[h.channel] = h.label
				}
			}
		}
		if len(using) < lim {
			held[s.source] = append(held[s.source], s)
			continue
		}
		c := &Conflict{Tuners: lim}
		for _, l := range using {
			c.With = append(c.With, l)
		}
		sort.Strings(c.With)
		out[s.id] = c
	}
	if len(out) == 0 {
		return out
	}
	recs := a.recs.all()
	for id, c := range out {
		for _, r := range recs {
			if r.ID != id {
				continue
			}
			// Already recording this episode at another time that gets a tuner: nothing to move.
			if key := episodeKey(r.Title, r.Episode, r.EpisodeTitle); key != "" {
				for _, o := range recs {
					if o.ID != r.ID && out[o.ID] == nil && (o.Status == "scheduled" || o.Status == "recording") &&
						episodeKey(o.Title, o.Episode, o.EpisodeTitle) == key {
						c.Also = &Alt{ChannelID: o.ChannelID, ChannelNumber: o.ChannelNumber, ChannelName: o.ChannelName, Start: o.Start, End: o.End}
						break
					}
				}
			}
			if c.Also == nil {
				c.Alternative = a.alternative(r, byID, guide, now)
			}
			break
		}
	}
	return out
}

// activeSpans: the recordings that will need a tuner (scheduled, or recording now), sorted by
// start; leaving out one id ("" leaves none out).
func (a *App) activeSpans(byID map[string]*Channel, now int64, skip string) []span {
	var spans []span
	for _, r := range a.recs.all() {
		if (r.Status != "scheduled" && r.Status != "recording") || r.until() <= now || r.ID == skip {
			continue
		}
		ch := byID[r.ChannelID]
		if ch == nil {
			continue
		}
		spans = append(spans, span{r.ID, r.ChannelID, ch.Source, r.from(), r.until(), r.Created, r.Title + " (" + r.ChannelNumber + ")"})
	}
	sort.SliceStable(spans, func(i, j int) bool {
		if spans[i].from != spans[j].from {
			return spans[i].from < spans[j].from
		}
		if spans[i].created != spans[j].created {
			return spans[i].created < spans[j].created
		}
		return spans[i].id < spans[j].id
	})
	return spans
}

// fits: a recording of this channel over [from, until) would get a tuner, alongside the
// recordings already scheduled (leaving out skip).
func (a *App) fits(byID map[string]*Channel, ch *Channel, from, until int64, skip string) bool {
	lim := a.tuners.limit(ch.Source)
	if lim <= 0 {
		return true
	}
	others := []span{}
	for _, s := range a.activeSpans(byID, time.Now().Unix(), skip) {
		if s.source == ch.Source && s.from < until && from < s.until {
			others = append(others, s)
		}
	}
	// Check at its start and at each other recording's start while it runs.
	points := []int64{from}
	for _, s := range others {
		if s.from > from && s.from < until {
			points = append(points, s.from)
		}
	}
	for _, t := range points {
		used := map[string]bool{ch.ID: true}
		for _, s := range others {
			if s.from <= t && t < s.until {
				used[s.channel] = true
			}
		}
		if len(used) > lim {
			return false
		}
	}
	return true
}

// alternative is the earliest later airing of the same episode (any channel) that would get a
// tuner, or nil. Shows without an episode number or title (news, games) have none.
func (a *App) alternative(r Recording, byID map[string]*Channel, guide map[string][]Airing, now int64) *Alt {
	key := episodeKey(r.Title, r.Episode, r.EpisodeTitle)
	if key == "" {
		return nil
	}
	a.mu.RLock()
	s := a.settings
	a.mu.RUnlock()
	var best *Alt
	for chID, list := range guide {
		ch := byID[chID]
		if ch == nil {
			continue
		}
		for _, ai := range list {
			if ai.Start <= now || (chID == r.ChannelID && ai.Start == r.Start) || (best != nil && ai.Start >= best.Start) {
				continue
			}
			if episodeKey(ai.Title, ai.Episode, ai.EpisodeTitle) != key {
				continue
			}
			from, until := ai.Start-int64(s.PadBeforeSec), ai.End+int64(padAfterFor(s, ai.Categories))
			if a.fits(byID, ch, from, until, r.ID) {
				best = &Alt{ChannelID: ch.ID, ChannelNumber: ch.Number, ChannelName: ch.Name, Start: ai.Start, End: ai.End}
			}
		}
	}
	return best
}

// withConflicts marks the recordings that won't get a tuner.
func (a *App) withConflicts(list []Recording) []Recording {
	cs := a.conflicts()
	for i := range list {
		list[i].Conflict = cs[list[i].ID]
	}
	return list
}

// reportConflicts logs recordings that newly won't get a tuner (once each).
func (a *App) reportConflicts() {
	cs := a.conflicts()
	conflictsMu.Lock()
	defer conflictsMu.Unlock()
	seen := map[string]bool{}
	for id, c := range cs {
		seen[id] = true
		if conflictsTold[id] {
			continue
		}
		conflictsTold[id] = true
		r, ok := a.recs.get(id)
		if !ok {
			continue
		}
		alt := "no later airing found"
		if c.Also != nil {
			alt = "it's already set to record " + time.Unix(c.Also.Start, 0).Format("Mon 3:04 PM") + " on " + c.Also.ChannelNumber
		} else if c.Alternative != nil {
			alt = "it airs again " + time.Unix(c.Alternative.Start, 0).Format("Mon 3:04 PM") + " on " + c.Alternative.ChannelNumber
		}
		busy := "all " + strconv.Itoa(c.Tuners) + " busy"
		switch c.Tuners {
		case 1:
			busy = "it's busy"
		case 2:
			busy = "both busy"
		}
		ev("SCHED", "conflict: %s at %s won't get a tuner (%s with %s) · %s", r.Title,
			time.Unix(r.Start, 0).Format("Mon 3:04 PM"), busy, strings.Join(c.With, ", "), alt)
	}
	for id := range conflictsTold {
		if !seen[id] {
			delete(conflictsTold, id)
		}
	}
}

var conflictsTold = map[string]bool{}
var conflictsMu sync.Mutex

// moveToAlternative records the later airing a conflict suggests instead, and cancels this one
// (so a series rule doesn't schedule it again).
func (a *App) moveToAlternative(id string) (Recording, error) {
	r, ok := a.recs.get(id)
	if !ok || r.Status != "scheduled" {
		return Recording{}, errors.New("no such scheduled recording")
	}
	c := a.conflicts()[id]
	if c == nil {
		return Recording{}, errors.New("it isn't in a conflict")
	}
	if c.Alternative == nil {
		return Recording{}, errors.New("no later airing of it would get a tuner")
	}
	got, err := a.schedule(c.Alternative.ChannelID, c.Alternative.Start, 0, "")
	if err != nil {
		return Recording{}, err
	}
	if r.RuleID != "" {
		a.recs.mu.Lock()
		if x := a.recs.items[got.ID]; x != nil && x.RuleID == "" {
			x.RuleID = r.RuleID
		}
		a.recs.mu.Unlock()
	}
	a.rules.skip(r.ChannelID, r.Start)
	a.recs.mu.Lock()
	delete(a.recs.items, id)
	a.recs.mu.Unlock()
	a.recs.save()
	ev("SCHED", "%s moved to %s on %s %s (the first airing had no free tuner)", r.Title,
		time.Unix(got.Start, 0).Format("Mon 3:04 PM"), got.ChannelNumber, got.ChannelName)
	got, _ = a.recs.get(got.ID)
	return got, nil
}
