package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// HLS: most IPTV providers (Pluto, Xtream ".m3u8" links…) send a playlist that lists short video
// segments, not one continuous stream. The DVR handles them two ways:
//
//   - copyHLS follows the playlist and writes the segments one after another, giving one continuous
//     stream: for recordings, and for players that ask for /live/<id>.
//   - hlsPlaylist hands a player the provider's playlist with every link made absolute, so the
//     player (Live TV Home asks for /live/<id>.m3u8) streams it the normal HLS way.

// isHLS tells from the address, content type or first bytes that a response is an HLS playlist.
func isHLS(u *url.URL, contentType string, head []byte) bool {
	ct := strings.ToLower(contentType)
	return strings.HasSuffix(strings.ToLower(u.Path), ".m3u8") || strings.Contains(ct, "mpegurl") ||
		strings.HasPrefix(strings.TrimSpace(string(head)), "#EXTM3U")
}

type hlsSegment struct {
	seq int64
	uri string
}

type hlsPlaylist struct {
	master    bool
	variants  []hlsVariant
	target    time.Duration // longest segment
	segments  []hlsSegment
	initURI   string // fMP4 streams: the init segment (#EXT-X-MAP)
	encrypted bool
	ended     bool
}

type hlsVariant struct {
	uri       string
	bandwidth int
}

var uriAttr = regexp.MustCompile(`URI="([^"]*)"`)
var bandwidthAttr = regexp.MustCompile(`(?:^|,)BANDWIDTH=(\d+)`)

// parseHLS reads a playlist; links are made absolute against base.
func parseHLS(body string, base *url.URL) hlsPlaylist {
	var p hlsPlaylist
	p.target = 6 * time.Second
	seq := int64(0)
	pendingBW := -1
	for _, raw := range strings.Split(body, "\n") {
		line := strings.TrimSpace(raw)
		switch {
		case line == "":
		case strings.HasPrefix(line, "#EXT-X-STREAM-INF:"):
			p.master = true
			pendingBW = 0
			if m := bandwidthAttr.FindStringSubmatch(line[len("#EXT-X-STREAM-INF:"):]); m != nil {
				pendingBW, _ = strconv.Atoi(m[1])
			}
		case strings.HasPrefix(line, "#EXT-X-TARGETDURATION:"):
			if n, err := strconv.Atoi(strings.TrimSpace(line[len("#EXT-X-TARGETDURATION:"):])); err == nil && n > 0 {
				p.target = time.Duration(n) * time.Second
			}
		case strings.HasPrefix(line, "#EXT-X-MEDIA-SEQUENCE:"):
			seq, _ = strconv.ParseInt(strings.TrimSpace(line[len("#EXT-X-MEDIA-SEQUENCE:"):]), 10, 64)
		case strings.HasPrefix(line, "#EXT-X-MAP:"):
			if m := uriAttr.FindStringSubmatch(line); m != nil {
				p.initURI = resolve(base, m[1])
			}
		case strings.HasPrefix(line, "#EXT-X-KEY:"):
			if !strings.Contains(line, "METHOD=NONE") {
				p.encrypted = true
			}
		case line == "#EXT-X-ENDLIST":
			p.ended = true
		case strings.HasPrefix(line, "#"):
		default:
			if pendingBW >= 0 {
				p.variants = append(p.variants, hlsVariant{uri: resolve(base, line), bandwidth: pendingBW})
				pendingBW = -1
			} else {
				p.segments = append(p.segments, hlsSegment{seq: seq, uri: resolve(base, line)})
				seq++
			}
		}
	}
	return p
}

func resolve(base *url.URL, ref string) string {
	r, err := url.Parse(strings.TrimSpace(ref))
	if err != nil {
		return ref
	}
	return base.ResolveReference(r).String()
}

// fetchText gets a playlist and the address it came from (after any redirect).
func fetchText(ctx context.Context, u string) (string, *url.URL, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return "", nil, err
	}
	req.Header.Set("User-Agent", "LiveTVHomeDVR/"+version)
	c, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	resp, err := apiClient.Do(req.WithContext(c))
	if err != nil {
		return "", nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", nil, fmt.Errorf("playlist: HTTP %d", resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	return string(b), resp.Request.URL, err
}

// tsStart finds where the MPEG-TS packets start in a segment: a sync byte (0x47) with more at
// +188 and +376. -1: it isn't MPEG-TS (fMP4, or packed audio).
func tsStart(b []byte) int {
	for i := 0; i+376 < len(b) && i < 64<<10; i++ {
		if b[i] == 0x47 && b[i+188] == 0x47 && b[i+376] == 0x47 {
			return i
		}
	}
	return -1
}

