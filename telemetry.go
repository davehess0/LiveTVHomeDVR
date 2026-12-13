package main

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/getsentry/sentry-go"
	sentryhttp "github.com/getsentry/sentry-go/http"
)

// Error reports and logs go to the developer's Sentry project (livetv-dvr-server): crashes, the
// event log's lines (as Sentry logs), its WARN lines (as issues), and a sample of API request
// traces. Addresses are cut to their host first, so playlist passwords, tokens and API keys never
// leave the server (see scrub). SENTRY_DSN overrides the project; SENTRY_DSN=off turns it off.
const defaultDSN = "https://fd863eac54f7e14c3ce337e5649e12d9@o4512524403736576.ingest.us.sentry.io/4512524417957888"

var sentryOn bool
var sentryLog sentry.Logger

func initTelemetry() {
	dsn := env("SENTRY_DSN", defaultDSN)
	if strings.EqualFold(dsn, "off") || dsn == "" {
		log.Printf("Error reporting is off (SENTRY_DSN=off)")
		return
	}
	environment, rate := "production", 0.1
	if version == "dev" {
		environment, rate = "development", 1.0 // every trace while developing
	}
	err := sentry.Init(sentry.ClientOptions{
		Dsn:              dsn,
		Release:          "livetvhomedvr@" + version,
		Environment:      environment,
		EnableTracing:    true,
		TracesSampleRate: rate,
		SendDefaultPII:   false,
		BeforeSend: func(e *sentry.Event, _ *sentry.EventHint) *sentry.Event {
			e.Message = scrub(e.Message)
			for i := range e.Exception {
				e.Exception[i].Value = scrub(e.Exception[i].Value)
			}
			if e.Request != nil {
				e.Request.URL = scrub(e.Request.URL)
				e.Request.QueryString = ""
				e.Request.Cookies = ""
				e.Request.Headers = nil
			}
			return e
		},
		BeforeSendLog: func(l *sentry.Log) *sentry.Log {
			l.Body = scrub(l.Body)
			return l
		},
		BeforeBreadcrumb: func(b *sentry.Breadcrumb, _ *sentry.BreadcrumbHint) *sentry.Breadcrumb {
			b.Message = scrub(b.Message)
			if u, ok := b.Data["url"].(string); ok {
				b.Data["url"] = scrub(u)
			}
			return b
		},
	})
	if err != nil {
		log.Printf("Error reporting didn't start: %v", err)
		return
	}
	sentryOn = true
	sentryLog = sentry.NewLogger(context.Background())
}

// flushTelemetry sends what's queued (on shutdown, and before a crash ends the process).
func flushTelemetry() {
	if sentryOn {
		sentry.Flush(3 * time.Second)
	}
}

// report sends an event-log line: every line as a Sentry log, WARN lines also as an issue (grouped
// by their wording with the numbers and names that vary taken out).
func report(kind, text string, issue bool) {
	if !sentryOn {
		return
	}
	text = scrub(text)
	switch kind {
	case "WARN":
		sentryLog.Warn().String("kind", kind).Emit(text)
		if !issue {
			return
		}
		sentry.WithScope(func(s *sentry.Scope) {
			s.SetLevel(sentry.LevelWarning)
			s.SetTag("kind", kind)
			s.SetFingerprint([]string{"event-log", groupKey(text)})
			sentry.CaptureMessage(text)
		})
	default:
		sentryLog.Info().String("kind", kind).Emit(text)
	}
}

// crashReport, deferred at the top of a goroutine: a panic is sent to Sentry, then carries on
// (ending the process, as before; Docker restarts it).
func crashReport() {
	if r := recover(); r != nil {
		if sentryOn {
			sentry.CurrentHub().Recover(r)
			flushTelemetry()
		}
		panic(r)
	}
}

// fatalf: log.Fatalf, after telling Sentry why.
func fatalf(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	if sentryOn {
		sentry.CaptureMessage(scrub(msg))
		flushTelemetry()
	}
	log.Fatal(msg)
}

// withTelemetry traces and reports errors for the API (/api/…). Streams (/live, /watch) and files
// go straight through: they're long-lived, and they need the response unwrapped to stream.
func withTelemetry(h http.Handler) http.Handler {
	if !sentryOn {
		return h
	}
	api := sentryhttp.New(sentryhttp.Options{Repanic: true, Timeout: 3 * time.Second}).Handle(h)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			api.ServeHTTP(w, r)
			return
		}
		h.ServeHTTP(w, r)
	})
}

var (
	urlRe    = regexp.MustCompile(`(?i)\b(https?|rtsp|rtmp|udp)://[^\s"'<>]+`)
	keyRe    = regexp.MustCompile(`(?i)\b(api[_-]?key|token|password|passwd|pass|pwd|username|user|deviceauth)(["']?\s*[:=]\s*["']?)[^\s&"',]+`)
	digitsRe = regexp.MustCompile(`\d+(\.\d+)*`)
	hexRe    = regexp.MustCompile(`\b[0-9a-f]{12,}\b`)
)

// scrub cuts every address to scheme://host (the path and query can hold an IPTV username and
// password, or a token), and masks key=value secrets.
func scrub(s string) string {
	s = urlRe.ReplaceAllStringFunc(s, func(u string) string {
		i := strings.Index(u, "://")
		rest := u[i+3:]
		if j := strings.IndexAny(rest, "/?#"); j >= 0 {
			rest = rest[:j] + "/…"
		}
		if at := strings.LastIndex(rest, "@"); at >= 0 {
			rest = rest[at+1:]
		}
		return u[:i+3] + rest
	})
	return keyRe.ReplaceAllString(s, "$1$2•••")
}

// groupKey: the wording of an event-log line without what varies (numbers, ids, channel names
// after the first few words), so the same problem on different channels is one issue.
func groupKey(s string) string {
	s = hexRe.ReplaceAllString(s, "#")
	s = digitsRe.ReplaceAllString(s, "#")
	if len(s) > 80 {
		s = s[:80]
	}
	return s
}
