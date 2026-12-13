package main

import (
	"fmt"
	"log"
	"sync"
	"time"
)

// Event is one line of the event log on the web page: what the server just did.
type Event struct {
	Time int64  `json:"time"`
	Kind string `json:"kind"` // REC · LIVE · GUIDE · DONE · RULE · WARN
	Text string `json:"text"`
}

var events = struct {
	sync.Mutex
	list []Event
}{}

const maxEvents = 200

// ev logs a line and keeps it for the event log (the newest 200). A WARN line is also reported
// as an issue in the error reports.
func ev(kind, format string, args ...any) { logEvent(kind, fmt.Sprintf(format, args...), true) }

// evQuiet is ev for a warning that isn't a bug (a source down): logged and kept, not an issue.
func evQuiet(kind, format string, args ...any) { logEvent(kind, fmt.Sprintf(format, args...), false) }

func logEvent(kind, text string, issue bool) {
	log.Printf("%-5s %s", kind, text)
	events.Lock()
	events.list = append(events.list, Event{Time: time.Now().Unix(), Kind: kind, Text: text})
	if len(events.list) > maxEvents {
		events.list = events.list[len(events.list)-maxEvents:]
	}
	events.Unlock()
	countEvent(kind)
	report(kind, text, issue)
}

// recentEvents returns up to n events, newest first.
func recentEvents(n int) []Event {
	events.Lock()
	defer events.Unlock()
	out := make([]Event, 0, n)
	for i := len(events.list) - 1; i >= 0 && len(out) < n; i-- {
		out = append(out, events.list[i])
	}
	return out
}
