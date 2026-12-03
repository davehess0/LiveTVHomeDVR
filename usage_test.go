package main

import (
	"strings"
	"testing"
)

// The daily summary counts things without naming them, and starts the day's tallies again.
func TestUsageSummary(t *testing.T) {
	a := testApp(t, nil)
	a.settings.Sources = []Source{{Kind: "hdhomerun", Name: "Living room", URL: "http://192.168.1.50"},
		{Kind: "m3u", Name: "My IPTV", URL: "http://user:secret@iptv.example.com/get.php"}}
	a.usage() // other tests' events
	countEvent("LIVE")
	countEvent("LIVE")
	countEvent("WARN")
	u := a.usage()
	if u.ints["sources.hdhomerun"] != 1 || u.ints["sources.m3u"] != 1 || u.ints["events.live"] != 2 || u.ints["events.warn"] != 1 {
		t.Errorf("counts = %v", u.ints)
	}
	for _, leak := range []string{"Living room", "My IPTV", "192.168", "secret", "example.com"} {
		if strings.Contains(u.text, leak) {
			t.Errorf("summary names %q: %s", leak, u.text)
		}
	}
	if again := a.usage(); again.ints["events.live"] != 0 {
		t.Errorf("tallies not started again: %v", again.ints)
	}
	if id := a.installID(); len(id) != 32 || id != a.installID() {
		t.Errorf("install id %q isn't stable", id)
	}
}
