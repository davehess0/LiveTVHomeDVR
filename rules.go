package main

import (
	"errors"
	"log"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Rule records a series: every new episode, or every episode not already recorded.
type Rule struct {
	ID            string `json:"id"`
	Title         string `json:"title"`
	SeriesID      string `json:"seriesId,omitempty"`
	Mode          string `json:"mode"`                // "new": first airings only · "all": any episode not recorded yet
	ChannelID     string `json:"channelId,omitempty"` // "" = on any channel
	ChannelNumber string `json:"channelNumber,omitempty"`
	ChannelName   string `json:"channelName,omitempty"`
	Created       int64  `json:"created"`
	KeepLast      int    `json:"keepLast,omitempty"` // keep only the newest N recorded episodes (0 = all)
}

// RuleStore keeps the rules, plus what's been recorded before (so "episodes I don't have" still
// knows about ones since deleted) and airings someone cancelled (so a rule doesn't put them back).
// Saved in <config>/rules.json.
type RuleStore struct {
	path string
	mu   sync.Mutex
	data struct {
		Rules    []Rule           `json:"rules"`
		Recorded map[string]int64 `json:"recorded"` // episode key → when it was recorded
		Skipped  map[string]int64 `json:"skipped"`  // channel id + start → when it was cancelled
	}
}

func newRuleStore(path string) *RuleStore {
	s := &RuleStore{path: path}
	s.data.Recorded = map[string]int64{}
	s.data.Skipped = map[string]int64{}
	return s
}

func (s *RuleStore) load() error {
	if err := loadJSON(s.path, &s.data); err != nil {
		return err
	}
	if s.data.Recorded == nil {
		s.data.Recorded = map[string]int64{}
	}
	if s.data.Skipped == nil {
		s.data.Skipped = map[string]int64{}
	}
	return nil
}

func (s *RuleStore) save() {
	s.mu.Lock()
	// A cancelled airing only matters until it's over.
	cutoff := time.Now().Add(-30 * 24 * time.Hour).Unix()
	for k, t := range s.data.Skipped {
		if t < cutoff {
			delete(s.data.Skipped, k)
		}
	}
	err := saveJSON(s.path, s.data)
	s.mu.Unlock()
	if err != nil {
		log.Printf("Can't save the series rules: %v", err)
	}
}

func (s *RuleStore) list() []Rule {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Rule{}, s.data.Rules...) // [] rather than null when there are none
}

func (s *RuleStore) remember(key string) {
	if key == "" {
		return
	}
	s.mu.Lock()
	s.data.Recorded[key] = time.Now().Unix()
	s.mu.Unlock()
	s.save()
}

func (s *RuleStore) skip(channelID string, start int64) {
	s.mu.Lock()
	s.data.Skipped[airingKey(channelID, start)] = time.Now().Unix()
	s.mu.Unlock()
	s.save()
}

func airingKey(channelID string, start int64) string {
	return channelID + "@" + strconv.FormatInt(start, 10)
}

// episodeKey tells episodes of a show apart: by season and episode, else by episode title. Shows
// without either (news, sports) give "", and each airing counts as its own episode.
// It goes by the show's title, not the guide's series id, so the same episode from an antenna
// guide and an IPTV guide is still one episode.
func episodeKey(title, episode, episodeTitle string) string {
	show := strings.ToLower(strings.TrimSpace(title))
	switch {
	case show == "":
		return ""
	case episode != "":
		return show + "|" + strings.ToUpper(strings.TrimSpace(episode))
	case strings.TrimSpace(episodeTitle) != "":
		return show + "|t:" + strings.ToLower(strings.TrimSpace(episodeTitle))
	}
	return ""
}

func (r Rule) matches(ch *Channel, a Airing) bool {
	if r.ChannelID != "" && r.ChannelID != ch.ID {
		return false
	}
	if !(r.SeriesID != "" && r.SeriesID == a.SeriesID) && !strings.EqualFold(strings.TrimSpace(r.Title), strings.TrimSpace(a.Title)) {
		return false
	}
	return r.Mode != "new" || a.First
}

