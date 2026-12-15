// Live TV Home DVR: records over-the-air and IPTV channels and serves live TV and recordings to
// Live TV Home (and anything that plays an M3U playlist with an XMLTV guide).
//
// Everything is in one small program with no outside libraries, so the Docker image runs on a
// 1-2 GB NAS or a Raspberry Pi. State is a few JSON files in the config folder.
package main

import (
	"context"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// version is set at build time (-ldflags "-X main.version=1.0.0").
var version = "dev"

// App holds everything the server knows.
type App struct {
	cfgDir, recDir string
	apiKey         string

	mu        sync.RWMutex
	settings  Settings
	channels  []*Channel          // in channel-number order
	byID      map[string]*Channel // channel id → channel
	guide     map[string][]Airing // channel id → airings, oldest first
	srcStatus map[string]*SourceStatus

	tuners  *Tuners
	recs    *RecStore
	rules   *RuleStore
	ctx     context.Context // the server's lifetime: recordings run under this, not a web request's
	started time.Time
	refresh chan struct{} // ask the refresh loop to reload now
	loaded  atomic.Bool   // the channel list has loaded once (recordings wait for it at startup)
	listen  string        // the address served on (browser playback reads live TV from it)

	myFavs map[string]bool // channel id → favorite or not, as chosen in the DVR (myfavorites.go); under mu
	favMu  sync.Mutex      // one favorites change at a time
}

func env(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

func main() {
	log.SetFlags(log.Ldate | log.Ltime)
	initTelemetry()
	defer flushTelemetry()
	a := &App{
		cfgDir:    env("DVR_CONFIG", "/config"),
		recDir:    env("DVR_RECORDINGS", "/recordings"),
		apiKey:    os.Getenv("DVR_API_KEY"),
		byID:      map[string]*Channel{},
		guide:     map[string][]Airing{},
		srcStatus: map[string]*SourceStatus{},
		tuners:    newTuners(),
		started:   time.Now(),
		refresh:   make(chan struct{}, 1),
	}
	listen := env("DVR_LISTEN", ":8866")
	// DVR_DNS=host:53 uses that DNS server instead of /etc/resolv.conf (for systems without one).
	if dns := os.Getenv("DVR_DNS"); dns != "" {
		net.DefaultResolver = &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, dns)
		}}
	}
	for _, d := range []string{a.cfgDir, a.recDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			fatalf("Can't use folder %s: %v", d, err)
		}
	}
	a.settings = defaultSettings()
	if err := loadJSON(a.settingsPath(), &a.settings); err != nil {
		fatalf("Can't read %s: %v", a.settingsPath(), err)
	}
	a.recs = newRecStore(filepath.Join(a.cfgDir, "recordings.json"))
	if err := a.recs.load(); err != nil {
		fatalf("Can't read the recordings list: %v", err)
	}
	if err := a.loadCodecs(); err != nil {
		fatalf("Can't read %s: %v", a.codecsPath(), err)
	}
	if err := a.loadFavorites(); err != nil {
		fatalf("Can't read %s: %v", a.favoritesPath(), err)
	}
	a.rules = newRuleStore(filepath.Join(a.cfgDir, "rules.json"))
	if err := a.rules.load(); err != nil {
		fatalf("Can't read the series rules: %v", err)
	}

	log.Printf("Live TV Home DVR %s · config %s · recordings %s · listening on %s", version, a.cfgDir, a.recDir, listen)
	if a.apiKey == "" {
		log.Printf("No DVR_API_KEY set: anyone on your network can use this server")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	a.ctx = ctx

	a.sortIntoKindFolders() // before anything records or reads the files
	go func() { defer crashReport(); a.refreshLoop(ctx) }()
	go func() { defer crashReport(); a.schedulerLoop(ctx) }()
	go func() { defer crashReport(); a.postLoop(ctx) }()
	go func() { defer crashReport(); a.watchReaper(ctx) }()
	go func() { defer crashReport(); a.favoritesLoop(ctx) }()
	go func() { defer crashReport(); a.codecLoop(ctx) }()
	go func() { defer crashReport(); a.usageLoop(ctx) }()
	go func() {
		defer crashReport()
		select { // posters for shows recorded before there were posters, once things have settled
		case <-ctx.Done():
			return
		case <-time.After(time.Minute):
		}
		a.backfillPosters(ctx)
	}()

	a.listen = listen
	srv := &http.Server{Addr: listen, Handler: withTelemetry(a.routes()), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			fatalf("Web server stopped: %v", err)
		}
	}()

	<-ctx.Done()
	log.Printf("Stopping: finishing recordings in progress cleanly")
	a.stopAllRecordings()
	shut, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(shut)
	a.recs.save()
}
