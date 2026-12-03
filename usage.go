package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
)

// Anonymous usage statistics: once a day, a summary goes to the same Sentry project as the error
// reports. It says which version runs where (processor type), how many sources of each kind,
// channels, recordings and series rules there are, which post-processing settings are on, and how
// many event-log lines of each kind (LIVE, SCHED, DONE, WARN …) there were that day. Never names,
// titles, addresses or keys. Installs are told apart by a random ID made here (<config>/install-id).
// DVR_USAGE=off turns it off; SENTRY_DSN=off turns off everything.

var usageCounts = struct {
	sync.Mutex
	kinds map[string]int
}{kinds: map[string]int{}}

// countEvent tallies an event-log line by its kind, for the day's summary.
func countEvent(kind string) {
	usageCounts.Lock()
	usageCounts.kinds[kind]++
	usageCounts.Unlock()
}

func usageOn() bool {
	return sentryOn && !strings.EqualFold(os.Getenv("DVR_USAGE"), "off")
}

// installID is this install's random ID, made the first time it's needed.
func (a *App) installID() string {
	p := filepath.Join(a.cfgDir, "install-id")
	if b, err := os.ReadFile(p); err == nil && len(strings.TrimSpace(string(b))) >= 16 {
		return strings.TrimSpace(string(b))
	}
	var r [16]byte
	_, _ = rand.Read(r[:])
	id := hex.EncodeToString(r[:])
	_ = os.WriteFile(p, []byte(id+"\n"), 0o644)
	return id
}

// usageLoop sends a summary ten minutes after starting (once things have loaded), then daily.
func (a *App) usageLoop(ctx context.Context) {
	if !usageOn() {
		return
	}
	wait := 10 * time.Minute
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		a.sendUsage()
		wait = 24 * time.Hour
	}
}

type usageSummary struct {
	ints  map[string]int
	bools map[string]bool
	text  string
}

// usage gathers the summary (and starts the day's tallies again).
func (a *App) usage() usageSummary {
	u := usageSummary{ints: map[string]int{}, bools: map[string]bool{}}
	a.mu.RLock()
	st := a.settings
	channels := len(a.channels)
	a.mu.RUnlock()

	kinds := map[string]int{}
	for _, s := range st.Sources {
		kinds[s.Kind]++
	}
	u.ints["sources.hdhomerun"] = kinds["hdhomerun"]
	u.ints["sources.m3u"] = kinds["m3u"]
	u.ints["channels"] = channels
	u.ints["rules"] = len(a.rules.list())
	for _, r := range a.recs.all() {
		switch r.Status {
		case "done":
			u.ints["recordings.done"]++
		case "scheduled", "recording":
			u.ints["recordings."+r.Status]++
		case "failed":
			u.ints["recordings.failed"]++
		}
		if r.Watched {
			u.ints["recordings.watched"]++
		}
	}
	u.bools["auto_hdhomerun"] = st.AutoHDHomeRun
	u.bools["detect_commercials"] = st.DetectCommercials
	u.bools["cut_commercials"] = st.CutCommercials
	u.bools["min_free_set"] = st.MinFreeGB > 0
	u.bools["comskip"] = comskipPath() != ""
	u.bools["gpu"] = deviceExists("/dev/dri/renderD128")
	u.bools["api_key"] = a.apiKey != ""
	convert := st.Convert
	if convert == "" {
		convert = "off"
	}

	usageCounts.Lock()
	day := usageCounts.kinds
	usageCounts.kinds = map[string]int{}
	usageCounts.Unlock()
	var used []string
	for k, n := range day {
		u.ints["events."+strings.ToLower(k)] = n
		used = append(used, fmt.Sprintf("%s %d", k, n))
	}
	sort.Strings(used)

	u.text = fmt.Sprintf("Usage: daily summary · %s · %d HDHomeRun, %d M3U sources · %d channels · %d recordings, %d scheduled, %d rules · convert %s · events today: %s",
		runtime.GOARCH, kinds["hdhomerun"], kinds["m3u"], channels, u.ints["recordings.done"],
		u.ints["recordings.scheduled"], u.ints["rules"], convert, strings.Join(used, ", "))
	u.ints["convert."+convert] = 1
	return u
}

func (a *App) sendUsage() {
	if !usageOn() {
		return
	}
	u := a.usage()
	e := sentryLog.Info().String("kind", "USAGE").String("install", a.installID()).
		String("arch", runtime.GOARCH).String("version", version)
	for k, v := range u.ints {
		e = e.Int(k, v)
	}
	for k, v := range u.bools {
		e = e.Bool(k, v)
	}
	e.Emit(u.text)
}
