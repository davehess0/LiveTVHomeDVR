package main

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

// ---- Scores for games in the guide ----
//
// A game in the guide ("NFL Football", "Dallas Cowboys at Seattle Seahawks") gets its score from
// ESPN's public scoreboard, once it has started: the guide shows "DAL 17 · SEA 21 · 3rd 4:12", and
// "Final" once it's over. Only the league and the date are sent. A game being recorded, or already
// recorded, never gets a score, so the guide doesn't spoil it.

// Score is a game's score, as the guide shows it.
type Score struct {
	State  string      `json:"state"`  // "in" (being played) or "post" (over)
	Detail string      `json:"detail"` // "4:12 - 3rd", "Halftime", "Final", "Final/OT"
	Teams  []ScoreTeam `json:"teams"`  // in the guide's order: "A at B" gives A, then B
}

// ScoreTeam is one side of a game.
type ScoreTeam struct {
	Name  string `json:"name"` // short: "Cowboys", "Oklahoma"
	Abbr  string `json:"abbr"` // "DAL"
	Score string `json:"score"`
}

// scoreLeague: a guide title that names a league ESPN keeps scores for. College leagues ask for
// every Division I game (groups), not only the ranked ones ESPN lists by default.
type scoreLeague struct {
	title  *regexp.Regexp
	path   string
	groups []string
}

var scoreLeagues = func() []scoreLeague {
	l := func(re, path string, groups ...string) scoreLeague {
		return scoreLeague{regexp.MustCompile(`(?i)^(` + re + `)$`), path, groups}
	}
	return []scoreLeague{
		l(`nfl football`, "football/nfl"),
		l(`(college|ncaa|ncaa division i) football`, "football/college-football", "80", "81"),
		l(`nba basketball`, "basketball/nba"),
		l(`wnba basketball`, "basketball/wnba"),
		l(`(men's )?(college|ncaa) basketball`, "basketball/mens-college-basketball", "50"),
		l(`women's (college|ncaa) basketball`, "basketball/womens-college-basketball", "50"),
		l(`nhl hockey`, "hockey/nhl"),
		l(`mlb baseball`, "baseball/mlb"),
		l(`mls soccer`, "soccer/usa.1"),
		l(`nwsl soccer`, "soccer/usa.nwsl"),
		l(`(english )?premier league( soccer)?`, "soccer/eng.1"),
		l(`(spanish )?la ?liga( soccer)?`, "soccer/esp.1"),
		l(`(german )?bundesliga( soccer)?`, "soccer/ger.1"),
		l(`(italian )?serie a( soccer)?`, "soccer/ita.1"),
		l(`(french )?ligue 1( soccer)?`, "soccer/fra.1"),
		l(`(uefa )?champions league( soccer)?`, "soccer/uefa.champions"),
		l(`liga mx( soccer)?`, "soccer/mex.1"),
		l(`copa libertadores( soccer)?`, "soccer/conmebol.libertadores"),
	}
}()

func leagueFor(title string) *scoreLeague {
	t := strings.TrimSpace(title)
	for i := range scoreLeagues {
		if scoreLeagues[i].title.MatchString(t) {
			return &scoreLeagues[i]
		}
	}
	return nil
}

var (
	matchupRe   = regexp.MustCompile(`(?i)^(.+?)\s+(at|@|vs\.?|v\.?)\s+(.+)$`)
	trailNoteRe = regexp.MustCompile(`\s*\([^)]*\)\s*$`)
)

// parseMatchup: the two teams in a guide's episode title, and whether the second is at home
// ("A at B"; "A vs. B" doesn't say). A label before a colon ("WFA: …", "Manama, Final: …") and
// a note in brackets at the end ("(Game 3)") are left off.
func parseMatchup(s string) (a, b string, homeKnown, ok bool) {
	if i := strings.LastIndex(s, ": "); i >= 0 {
		s = s[i+2:]
	}
	s = strings.TrimSpace(trailNoteRe.ReplaceAllString(s, ""))
	m := matchupRe.FindStringSubmatch(s)
	if m == nil {
		return "", "", false, false
	}
	return strings.TrimSpace(m[1]), strings.TrimSpace(m[3]), strings.EqualFold(m[2], "at") || m[2] == "@", true
}

func normTeam(s string) string {
	s = strings.ToLower(strings.NewReplacer("&", " and ", ".", "", "'", "", "’", "").Replace(s))
	return strings.TrimSpace(nonWord.ReplaceAllString(s, " "))
}

// hasWords: s contains w as whole words.
func hasWords(s, w string) bool {
	if len(w) < 3 {
		return false
	}
	return strings.Contains(" "+s+" ", " "+w+" ")
}

// ---- ESPN's scoreboard ----