// copyMediaSegment writes one segment, leaving out anything ahead of its video. Some providers put
// a fake image header (PNG, JPEG…) or ID3 tags in front; players that open each segment on its own
// skip it, but in one joined stream it breaks the video ("Invalid data found"). skipped: the bytes
// left out, or -1 if the segment isn't MPEG-TS (then it's written as it is).
func copyMediaSegment(ctx context.Context, u string, w io.Writer) (n int64, skipped int, err error) {
	var buf bytes.Buffer
	if _, err = copySegment(ctx, u, &buf); err != nil && buf.Len() == 0 {
		return 0, 0, err
	}
	b := buf.Bytes()
	skipped = tsStart(b)
	if skipped > 0 {
		b = b[skipped:]
	}
	m, werr := w.Write(b)
	if werr != nil {
		return int64(m), skipped, werr
	}
	return int64(m), skipped, err
}

// copySegment writes one segment; returns the bytes written.
func copySegment(ctx context.Context, u string, w io.Writer) (int64, error) {
	c, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(c, "GET", u, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("User-Agent", "LiveTVHomeDVR/"+version)
	resp, err := streamClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return 0, fmt.Errorf("segment: HTTP %d", resp.StatusCode)
	}
	return io.Copy(w, resp.Body)
}

// copyHLS follows a live HLS playlist (body, from base) and writes its segments to w, in order,
// until ctx ends or the stream does. It picks the best quality on offer and starts a few segments
// back from the live point.
func copyHLS(ctx context.Context, body string, base *url.URL, w io.Writer, onBytes func(int64)) error {
	p := parseHLS(body, base)
	if p.master {
		if len(p.variants) == 0 {
			return errors.New("the HLS playlist lists no streams")
		}
		best := p.variants[0]
		for _, v := range p.variants {
			if v.bandwidth > best.bandwidth {
				best = v
			}
		}
		text, from, err := fetchText(ctx, best.uri)
		if err != nil {
			return err
		}
		p = parseHLS(text, from)
		base = from
	}
	if p.encrypted {
		return errors.New("this HLS stream is encrypted, which the DVR can't record yet")
	}
	playlistURL := base.String()
	var last int64 = -1
	if n := len(p.segments); n > 3 && !p.ended {
		last = p.segments[n-4].seq // start three segments back from live
	}
	initDone := ""
	lastNew := time.Now()
	told := false // the event log has been told what the segments look like
	tw := &trackWriter{w: w}
	for ctx.Err() == nil {
		if p.initURI != "" && p.initURI != initDone {
			n, err := copySegment(ctx, p.initURI, tw)
			if tw.err != nil {
				return tw.err
			}
			if err != nil {
				return err
			}
			initDone = p.initURI
			if onBytes != nil {
				onBytes(n)
			}
		}
		for _, s := range p.segments {
			if s.seq <= last {
				continue
			}
			var skipped int
			var n int64
			var err error
			if p.initURI != "" { // fMP4: the segments follow their init segment as they are
				n, err = copySegment(ctx, s.uri, tw)
			} else {
				n, skipped, err = copyMediaSegment(ctx, s.uri, tw)
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if tw.err != nil {
				return tw.err // the viewer went away, or the disk is full
			}
			if err != nil && n == 0 {
				n, skipped, _ = copyMediaSegment(ctx, s.uri, tw) // once more, then move on
				if tw.err != nil {
					return tw.err
				}
			}
			if n > 0 && !told {
				told = true
				switch {
				case p.initURI != "":
					ev("HLS", "%s: fMP4 segments", hostOf(s.uri))
				case skipped > 0:
					ev("HLS", "%s: left out %d bytes ahead of the video in each segment", hostOf(s.uri), skipped)
				case skipped < 0:
					ev("WARN", "%s: the segments aren't MPEG-TS video", hostOf(s.uri))
				}
			}
			last = s.seq
			if n > 0 {
				lastNew = time.Now()
				if onBytes != nil {
					onBytes(n)
				}
			}
		}
		if p.ended {
			return errors.New("the stream ended")
		}
		if time.Since(lastNew) > 3*p.target+20*time.Second {
			return errors.New("no new video from the provider")
		}
		wait := p.target / 2
		if wait < time.Second {
			wait = time.Second
		}
		sleepCtx(ctx, wait)
		text, from, err := fetchText(ctx, playlistURL)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			continue // a missed refresh: try again next round
		}
		p = parseHLS(text, from)
	}
	return ctx.Err()
}

// trackWriter remembers a write error, to tell "the viewer or disk failed" from "a segment failed".
type trackWriter struct {
	w   io.Writer
	err error
}

func (t *trackWriter) Write(p []byte) (int, error) {
	n, err := t.w.Write(p)
	if err != nil && t.err == nil {
		t.err = err
	}
	return n, err
}

// rewriteHLS makes every link in a playlist absolute, so a player can use it from the DVR's address.
func rewriteHLS(body string, base *url.URL) string {
	var b strings.Builder
	sc := bufio.NewScanner(strings.NewReader(body))
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	for sc.Scan() {
		line := sc.Text()
		t := strings.TrimSpace(line)
		switch {
		case t == "":
		case strings.HasPrefix(t, "#"):
			line = uriAttr.ReplaceAllStringFunc(line, func(m string) string {
				return `URI="` + resolve(base, uriAttr.FindStringSubmatch(m)[1]) + `"`
			})
		default:
			line = resolve(base, t)
		}
		b.WriteString(line)
		b.WriteByte('\n')
	}
	return b.String()
}
