package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// testApp is an App with one channel pair and a guide, saving into a temporary folder.
func testApp(t *testing.T, guide map[string][]Airing) *App {
	t.Helper()
	dir := t.TempDir()
	a := &App{cfgDir: dir, recDir: dir, byID: map[string]*Channel{}, guide: guide, tuners: newTuners(), settings: defaultSettings()}
	a.recs = newRecStore(filepath.Join(dir, "recordings.json"))
	a.rules = newRuleStore(filepath.Join(dir, "rules.json"))
	for _, c := range []*Channel{{ID: "rewind", Number: "4.3", Name: "Rewind"}, {ID: "ant", Number: "4.2", Name: "ANT TV"}} {
		a.channels = append(a.channels, c)
		a.byID[c.ID] = c
	}
	return a
}

func scheduled(a *App) map[string]bool {
	out := map[string]bool{}
	for _, r := range a.recs.all() {
		if r.Status == "scheduled" {
			out[r.ChannelID+" "+r.Episode] = true
		}
	}
	return out
}

func TestSeriesRules(t *testing.T) {
	h := time.Now().Add(time.Hour).Truncate(time.Hour).Unix()
	ep := func(start int64, episode string, first bool) Airing {
		return Airing{Start: start, End: start + 1800, Title: "Wings", Episode: episode, SeriesID: "SH1", First: first}
	}
	guide := map[string][]Airing{
		"rewind": {ep(h, "S05E18", false), ep(h+1800, "S05E19", true), ep(h+86400, "S05E18", false)},
		"ant":    {ep(h+3600, "S05E19", false), ep(h+7200, "S03E01", false)},
	}

	t.Run("one episode", func(t *testing.T) {
		a := testApp(t, guide)
		if _, err := a.schedule("rewind", h, 0, ""); err != nil {
			t.Fatal(err)
		}
		if got := scheduled(a); len(got) != 1 || !got["rewind S05E18"] {
			t.Errorf("scheduled %v, want just S05E18 on Rewind", got)
		}
	})

	t.Run("new episodes", func(t *testing.T) {
		a := testApp(t, guide)
		if _, err := a.addRule("rewind", h, "new", true); err != nil {
			t.Fatal(err)
		}
		a.applyRules()
		if got := scheduled(a); len(got) != 1 || !got["rewind S05E19"] {
			t.Errorf("scheduled %v, want only the new S05E19", got)
		}
	})

	t.Run("every episode not recorded yet", func(t *testing.T) {
		a := testApp(t, guide)
		a.rules.remember(episodeKey("Wings", "S03E01", "")) // recorded last month, since deleted
		if _, err := a.addRule("rewind", h, "all", true); err != nil {
			t.Fatal(err)
		}
		a.applyRules()
		got := scheduled(a)
		want := map[string]bool{"rewind S05E18": true, "rewind S05E19": true}
		if len(got) != len(want) || !got["rewind S05E18"] || !got["rewind S05E19"] {
			t.Errorf("scheduled %v, want %v (each episode once, at its first airing; S03E01 already recorded)", got, want)
		}
		if n := a.applyRules(); n != 0 {
			t.Errorf("running the rules again scheduled %d more", n)
		}
	})

	t.Run("this channel only", func(t *testing.T) {
		a := testApp(t, guide)
		if _, err := a.addRule("ant", h+3600, "all", false); err != nil {
			t.Fatal(err)
		}
		a.applyRules()
		if got := scheduled(a); len(got) != 2 || !got["ant S05E19"] || !got["ant S03E01"] {
			t.Errorf("scheduled %v, want ANT TV's two airings only", got)
		}
	})

	t.Run("a cancelled airing stays cancelled", func(t *testing.T) {
		a := testApp(t, guide)
		if _, err := a.addRule("rewind", h, "all", true); err != nil {
			t.Fatal(err)
		}
		a.applyRules()
		for _, r := range a.recs.all() {
			if r.Episode == "S05E18" {
				a.rules.skip(r.ChannelID, r.Start)
				delete(a.recs.items, r.ID)
			}
		}
		a.applyRules()
		got := scheduled(a)
		if !got["rewind S05E18"] { // the cancelled 7pm airing stays off; tomorrow's repeat takes its place
			t.Errorf("scheduled %v, want S05E18 from its later airing", got)
		}
		for _, r := range a.recs.all() {
			if r.Episode == "S05E18" && r.Start == h {
				t.Error("the cancelled airing was scheduled again")
			}
		}
	})

	t.Run("removing a rule removes what it scheduled", func(t *testing.T) {
		a := testApp(t, guide)
		rule, _ := a.addRule("rewind", h, "all", true)
		a.applyRules()
		a.removeRule(rule.ID)
		if got := scheduled(a); len(got) != 0 {
			t.Errorf("still scheduled: %v", got)
		}
	})
}

func TestKeepNewestEpisodes(t *testing.T) {
	a := testApp(t, nil)
	rule := Rule{ID: "r1", Title: "Wings", Mode: "all", KeepLast: 2}
	a.rules.data.Rules = []Rule{rule}
	for i, ep := range []string{"S01E01", "S01E02", "S01E03", "S01E04"} {
		file := "Wings/" + ep + ".ts"
		path := filepath.Join(a.recDir, file)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("video"), 0o644); err != nil {
			t.Fatal(err)
		}
		a.recs.items[ep] = &Recording{ID: ep, Title: "Wings", Episode: ep, RuleID: "r1", Status: "done", File: file, Start: int64(1000 + i)}
	}
	a.recs.items["other"] = &Recording{ID: "other", Title: "News", Status: "done", Start: 1}
	a.cleanup()
	var left []string
	for _, r := range a.recs.all() {
		left = append(left, r.ID)
	}
	if strings.Join(left, ",") != "other,S01E03,S01E04" {
		t.Errorf("left %v, want the two newest episodes and the unrelated recording", left)
	}
	if _, err := os.Stat(filepath.Join(a.recDir, "Wings/S01E01.ts")); !os.IsNotExist(err) {
		t.Error("the oldest episode's file is still there")
	}
}

func TestWatchedEnough(t *testing.T) {
	r := Recording{Start: 0, End: 1800, PadBefore: 60, PadAfter: 180} // 34 minutes in all
	if r.watchedEnough() {
		t.Error("unplayed counts as watched")
	}
	r.Position = 1900
	if !r.watchedEnough() {
		t.Error("played past 90% doesn't count as watched")
	}
}
