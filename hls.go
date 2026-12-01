package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/binary"
	"encoding/hex"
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
	key *hlsKey // AES-128 encrypted (nil: not encrypted)
}

// hlsKey: a segment's AES-128 key (#EXT-X-KEY): where to get it, and its IV if the playlist gives
// one (otherwise the IV is the segment's sequence number).
type hlsKey struct {
	uri string
	iv  []byte
}

type hlsPlaylist struct {
	master   bool
	variants []hlsVariant
	target   time.Duration // longest segment
	segments []hlsSegment
	initURI  string // fMP4 streams: the init segment (#EXT-X-MAP)
	drm      string // encryption the DVR can't undo (SAMPLE-AES, DRM systems)
	ended    bool
}

type hlsVariant struct {
	uri       string
	bandwidth int
}

var uriAttr = regexp.MustCompile(`URI="([^"]*)"`)
var methodAttr = regexp.MustCompile(`METHOD=([A-Za-z0-9-]+)`)
var ivAttr = regexp.MustCompile(`IV=0[xX]([0-9a-fA-F]+)`)
var bandwidthAttr = regexp.MustCompile(`(?:^|,)BANDWIDTH=(\d+)`)

// parseHLS reads a playlist; links are made absolute against base.
func parseHLS(body string, base *url.URL) hlsPlaylist {
	var p hlsPlaylist
	p.target = 6 * time.Second
	seq := int64(0)
	pendingBW := -1
	var key *hlsKey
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
			method := ""
			if m := methodAttr.FindStringSubmatch(line); m != nil {
				method = strings.ToUpper(m[1])
			}
			switch method {
			case "NONE":
				key = nil
			case "AES-128":
				key = &hlsKey{}
				if m := uriAttr.FindStringSubmatch(line); m != nil {
					key.uri = resolve(base, m[1])
				}
				if m := ivAttr.FindStringSubmatch(line); m != nil {
					if b, err := hex.DecodeString(fmt.Sprintf("%032s", m[1])); err == nil && len(b) == 16 {
						key.iv = b
					}
				}
			default:
				p.drm = method
			}
		case line == "#EXT-X-ENDLIST":
			p.ended = true
		case strings.HasPrefix(line, "#"):
		default:
			if pendingBW >= 0 {
				p.variants = append(p.variants, hlsVariant{uri: resolve(base, line), bandwidth: pendingBW})
				pendingBW = -1
			} else {
				p.segments = append(p.segments, hlsSegment{seq: seq, uri: resolve(base, line), key: key})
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
func copyMediaSegment(ctx context.Context, s hlsSegment, keys *keyCache, w io.Writer) (n int64, skipped int, err error) {
	var buf bytes.Buffer
	if _, err = copySegment(ctx, s.uri, &buf); err != nil && buf.Len() == 0 {
		return 0, 0, err
	}
	b := buf.Bytes()
	if s.key != nil {
		if b, err = keys.decrypt(ctx, s, b); err != nil {
			return 0, 0, err
		}
	}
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

// keyCache holds a stream's AES-128 keys (providers change them now and then).
type keyCache struct {
	m map[string][]byte
}

// decrypt undoes a segment's AES-128 encryption (AES-CBC with PKCS#7 padding, as HLS specifies).
func (k *keyCache) decrypt(ctx context.Context, s hlsSegment, b []byte) ([]byte, error) {
	key, ok := k.m[s.key.uri]
	if !ok {
		var buf bytes.Buffer
		if _, err := copySegment(ctx, s.key.uri, &limitWriter{w: &buf, n: 64}); err != nil {
			return nil, fmt.Errorf("the stream's key: %w", err)
		}
		if buf.Len() != 16 {
			return nil, fmt.Errorf("the stream's key is %d bytes, not 16", buf.Len())
		}
		key = buf.Bytes()
		if len(k.m) > 32 {
			clear(k.m)
		}
		k.m[s.key.uri] = key
	}
	if len(b) == 0 || len(b)%aes.BlockSize != 0 {
		return nil, fmt.Errorf("an encrypted segment of %d bytes isn't whole blocks", len(b))
	}
	iv := s.key.iv
	if iv == nil {
		iv = make([]byte, 16)
		binary.BigEndian.PutUint64(iv[8:], uint64(s.seq))
	}
	c, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	out := make([]byte, len(b))
	cipher.NewCBCDecrypter(c, iv).CryptBlocks(out, b)
	if pad := int(out[len(out)-1]); pad >= 1 && pad <= aes.BlockSize && pad <= len(out) {
		out = out[:len(out)-pad]
	}
	return out, nil
}

// limitWriter accepts up to n bytes and fails after.
type limitWriter struct {
	w io.Writer
	n int
}

func (l *limitWriter) Write(p []byte) (int, error) {
	if len(p) > l.n {
		return 0, errors.New("too large")
	}
	l.n -= len(p)
	return l.w.Write(p)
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
	if p.drm != "" {
		return fmt.Errorf("this stream is protected (%s), which the DVR can't record", p.drm)
	}
	keys := &keyCache{m: map[string][]byte{}}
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
				n, skipped, err = copyMediaSegment(ctx, s, keys, tw)
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if tw.err != nil {
				return tw.err // the viewer went away, or the disk is full
			}
			if err != nil && n == 0 {
				n, skipped, _ = copyMediaSegment(ctx, s, keys, tw) // once more, then move on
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
