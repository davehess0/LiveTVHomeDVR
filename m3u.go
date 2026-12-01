package main

import (
	"bufio"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// The same rules as the launcher's IptvClient, so a playlist gets the same numbers and guide
// matches whether the TV reads it directly or through this server.

const (
	firstIPTVNumber = 1000
	maxIPTVChannels = 3000
)

var fetchClient = &http.Client{Timeout: 5 * time.Minute}

// fetch opens a playlist or guide, un-gzipping it when it's compressed.
func fetch(ctx context.Context, u string) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "LiveTVHomeDVR/"+version)
	resp, err := fetchClient.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != 200 {
		resp.Body.Close()
		return nil, fmt.Errorf("%s answered HTTP %d", hostOf(u), resp.StatusCode)
	}
	br := bufio.NewReaderSize(resp.Body, 64<<10)
	if magic, _ := br.Peek(2); len(magic) == 2 && magic[0] == 0x1f && magic[1] == 0x8b {
		gz, err := gzip.NewReader(br)
		if err != nil {
			resp.Body.Close()
			return nil, err
		}
		return struct {
			io.Reader
			io.Closer
		}{gz, resp.Body}, nil
	}
	return struct {
		io.Reader
		io.Closer
	}{br, resp.Body}, nil
}

var attrRe = regexp.MustCompile(`([A-Za-z0-9_-]+)="([^"]*)"`)

type m3uEntry struct {
	name, url, tvgID, tvgName, logo, group, chno string
}

// parseM3U reads the entries and the playlist's own guide address (url-tvg / x-tvg-url).
func parseM3U(r io.Reader) ([]m3uEntry, string, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	var out []m3uEntry
	var cur *m3uEntry
	header := ""
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		switch {
		case line == "":
		case strings.HasPrefix(line, "#EXTM3U"):
			a := attrs(line)
			header = firstNonEmpty(a["url-tvg"], a["x-tvg-url"])
			if i := strings.IndexByte(header, ','); i >= 0 { // several guides: use the first
				header = header[:i]
			}
		case strings.HasPrefix(line, "#EXTINF"):
			a := attrs(line)
			title := ""
			// The title follows the last comma that's outside quotes.
			inQ := false
			for i, ch := range line {
				if ch == '"' {
					inQ = !inQ
				} else if ch == ',' && !inQ {
					title = strings.TrimSpace(line[i+1:])
				}
			}
			cur = &m3uEntry{
				name: firstNonEmpty(title, a["tvg-name"], "Channel"), tvgID: a["tvg-id"], tvgName: a["tvg-name"],
				logo: a["tvg-logo"], group: a["group-title"], chno: firstNonEmpty(a["tvg-chno"], a["channel-number"]),
			}
		case strings.HasPrefix(line, "#EXTGRP:"):
			if cur != nil && cur.group == "" {
				cur.group = strings.TrimSpace(line[8:])
			}
		case strings.HasPrefix(line, "#"):
		default:
			if cur != nil && isStreamURL(line) {
				cur.url = line
				out = append(out, *cur)
			}
			cur = nil
		}
	}
	return out, header, sc.Err()
}

func attrs(line string) map[string]string {
	m := map[string]string{}
	for _, x := range attrRe.FindAllStringSubmatch(line, -1) {
		m[strings.ToLower(x[1])] = strings.TrimSpace(x[2])
	}
	return m
}

func isStreamURL(s string) bool {
	u, err := url.Parse(s)
	if err != nil {
		return false
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https", "rtsp", "rtmp", "udp", "rtp":
		return true
	}
	return false
}

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

var nonAlnum = regexp.MustCompile(`[^a-z0-9]`)

func key(s string) string { return nonAlnum.ReplaceAllString(strings.ToLower(s), "") }

var (
	countryPrefix = regexp.MustCompile(`^\s*[a-z]{2,3}\s*[:|\-]\s*`)
	bracketed     = regexp.MustCompile(`[(\[][^)\]]*[)\]]`)
	qualityWords  = regexp.MustCompile(`\b(fhd|uhd|hd|sd|4k|hevc|h265|backup|vip)\b`)
	idSuffix      = regexp.MustCompile(`\.[a-z]{2,3}$`)
)

// loose is a forgiving key for names: "US: BBC America (D) HD" and "BBC America" both give "bbcamerica".
func loose(s string) string {
	t := strings.ToLower(s)
	t = countryPrefix.ReplaceAllString(t, "")
	t = bracketed.ReplaceAllString(t, " ")
	t = qualityWords.ReplaceAllString(t, " ")
	t = idSuffix.ReplaceAllString(t, "")
	return nonAlnum.ReplaceAllString(t, "")
}

