package main

import (
	"encoding/json"
	"testing"
	"time"
)

func TestParseMatchup(t *testing.T) {
	for _, c := range []struct {
		in, a, b string
		home, ok bool
	}{
		{"Dallas Cowboys at Seattle Seahawks", "Dallas Cowboys", "Seattle Seahawks", true, true},
		{"Toulouse FC vs. Paris Saint-Germain", "Toulouse FC", "Paris Saint-Germain", false, true},
		{"WFA: Cincinnati Cougars at Pittsburgh Passion", "Cincinnati Cougars", "Pittsburgh Passion", true, true},
		{"Manama, Final: Baskets Bonn vs. Skyliners", "Baskets Bonn", "Skyliners", false, true},
		{"Denver at Kansas City (Game 2)", "Denver", "Kansas City", true, true},
		{"Atlanta at Boston", "Atlanta", "Boston", true, true},
		{"MVP Open, Final Round", "", "", false, false},
		{"", "", "", false, false},
	} {
		a, b, home, ok := parseMatchup(c.in)
		if a != c.a || b != c.b || home != c.home || ok != c.ok {
			t.Errorf("parseMatchup(%q) = %q, %q, %v, %v", c.in, a, b, home, ok)
		}
	}
}

func TestLeagueFor(t *testing.T) {
	for title, want := range map[string]string{
		"NFL Football":               "football/nfl",
		"College Basketball":         "basketball/mens-college-basketball",
		"Women's College Basketball": "basketball/womens-college-basketball",
		"French Ligue 1 Soccer":      "soccer/fra.1",
		"NHL Hockey":                 "hockey/nhl",
		"Weekly Game Recaps":         "",
		"NFL Football Pregame":       "",
	} {
		got := ""
		if l := leagueFor(title); l != nil {
			got = l.path
		}
		if got != want {
			t.Errorf("leagueFor(%q) = %q, want %q", title, got, want)
		}
	}
}

// ESPN's scoreboard, cut down to what's read.
const espnSample = `{"events":[
 {"date":"2026-12-08T01:20Z","status":{"type":{"state":"in","shortDetail":"4:12 - 3rd"}},
  "competitions":[{"competitors":[
   {"homeAway":"home","score":"21","team":{"displayName":"Seattle Seahawks","shortDisplayName":"Seahawks","location":"Seattle","name":"Seahawks","abbreviation":"SEA"}},
   {"homeAway":"away","score":"17","team":{"displayName":"Dallas Cowboys","shortDisplayName":"Cowboys","location":"Dallas","name":"Cowboys","abbreviation":"DAL"}}]}]},
 {"date":"2026-12-08T01:00Z","status":{"type":{"state":"post","shortDetail":"Final"}},
  "competitions":[{"competitors":[
   {"homeAway":"home","score":"70","team":{"displayName":"Kansas City Roos","shortDisplayName":"Kansas City","location":"Kansas City","name":"Roos","abbreviation":"KC"}},
   {"homeAway":"away","score":"64","team":{"displayName":"Denver Pioneers","shortDisplayName":"Denver","location":"Denver","name":"Pioneers","abbreviation":"DEN"}}]}]},
 {"date":"2026-12-08T01:00Z","status":{"type":{"state":"post","shortDetail":"Final"}},
  "competitions":[{"competitors":[
   {"homeAway":"home","score":"80","team":{"displayName":"Kansas Jayhawks","shortDisplayName":"Kansas","location":"Kansas","name":"Jayhawks","abbreviation":"KU"}},
   {"homeAway":"away","score":"60","team":{"displayName":"Denver Broncos","shortDisplayName":"Denver","location":"Denver","name":"Broncos","abbreviation":"DEN"}}]}]},
 {"date":"2026-12-08T18:00Z","status":{"type":{"state":"pre","shortDetail":"12/8 - 1:00 PM EST"}},
  "competitions":[{"competitors":[
   {"homeAway":"home","score":"0","team":{"displayName":"Buffalo Bills","shortDisplayName":"Bills","location":"Buffalo","name":"Bills","abbreviation":"BUF"}},
   {"homeAway":"away","score":"0","team":{"displayName":"Miami Dolphins","shortDisplayName":"Dolphins","location":"Miami","name":"Dolphins","abbreviation":"MIA"}}]}]}
]}`

