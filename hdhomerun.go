package main

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"io"
	"log"
	"net"
	"net/http"
	"strings"
	"time"
)

var apiClient = &http.Client{Timeout: 30 * time.Second}

func getJSON(ctx context.Context, url string, v any) error {
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "LiveTVHomeDVR/"+version)
	resp, err := apiClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("%s answered HTTP %d", hostOf(url), resp.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 32<<20)).Decode(v)
}

func hostOf(u string) string {
	u = strings.TrimPrefix(strings.TrimPrefix(u, "http://"), "https://")
	if i := strings.IndexAny(u, "/?"); i >= 0 {
		u = u[:i]
	}
	return u
}

type hdhrDiscover struct {
	FriendlyName string
	ModelNumber  string
	DeviceID     string
	DeviceAuth   string
	BaseURL      string
	LineupURL    string
	TunerCount   int
}

type hdhrLineup struct {
	GuideNumber string
	GuideName   string
	HD          int
	DRM         int
	Favorite    int
	URL         string
}

type hdhrGuideChannel struct {
	GuideNumber string
	ImageURL    string
	Guide       []struct {
		StartTime     int64
		EndTime       int64
		Title         string
		EpisodeTitle  string
		EpisodeNumber string
		Synopsis      string
		ImageURL      string
		SeriesID      string
		First         int
		Filter        []string
	}
}

// loadHDHomeRun reads a tuner's channels, and 24 hours of guide from HDHomeRun's free guide service.
func loadHDHomeRun(ctx context.Context, s Source) ([]*Channel, map[string][]Airing, int, error) {
	base := strings.TrimRight(s.URL, "/")
	var d hdhrDiscover
	if err := getJSON(ctx, base+"/discover.json", &d); err != nil {
		return nil, nil, 0, fmt.Errorf("tuner didn't answer: %w", err)
	}
	if d.LineupURL == "" {
		d.LineupURL = base + "/lineup.json"
	}
	var lineup []hdhrLineup
	if err := getJSON(ctx, d.LineupURL, &lineup); err != nil {
		return nil, nil, 0, fmt.Errorf("channel list: %w", err)
	}
	byNumber := map[string]*Channel{}
	var out []*Channel
	for _, l := range lineup {
		if l.URL == "" {
			continue
		}
		c := &Channel{
			ID:         "hdhr-" + d.DeviceID + "-" + l.GuideNumber,
			Number:     l.GuideNumber,
			Name:       l.GuideName,
			HD:         l.HD == 1,
			Favorite:   l.Favorite == 1,
			Source:     s.ID,
			SourceName: s.Name,
			Upstream:   l.URL,
		}
		if l.DRM == 1 {
			c.Group = "Copy-protected (can't be recorded)"
		}
		byNumber[l.GuideNumber] = c
		out = append(out, c)
	}

	guide := map[string][]Airing{}
	if d.DeviceAuth != "" {
		var g []hdhrGuideChannel
		err := getJSON(ctx, "https://api.hdhomerun.com/api/guide?Duration=24&DeviceAuth="+d.DeviceAuth, &g)
		if err != nil {
			log.Printf("%s: no guide (%v)", s.Name, err)
		}
		for _, gc := range g {
			c := byNumber[gc.GuideNumber]
			if c == nil {
				continue
			}
			if c.Logo == "" {
				c.Logo = gc.ImageURL
			}
			for _, p := range gc.Guide {
				guide[c.ID] = append(guide[c.ID], Airing{
					Start: p.StartTime, End: p.EndTime, Title: p.Title, EpisodeTitle: p.EpisodeTitle,
					Episode: p.EpisodeNumber, Synopsis: p.Synopsis, Image: p.ImageURL, SeriesID: p.SeriesID,
					First: p.First == 1, Categories: p.Filter,
				})
			}
		}
	}
	return out, guide, d.TunerCount, nil
}