type espnTeam struct {
	DisplayName      string `json:"displayName"`
	ShortDisplayName string `json:"shortDisplayName"`
	Location         string `json:"location"`
	Name             string `json:"name"`
	Abbreviation     string `json:"abbreviation"`
}

type espnCompetitor struct {
	HomeAway string   `json:"homeAway"`
	Score    string   `json:"score"`
	Team     espnTeam `json:"team"`
}

type espnEvent struct {
	Date   string `json:"date"` // "2026-12-08T02:00Z"
	Status struct {
		Type struct {
			State       string `json:"state"` // pre · in · post
			ShortDetail string `json:"shortDetail"`
		} `json:"type"`
	} `json:"status"`
	Competitions []struct {
		Competitors []espnCompetitor `json:"competitors"`
	} `json:"competitions"`
}

func (e espnEvent) start() int64 {
	for _, f := range []string{"2006-01-02T15:04Z", time.RFC3339} {
		if t, err := time.Parse(f, e.Date); err == nil {
			return t.Unix()
		}
	}
	return 0
}

// teamMatch: how well a guide's team name fits one of ESPN's (2 the same name, 1 one name holds
// the other, 0 not at all).
func teamMatch(guide string, t espnTeam) int {
	g := normTeam(guide)
	if g == "" {
		return 0
	}
	for _, n := range []string{t.DisplayName, t.ShortDisplayName, t.Location, t.Name, t.Abbreviation} {
		if normTeam(n) == g {
			return 2
		}
	}
	full := normTeam(t.DisplayName)
	if hasWords(full, g) || hasWords(g, normTeam(t.Location)) || hasWords(g, normTeam(t.Name)) || hasWords(g, full) {
		return 1
	}
	return 0
}

// findGame: the scoreboard's game that an airing shows: both teams match, and it starts near the
// airing (a broadcast starts a few minutes before the kickoff, or an hour before with a pregame).
func findGame(a Airing, events []espnEvent) *Score {
	teamA, teamB, homeKnown, ok := parseMatchup(a.EpisodeTitle)
	if !ok {
		return nil
	}
	var best *Score
	bestFit := 0
	for _, e := range events {
		if st := e.start(); st < a.Start-30*60 || st > a.Start+90*60 {
			continue
		}
		if len(e.Competitions) == 0 || len(e.Competitions[0].Competitors) != 2 {
			continue
		}
		c := e.Competitions[0].Competitors
		// ESPN's order isn't the guide's: try both, unless the guide says who's at home.
		for _, order := range [][2]int{{0, 1}, {1, 0}} {
			x, y := c[order[0]], c[order[1]]
			if homeKnown && (x.HomeAway == "home" || y.HomeAway == "away") {
				continue
			}
			fa, fb := teamMatch(teamA, x.Team), teamMatch(teamB, y.Team)
			if fa == 0 || fb == 0 || fa+fb <= bestFit {
				continue
			}
			bestFit = fa + fb
			best = &Score{State: e.Status.Type.State, Detail: e.Status.Type.ShortDetail, Teams: []ScoreTeam{
				{Name: shortTeam(x.Team), Abbr: x.Team.Abbreviation, Score: x.Score},
				{Name: shortTeam(y.Team), Abbr: y.Team.Abbreviation, Score: y.Score},
			}}
		}
	}
	if best == nil || (best.State != "in" && best.State != "post") {
		return nil // not started: no score yet
	}
	return best
}

func shortTeam(t espnTeam) string {
	if t.ShortDisplayName != "" {
		return t.ShortDisplayName
	}
	return t.DisplayName
}

// ---- Fetching, with a cache ----

// A scoreboard is fetched again after a minute while a game on it is being played, after 10
// minutes otherwise, and 5 minutes after a failure. Nothing is fetched unless the guide is open.
type scoreboard struct {
	events  []espnEvent
	fetched time.Time
	live    bool
	failed  bool
	done    chan struct{} // closed when the first fetch finishes
}

type scoreCache struct {
	mu     sync.Mutex
	boards map[string]*scoreboard
	busy   map[string]bool
}

var scores = &scoreCache{boards: map[string]*scoreboard{}, busy: map[string]bool{}}

var easternTime = func() *time.Location {
	if l, err := time.LoadLocation("America/New_York"); err == nil {
		return l
	}
	return time.FixedZone("ET", -5*3600)
}()

func (b *scoreboard) stale(now time.Time) bool {
	switch {
	case b.failed:
		return now.Sub(b.fetched) > 5*time.Minute
	case b.live:
		return now.Sub(b.fetched) > time.Minute
	default:
		return now.Sub(b.fetched) > 10*time.Minute
	}
}

