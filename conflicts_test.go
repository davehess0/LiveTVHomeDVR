package main

import (
	"strings"
	"testing"
	"time"
)

func TestSportsPadding(t *testing.T) {
	h := time.Now().Add(time.Hour).Truncate(time.Hour).Unix()
	guide := map[string][]Airing{"rewind": {
		{Start: h, End: h + 3*3600, Title: "Chiefs at Raiders", Categories: []string{"Sports"}},
		{Start: h + 3*3600, End: h + 4*3600, Title: "SportsCenter", Categories: []string{"Sports talk"}},
		{Start: h + 4*3600, End: h + 5*3600, Title: "Wings"},
	}}
	a := testApp(t, guide)
	want := map[string]int{"Chiefs at Raiders": 180 + 3600, "SportsCenter": 180, "Wings": 180}
	for _, ai := range guide["rewind"] {
		r, err := a.schedule("rewind", ai.Start, 0, "")
		if err != nil {
			t.Fatal(err)
		}
		if r.PadAfter != want[ai.Title] {
			t.Errorf("%s runs %d s late, want %d", ai.Title, r.PadAfter, want[ai.Title])
		}
	}
}

func TestConflicts(t *testing.T) {
	h := time.Now().Add(time.Hour).Truncate(time.Hour).Unix()
	guide := map[string][]Airing{
		"rewind": {{Start: h, End: h + 1800, Title: "Wings", Episode: "S05E18"},
			{Start: h + 1800, End: h + 3600, Title: "Wings", Episode: "S05E19"}},
		"ant": {{Start: h + 600, End: h + 2400, Title: "Cheers", Episode: "S01E01"},
			{Start: h + 86400, End: h + 88200, Title: "Cheers", Episode: "S01E01"}},
	}
	setup := func(t *testing.T) (*App, Recording, Recording) {
		a := testApp(t, guide)
		for _, c := range a.channels {
			c.Source = "hd"
		}
		a.tuners.setLimits(map[string]int{"hd": 1})
		wings, err := a.schedule("rewind", h, 0, "")
		if err != nil {
			t.Fatal(err)
		}
		cheers, err := a.schedule("ant", h+600, 0, "")
		if err != nil {
			t.Fatal(err)
		}
		return a, wings, cheers
	}

	t.Run("the later one loses", func(t *testing.T) {
		a, wings, cheers := setup(t)
		cs := a.conflicts()
		if cs[wings.ID] != nil {
			t.Errorf("Wings starts first and should get the tuner")
		}
		c := cs[cheers.ID]
		if c == nil {
			t.Fatal("Cheers should be in a conflict with one tuner")
		}
		if len(c.With) != 1 || !strings.Contains(c.With[0], "Wings") || c.Tuners != 1 {
			t.Errorf("conflict %+v, want with Wings, 1 tuner", c)
		}
		if c.Alternative == nil || c.Alternative.Start != h+86400 || c.Alternative.ChannelID != "ant" {
			t.Errorf("alternative %+v, want Cheers tomorrow on ant", c.Alternative)
		}
	})

	t.Run("same channel shares a tuner", func(t *testing.T) {
		a := testApp(t, guide)
		for _, c := range a.channels {
			c.Source = "hd"
		}
		a.tuners.setLimits(map[string]int{"hd": 1})
		a.schedule("rewind", h, 0, "")
		a.schedule("rewind", h+1800, 0, "") // its padding overlaps the first one's
		if cs := a.conflicts(); len(cs) != 0 {
			t.Errorf("back-to-back on one channel: conflicts %v, want none", cs)
		}
	})

	t.Run("enough tuners", func(t *testing.T) {
		a, _, _ := setup(t)
		a.tuners.setLimits(map[string]int{"hd": 2})
		if cs := a.conflicts(); len(cs) != 0 {
			t.Errorf("two tuners: conflicts %v, want none", cs)
		}
	})

	t.Run("already recording it later", func(t *testing.T) {
		a, _, cheers := setup(t)
		if _, err := a.schedule("ant", h+86400, 0, ""); err != nil {
			t.Fatal(err)
		}
		c := a.conflicts()[cheers.ID]
		if c == nil || c.Also == nil || c.Also.Start != h+86400 || c.Alternative != nil {
			t.Errorf("conflict %+v, want also-recording tomorrow and no alternative", c)
		}
	})

	t.Run("move to the later airing", func(t *testing.T) {
		a, _, cheers := setup(t)
		got, err := a.moveToAlternative(cheers.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.Start != h+86400 || got.ChannelID != "ant" {
			t.Errorf("moved to %s at %d, want ant tomorrow", got.ChannelID, got.Start)
		}
		if _, ok := a.recs.get(cheers.ID); ok {
			t.Error("the conflicting recording should be gone")
		}
		if cs := a.conflicts(); len(cs) != 0 {
			t.Errorf("after moving: conflicts %v, want none", cs)
		}
	})
}