// addFoundTuners looks for HDHomeRun tuners and adds any new one as a source (and follows one
// whose address changed).
func (a *App) addFoundTuners(ctx context.Context) {
	found := findHDHomeRuns(ctx)
	changed := false
	a.mu.Lock()
	for _, d := range found {
		known := false
		for i := range a.settings.Sources {
			s := &a.settings.Sources[i]
			if s.Kind == "hdhomerun" && (s.Device == d.DeviceID || strings.TrimRight(s.URL, "/") == d.BaseURL) {
				known = true
				if s.Device == d.DeviceID && strings.TrimRight(s.URL, "/") != d.BaseURL {
					log.Printf("%s moved to %s", s.Name, d.BaseURL)
					s.URL = d.BaseURL
					changed = true
				}
				if s.Device == "" {
					s.Device = d.DeviceID
					changed = true
				}
			}
		}
		if !known {
			name := d.FriendlyName
			if name == "" {
				name = "HDHomeRun"
			}
			a.settings.Sources = append(a.settings.Sources, Source{
				ID: "hdhr-" + d.DeviceID, Kind: "hdhomerun", Name: name + " " + d.DeviceID, URL: d.BaseURL, Device: d.DeviceID,
			})
			ev("GUIDE", "found %s %s at %s · added as a source", name, d.DeviceID, d.BaseURL)
			changed = true
		}
	}
	a.mu.Unlock()
	if changed {
		if err := a.saveSettings(); err != nil {
			log.Printf("Can't save settings: %v", err)
		}
	}
}

// findHDHomeRuns asks the local network (the way HDHomeRun's own apps do: a UDP broadcast to port
// 65001, which needs the container on the host network), then HDHomeRun's cloud, which lists the
// tuners behind this home's internet address. Only tuners count, not DVR storage engines.
func findHDHomeRuns(ctx context.Context) []hdhrDiscover {
	urls := map[string]bool{}
	for _, u := range udpDiscover(1500 * time.Millisecond) {
		urls[u] = true
	}
	local := len(urls)
	var cloud []struct{ BaseURL, LineupURL string }
	if err := getJSON(ctx, "https://ipv4-api.hdhomerun.com/discover", &cloud); err == nil {
		for _, c := range cloud {
			if c.BaseURL != "" && c.LineupURL != "" {
				urls[strings.TrimRight(c.BaseURL, "/")] = true
			}
		}
	} else {
		log.Printf("HDHomeRun lookup online didn't work (%v)", err)
	}
	if len(urls) == 0 {
		log.Printf("No HDHomeRun found on the network (%d answered the broadcast). Add one by address under Sources, "+
			"or run the container with host networking.", local)
	}
	var out []hdhrDiscover
	seen := map[string]bool{}
	for u := range urls {
		var d hdhrDiscover
		if err := getJSON(ctx, u+"/discover.json", &d); err != nil || d.LineupURL == "" || seen[d.DeviceID] {
			continue
		}
		seen[d.DeviceID] = true
		if d.BaseURL == "" {
			d.BaseURL = u
		}
		d.BaseURL = strings.TrimRight(d.BaseURL, "/")
		out = append(out, d)
	}
	return out
}

// HDHomeRun discovery protocol: [type u16][length u16][tags…][CRC-32 little-endian]; each tag is
// [tag u8][length (1-2 bytes)][value].
const (
	hdhrDiscoverReq   = 0x0002
	hdhrDiscoverReply = 0x0003
	hdhrTagDeviceType = 0x01
	hdhrTagDeviceID   = 0x02
	hdhrTagBaseURL    = 0x2A
)

func udpDiscover(wait time.Duration) []string {
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{})
	if err != nil {
		return nil
	}
	defer conn.Close()
	payload := []byte{hdhrTagDeviceType, 4, 0xFF, 0xFF, 0xFF, 0xFF, hdhrTagDeviceID, 4, 0xFF, 0xFF, 0xFF, 0xFF}
	pkt := make([]byte, 4, 4+len(payload)+4)
	binary.BigEndian.PutUint16(pkt[0:], hdhrDiscoverReq)
	binary.BigEndian.PutUint16(pkt[2:], uint16(len(payload)))
	pkt = append(pkt, payload...)
	pkt = binary.LittleEndian.AppendUint32(pkt, crc32.ChecksumIEEE(pkt))
	if _, err := conn.WriteToUDP(pkt, &net.UDPAddr{IP: net.IPv4bcast, Port: 65001}); err != nil {
		return nil
	}
	var out []string
	buf := make([]byte, 2048)
	deadline := time.Now().Add(wait)
	for {
		_ = conn.SetReadDeadline(deadline)
		n, from, err := conn.ReadFromUDP(buf)
		if err != nil {
			return out
		}
		if u := parseDiscoverReply(buf[:n], from.IP.String()); u != "" {
			out = append(out, u)
		}
	}
}