// events: one league's games on one day (ESPN's days are Eastern time). A board that's out of
// date is fetched again in the background, and the copy on hand is used meanwhile; the first time,
// this waits up to wait for it.
func (sc *scoreCache) events(l *scoreLeague, day string, wait time.Duration) []espnEvent {
	key := l.path + "|" + day
	sc.mu.Lock()
	b := sc.boards[key]
	if b == nil {
		b = &scoreboard{done: make(chan struct{})}
		sc.boards[key] = b
	}
	if !sc.busy[key] && (b.fetched.IsZero() || b.stale(time.Now())) {
		sc.busy[key] = true
		go sc.fetch(key, l, day, b)
	}
	first := b.fetched.IsZero()
	sc.mu.Unlock()
	if first {
		select {
		case <-b.done:
		case <-time.After(wait):
			return nil
		}
	}
	sc.mu.Lock()
	defer sc.mu.Unlock()
	return b.events
}

func (sc *scoreCache) fetch(key string, l *scoreLeague, day string, b *scoreboard) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	groups := l.groups
	if len(groups) == 0 {
		groups = []string{""}
	}
	var all []espnEvent
	var err error
	for _, g := range groups {
		q := url.Values{"dates": {day}, "limit": {"500"}}
		if g != "" {
			q.Set("groups", g)
		}
		var got struct {
			Events []espnEvent `json:"events"`
		}
		if err = getJSON(ctx, "https://site.api.espn.com/apis/site/v2/sports/"+l.path+"/scoreboard?"+q.Encode(), &got); err != nil {
			break
		}
		all = append(all, got.Events...)
	}
	sc.mu.Lock()
	defer sc.mu.Unlock()
	first, wasFailed := b.fetched.IsZero(), b.failed
	b.fetched = time.Now()
	b.failed = err != nil
	if err != nil {
		if !wasFailed { // once, not every 5 minutes while ESPN is down
			log.Printf("scores: %s on %s: %v", l.path, day, err)
		}
	} else {
		b.events = all
		b.live = false
		for _, e := range all {
			if e.Status.Type.State == "in" {
				b.live = true
			}
		}
	}
	delete(sc.busy, key)
	if first {
		close(b.done)
	}
	// Days long past aren't asked for again; forget them.
	cutoff := time.Now().Add(-72 * time.Hour).In(easternTime).Format("20060102")
	for k := range sc.boards {
		if i := strings.LastIndex(k, "|"); i >= 0 && k[i+1:] < cutoff && !sc.busy[k] {
			delete(sc.boards, k)
		}
	}
}

// addScores gives the games in a guide their scores: games that have started (within the last
// day), aren't being recorded or recorded already, and that ESPN lists.
func (a *App) addScores(airings []*Airing, channelOf []string) {
	now := time.Now().Unix()
	recorded := map[string]bool{}
	for _, r := range a.recs.all() {
		recorded[fmt.Sprintf("%s|%d", r.ChannelID, r.Start)] = true
	}
	var wg sync.WaitGroup
	for i, x := range airings {
		if x.Start > now || x.End < now-24*3600 || !isSportsEvent(x.Categories) {
			continue
		}
		l := leagueFor(x.Title)
		if l == nil || recorded[fmt.Sprintf("%s|%d", channelOf[i], x.Start)] {
			continue
		}
		if _, _, _, ok := parseMatchup(x.EpisodeTitle); !ok {
			continue
		}
		wg.Add(1)
		go func(x *Airing, l *scoreLeague) {
			defer wg.Done()
			day := time.Unix(x.Start, 0).In(easternTime).Format("20060102")
			x.Score = findGame(*x, scores.events(l, day, 3*time.Second))
		}(x, l)
	}
	wg.Wait()
}

// GET /api/scores: just the scores, for a guide that's already loaded and only needs them kept up
// to date (Live TV Home asks every minute while a guide is on screen):
// [{"channelId", "start", "score"}].
func (a *App) apiScores(w http.ResponseWriter, r *http.Request) {
	now := time.Now().Unix()
	var airings []*Airing
	var channelOf []string
	a.mu.RLock()
	for _, c := range a.channels {
		for _, x := range a.guide[c.ID] {
			if x.Start <= now && x.End >= now-24*3600 && isSportsEvent(x.Categories) {
				airings = append(airings, &x)
				channelOf = append(channelOf, c.ID)
			}
		}
	}
	a.mu.RUnlock()
	a.addScores(airings, channelOf)
	type item struct {
		ChannelID string `json:"channelId"`
		Start     int64  `json:"start"`
		Score     *Score `json:"score"`
	}
	out := []item{}
	for i, x := range airings {
		if x.Score != nil {
			out = append(out, item{channelOf[i], x.Start, x.Score})
		}
	}
	writeJSON(w, out)
}