// addRule makes a series rule from the show on a channel at a time. Asking again for the same show,
// channel choice and mode returns the rule already there.
func (a *App) addRule(channelID string, start int64, mode string, anyChannel bool) (Rule, error) {
	if mode != "new" && mode != "all" {
		return Rule{}, errors.New(`mode must be "new" or "all"`)
	}
	ch, guide := a.channel(channelID)
	if ch == nil {
		return Rule{}, errors.New("no such channel")
	}
	ai := airingAt(guide, start)
	if ai == nil {
		return Rule{}, errors.New("nothing in the guide on that channel then")
	}
	r := Rule{ID: newID(), Title: ai.Title, SeriesID: ai.SeriesID, Mode: mode, Created: time.Now().Unix()}
	if !anyChannel {
		r.ChannelID, r.ChannelNumber, r.ChannelName = ch.ID, ch.Number, ch.Name
	}
	a.rules.mu.Lock()
	for _, x := range a.rules.data.Rules {
		if strings.EqualFold(x.Title, r.Title) && x.ChannelID == r.ChannelID && x.Mode == r.Mode {
			a.rules.mu.Unlock()
			return x, nil
		}
	}
	a.rules.data.Rules = append(a.rules.data.Rules, r)
	a.rules.mu.Unlock()
	a.rules.save()
	where := "any channel"
	if r.ChannelID != "" {
		where = ch.Number + " " + ch.Name
	}
	ev("RULE", "record %s · %s · on %s", r.Title, map[string]string{"new": "new episodes", "all": "every episode not recorded yet"}[mode], where)
	return r, nil
}

// setKeepLast changes how many recorded episodes a series keeps (0 = all).
func (a *App) setKeepLast(id string, n int) bool {
	a.rules.mu.Lock()
	found := false
	for i := range a.rules.data.Rules {
		if a.rules.data.Rules[i].ID == id {
			a.rules.data.Rules[i].KeepLast = n
			found = true
		}
	}
	a.rules.mu.Unlock()
	if found {
		a.rules.save()
		a.cleanup()
	}
	return found
}

// removeRule deletes a rule and the recordings it scheduled that haven't started.
func (a *App) removeRule(id string) bool {
	a.rules.mu.Lock()
	found := false
	for i, r := range a.rules.data.Rules {
		if r.ID == id {
			a.rules.data.Rules = append(a.rules.data.Rules[:i], a.rules.data.Rules[i+1:]...)
			found = true
			break
		}
	}
	a.rules.mu.Unlock()
	if !found {
		return false
	}
	a.rules.save()
	a.recs.mu.Lock()
	for k, r := range a.recs.items {
		if r.RuleID == id && r.Status == "scheduled" {
			delete(a.recs.items, k)
		}
	}
	a.recs.mu.Unlock()
	a.recs.save()
	return true
}

// applyRules schedules every upcoming airing a rule wants: earliest first, one airing per episode,
// skipping episodes recorded (or being recorded or scheduled) already and airings someone cancelled.
// Runs after each guide load and whenever a rule is added; returns how many it scheduled.
func (a *App) applyRules() int {
	rules := a.rules.list()
	if len(rules) == 0 {
		return 0
	}
	now := time.Now().Unix()
	taken := map[string]bool{}
	a.rules.mu.Lock()
	for k := range a.rules.data.Recorded {
		taken[k] = true
	}
	skipped := map[string]bool{}
	for k := range a.rules.data.Skipped {
		skipped[k] = true
	}
	a.rules.mu.Unlock()
	for _, r := range a.recs.all() {
		if r.Status == "failed" {
			continue
		}
		if k := episodeKey(r.Title, r.Episode, r.EpisodeTitle); k != "" {
			taken[k] = true
		}
	}

	// The channel list and guide are replaced as a whole on reload, never changed in place, so
	// these are safe to read after the lock.
	a.mu.RLock()
	chans, guide := a.channels, a.guide
	a.mu.RUnlock()
	type want struct {
		ch   *Channel
		air  Airing
		rule string
	}
	var wants []want
	for _, ch := range chans {
		for _, ai := range guide[ch.ID] {
			if ai.End <= now || skipped[airingKey(ch.ID, ai.Start)] {
				continue
			}
			for _, r := range rules {
				if r.matches(ch, ai) {
					wants = append(wants, want{ch, ai, r.ID})
					break
				}
			}
		}
	}
	sort.SliceStable(wants, func(i, j int) bool { return wants[i].air.Start < wants[j].air.Start })
	added := 0
	for _, w := range wants {
		k := episodeKey(w.air.Title, w.air.Episode, w.air.EpisodeTitle)
		if k != "" && taken[k] {
			continue
		}
		if k != "" {
			taken[k] = true
		}
		rec := a.recordingFor(w.ch, w.air)
		rec.RuleID = w.rule
		if _, isNew := a.add(rec); isNew {
			added++
		}
	}
	if added > 0 {
		a.recs.save()
		ev("RULE", "series rules scheduled %d recordings", added)
	}
	return added
}