func sampleEvents(t *testing.T) []espnEvent {
	var got struct {
		Events []espnEvent `json:"events"`
	}
	if err := json.Unmarshal([]byte(espnSample), &got); err != nil {
		t.Fatal(err)
	}
	return got.Events
}

func unix(s string) int64 {
	tm, _ := time.Parse(time.RFC3339, s)
	return tm.Unix()
}

func TestFindGame(t *testing.T) {
	ev := sampleEvents(t)

	// The guide's order is kept: away team first for "A at B".
	s := findGame(Airing{EpisodeTitle: "Dallas Cowboys at Seattle Seahawks", Start: unix("2026-12-08T01:15:00Z")}, ev)
	if s == nil || s.State != "in" || s.Detail != "4:12 - 3rd" || s.Teams[0].Abbr != "DAL" || s.Teams[0].Score != "17" || s.Teams[1].Score != "21" {
		t.Fatalf("Cowboys at Seahawks: %+v", s)
	}

	// "Kansas City" fits the Roos exactly, and only loosely fits Kansas: the Roos win.
	s = findGame(Airing{EpisodeTitle: "Denver at Kansas City", Start: unix("2026-12-08T01:00:00Z")}, ev)
	if s == nil || s.Teams[1].Name != "Kansas City" || s.Teams[1].Score != "70" || s.Detail != "Final" {
		t.Fatalf("Denver at Kansas City: %+v", s)
	}

	// "vs." doesn't say who's home: either order fits, and the guide's order is kept.
	s = findGame(Airing{EpisodeTitle: "Seattle Seahawks vs. Dallas Cowboys", Start: unix("2026-12-08T01:15:00Z")}, ev)
	if s == nil || s.Teams[0].Abbr != "SEA" || s.Teams[0].Score != "21" {
		t.Fatalf("Seahawks vs. Cowboys: %+v", s)
	}

	// "at" does say: the wrong way round isn't this game.
	if s := findGame(Airing{EpisodeTitle: "Seattle Seahawks at Dallas Cowboys", Start: unix("2026-12-08T01:15:00Z")}, ev); s != nil {
		t.Fatalf("wrong home team matched: %+v", s)
	}

	// Not started yet: no score.
	if s := findGame(Airing{EpisodeTitle: "Miami Dolphins at Buffalo Bills", Start: unix("2026-12-08T17:55:00Z")}, ev); s != nil {
		t.Fatalf("pregame score: %+v", s)
	}

	// The same teams on another day aren't this airing.
	if s := findGame(Airing{EpisodeTitle: "Dallas Cowboys at Seattle Seahawks", Start: unix("2026-12-09T01:15:00Z")}, ev); s != nil {
		t.Fatalf("matched a game a day away: %+v", s)
	}
}

func TestTeamMatch(t *testing.T) {
	psg := espnTeam{DisplayName: "Paris Saint-Germain", ShortDisplayName: "PSG", Location: "Paris Saint-Germain", Name: "Paris Saint-Germain", Abbreviation: "PSG"}
	if teamMatch("Paris Saint-Germain", psg) != 2 {
		t.Error("PSG by its full name")
	}
	toulouse := espnTeam{DisplayName: "Toulouse", ShortDisplayName: "Toulouse", Location: "Toulouse", Abbreviation: "TOU"}
	if teamMatch("Toulouse FC", toulouse) != 1 {
		t.Error("Toulouse FC")
	}
	if teamMatch("Marseille", toulouse) != 0 {
		t.Error("Marseille isn't Toulouse")
	}
}