// xtreamGuide: Xtream-style providers serve the playlist at .../get.php?username=U&password=P and
// its guide at .../xmltv.php with the same sign-in.
func xtreamGuide(playlist string) string {
	u, err := url.Parse(strings.TrimSpace(playlist))
	if err != nil || !strings.HasSuffix(strings.ToLower(u.Path), "/get.php") {
		return ""
	}
	q := u.Query()
	if q.Get("username") == "" || q.Get("password") == "" {
		return ""
	}
	u.Path = u.Path[:len(u.Path)-len("get.php")] + "xmltv.php"
	u.RawQuery = url.Values{"username": {q.Get("username")}, "password": {q.Get("password")}}.Encode()
	return u.String()
}

// Category is one of a playlist's groups (group-title) and how many channels it has.
type Category struct {
	Name     string `json:"name"` // "" = channels with no group
	Channels int    `json:"channels"`
	Hidden   bool   `json:"hidden"`
}

// categories lists a playlist's groups in the order they first appear, with their channel counts.
func categories(entries []m3uEntry, hidden map[string]bool) []Category {
	idx := map[string]int{}
	var out []Category
	for _, e := range entries {
		i, ok := idx[e.group]
		if !ok {
			i = len(out)
			idx[e.group] = i
			out = append(out, Category{Name: e.group, Hidden: hidden[e.group]})
		}
		out[i].Channels++
	}
	return out
}

// isHLSAddress: a playlist link that ends in .m3u8 (most IPTV, Pluto…).
func isHLSAddress(s string) bool {
	u, err := url.Parse(s)
	return err == nil && strings.HasSuffix(strings.ToLower(u.Path), ".m3u8")
}

// loadM3U reads an IPTV source: its channels (numbered so they don't clash with those in taken),
// its guide, and its categories (all of them, including the ones left out).
func loadM3U(ctx context.Context, s Source, taken map[string]bool) ([]*Channel, map[string][]Airing, []Category, error) {
	body, err := fetch(ctx, s.URL)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("playlist: %w", err)
	}
	entries, header, err := parseM3U(body)
	body.Close()
	if err != nil {
		return nil, nil, nil, fmt.Errorf("playlist: %w", err)
	}
	hidden := map[string]bool{}
	for _, g := range s.Hidden {
		hidden[g] = true
	}
	cats := categories(entries, hidden)
	mine := map[string]bool{} // numbers used by this source so far (taken is filled in by the caller)
	free := func(n string) bool { return !taken[n] && !mine[n] }
	next := firstIPTVNumber
	ids := map[string]int{}
	var out []*Channel
	for _, e := range entries {
		if hidden[e.group] {
			continue
		}
		if len(out) >= maxIPTVChannels {
			break
		}
		num := ""
		if n, err := strconv.ParseFloat(e.chno, 64); err == nil && n > 0 && free(e.chno) {
			num = e.chno
		} else {
			for !free(strconv.Itoa(next)) {
				next++
			}
			num = strconv.Itoa(next)
			next++
		}
		mine[num] = true
		id := "m3u-" + s.ID + "-" + firstNonEmpty(key(e.tvgID), key(e.name), num)
		ids[id]++
		if ids[id] > 1 {
			id += "-" + strconv.Itoa(ids[id])
		}
		c := &Channel{
			ID: id, Number: num, Name: e.name, Logo: e.logo, Group: e.group,
			Source: s.ID, SourceName: s.Name, Upstream: e.url,
			HD:  strings.Contains(strings.ToUpper(e.name), "HD"),
			HLS: isHLSAddress(e.url),
		}
		if e.tvgID != "" {
			c.guideKeys = append(c.guideKeys, "id:"+key(e.tvgID))
		}
		c.guideKeys = append(c.guideKeys, "name:"+loose(firstNonEmpty(e.tvgName, e.name)))
		out = append(out, c)
	}

	guideURL := firstNonEmpty(s.Guide, header, xtreamGuide(s.URL))
	if guideURL == "" || len(out) == 0 {
		return out, nil, cats, nil
	}
	g, err := loadXMLTV(ctx, guideURL, out)
	if err != nil {
		return out, nil, cats, fmt.Errorf("guide (%s): %w", hostOf(guideURL), err)
	}
	return out, g, cats, nil
}