// parseDiscoverReply returns the device's web address from a discovery reply ("" if it isn't one).
func parseDiscoverReply(p []byte, ip string) string {
	if len(p) < 8 || binary.BigEndian.Uint16(p) != hdhrDiscoverReply {
		return ""
	}
	n := int(binary.BigEndian.Uint16(p[2:]))
	if 4+n+4 > len(p) || crc32.ChecksumIEEE(p[:4+n]) != binary.LittleEndian.Uint32(p[4+n:]) {
		return ""
	}
	tags := p[4 : 4+n]
	base := ""
	for len(tags) >= 2 {
		tag := tags[0]
		l := int(tags[1])
		hdr := 2
		if l&0x80 != 0 {
			if len(tags) < 3 {
				break
			}
			l = l&0x7F | int(tags[2])<<7
			hdr = 3
		}
		if hdr+l > len(tags) {
			break
		}
		if tag == hdhrTagBaseURL {
			base = string(tags[hdr : hdr+l])
		}
		tags = tags[hdr+l:]
	}
	if base == "" {
		base = "http://" + ip
	}
	return strings.TrimRight(base, "/")
}

// favoritesEvery: how often the tuners' channel lists are checked for favorites added or removed in
// the HDHomeRun app (a full reload, with the guide, is only every couple of hours).
const favoritesEvery = 3 * time.Minute

// favoritesLoop keeps each HDHomeRun channel's Favorite mark up to date, and reloads straight away
// if a tuner's channel list itself changed (a new scan).
func (a *App) favoritesLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(favoritesEvery):
		}
		if a.syncFavorites(ctx) {
			a.requestRefresh()
		}
	}
}

// syncFavorites reads each tuner's lineup and updates the favorites; true if a channel appeared or
// disappeared (then a full reload is needed).
func (a *App) syncFavorites(ctx context.Context) (changed bool) {
	a.mu.RLock()
	var sources []Source
	for _, s := range a.settings.Sources {
		if s.Kind == "hdhomerun" {
			sources = append(sources, s)
		}
	}
	a.mu.RUnlock()
	for _, s := range sources {
		base := strings.TrimRight(s.URL, "/")
		var d hdhrDiscover
		if err := getJSON(ctx, base+"/discover.json", &d); err != nil {
			continue // offline for now: the next full reload says so
		}
		if d.LineupURL == "" {
			d.LineupURL = base + "/lineup.json"
		}
		var lineup []hdhrLineup
		if err := getJSON(ctx, d.LineupURL, &lineup); err != nil {
			continue
		}
		fav := map[string]bool{}
		for _, l := range lineup {
			if l.URL != "" {
				fav["hdhr-"+d.DeviceID+"-"+l.GuideNumber] = l.Favorite == 1
			}
		}
		var added, removed []string
		a.mu.Lock()
		have := 0
		for _, c := range a.channels {
			if c.Source != s.ID {
				continue
			}
			f, ok := fav[c.ID]
			if !ok {
				changed = true // gone from the tuner's list
				continue
			}
			have++
			if f != c.Favorite {
				c.Favorite = f
				if f {
					added = append(added, c.Number+" "+c.Name)
				} else {
					removed = append(removed, c.Number+" "+c.Name)
				}
			}
		}
		a.mu.Unlock()
		if have != len(fav) {
			changed = true // new channels on the tuner
		}
		if len(added) > 0 {
			ev("GUIDE", "%s: favorites added: %s", s.Name, strings.Join(added, ", "))
		}
		if len(removed) > 0 {
			ev("GUIDE", "%s: favorites removed: %s", s.Name, strings.Join(removed, ", "))
		}
	}
	return changed
}
