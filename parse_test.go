package main

import (
	"encoding/binary"
	"hash/crc32"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const samplePlaylist = `#EXTM3U url-tvg="http://example.com/guide.xml.gz,http://example.com/other.xml"
#EXTINF:-1 tvg-id="bbcamerica.us" tvg-name="BBC America" tvg-logo="http://x/l.png" group-title="Entertainment",US: BBC America (D) HD
http://example.com/1.ts
#EXTINF:-1 tvg-chno="7" group-title="News, Weather",Local, "Seven"
http://example.com/7.m3u8
#EXTINF:-1 group-title="Hidden",Shopping
http://example.com/9.ts
#EXTINF:-1,Not a stream
javascript:alert(1)
`

func TestParseM3U(t *testing.T) {
	entries, header, err := parseM3U(strings.NewReader(samplePlaylist))
	if err != nil {
		t.Fatal(err)
	}
	if header != "http://example.com/guide.xml.gz" {
		t.Errorf("guide address = %q", header)
	}
	if len(entries) != 3 {
		t.Fatalf("got %d entries, want 3 (the javascript: line isn't a stream)", len(entries))
	}
	if e := entries[0]; e.tvgID != "bbcamerica.us" || e.group != "Entertainment" || e.name != "US: BBC America (D) HD" {
		t.Errorf("first entry = %+v", e)
	}
	if e := entries[1]; e.chno != "7" || e.group != "News, Weather" || e.name != `"Seven"` {
		t.Errorf("second entry = %+v (title follows the last comma outside quotes)", e)
	}
}

func TestLooseNames(t *testing.T) {
	for in, want := range map[string]string{
		"US: BBC America (D) HD": "bbcamerica",
		"BBC America":            "bbcamerica",
		"bbcamerica.us":          "bbcamerica",
		"UK | Sky News [FHD]":    "skynews",
	} {
		if got := loose(in); got != want {
			t.Errorf("loose(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestXMLTV(t *testing.T) {
	now := time.Date(2026, 11, 30, 18, 0, 0, 0, time.UTC)
	chans := []*Channel{
		{ID: "a", guideKeys: []string{"id:bbcamericaus", "name:bbcamerica"}},
		{ID: "b", guideKeys: []string{"name:localseven"}},
	}
	doc := `<?xml version="1.0"?><tv>
<channel id="bbcamerica.us"><display-name>BBC America</display-name></channel>
<channel id="x7"><display-name>Local Seven</display-name></channel>
<programme start="20261130180000 +0000" stop="20261130190000 +0000" channel="bbcamerica.us">
  <title>Doctor Who</title><sub-title>Blink</sub-title><desc>Don't blink.</desc>
  <episode-num system="xmltv_ns">2.9.</episode-num><new/><category>Drama</category>
</programme>
<programme start="20261130190000" stop="20261130193000" channel="x7"><title>News</title>
  <episode-num system="onscreen">S12E40</episode-num></programme>
<programme start="20261101190000 +0000" stop="20261101193000 +0000" channel="x7"><title>Long gone</title></programme>
</tv>`
	g, err := parseXMLTV(strings.NewReader(doc), chans, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(g["a"]) != 1 || len(g["b"]) != 1 {
		t.Fatalf("got %d and %d airings, want 1 and 1 (the old one is outside the window)", len(g["a"]), len(g["b"]))
	}
	a := g["a"][0]
	if a.Title != "Doctor Who" || a.EpisodeTitle != "Blink" || a.Episode != "S03E10" || !a.First || a.Start != now.Unix() {
		t.Errorf("airing = %+v", a)
	}
	if b := g["b"][0]; b.Episode != "S12E40" || b.Start != now.Add(time.Hour).Unix() {
		t.Errorf("a time with no zone should be UTC; got %+v", b)
	}
}

func TestNumberOrder(t *testing.T) {
	in := []string{"1003", "5.1", "4.10", "4.2", "1000", "13.1"}
	want := []string{"4.2", "4.10", "5.1", "13.1", "1000", "1003"}
	for i := 0; i < len(in); i++ {
		for j := i + 1; j < len(in); j++ {
			if numberLess(in[j], in[i]) {
				in[i], in[j] = in[j], in[i]
			}
		}
	}
	if strings.Join(in, ",") != strings.Join(want, ",") {
		t.Errorf("order = %v, want %v", in, want)
	}
}

func TestDiscoverReply(t *testing.T) {
	url := "http://192.168.1.166:80"
	tags := []byte{hdhrTagDeviceID, 4, 0x10, 0x4C, 0xEB, 0xCF, hdhrTagBaseURL, byte(len(url))}
	tags = append(tags, url...)
	p := binary.BigEndian.AppendUint16(nil, hdhrDiscoverReply)
	p = binary.BigEndian.AppendUint16(p, uint16(len(tags)))
	p = append(p, tags...)
	p = binary.LittleEndian.AppendUint32(p, crc32.ChecksumIEEE(p))
	if got := parseDiscoverReply(p, "192.168.1.166"); got != url {
		t.Errorf("base URL = %q", got)
	}
	p[len(p)-1] ^= 0xFF
	if got := parseDiscoverReply(p, "192.168.1.166"); got != "" {
		t.Errorf("a damaged reply should be ignored, got %q", got)
	}
}

func TestRecordingFile(t *testing.T) {
	r := Recording{Title: "Law & Order: SVU", Episode: "S25E03", EpisodeTitle: "Who/What?", Start: time.Date(2026, 11, 30, 20, 0, 0, 0, time.Local).Unix()}
	got := strings.ReplaceAll(recordingFile(r), "\\", "/")
	want := "TV Shows/Law & Order SVU/Law & Order SVU - S25E03 - WhoWhat (2026-11-30 2000).ts"
	if got != want {
		t.Errorf("file = %q, want %q", got, want)
	}
	m := Recording{Title: "No Country for Old Men", Categories: []string{"Drama", "Movie"}, Start: r.Start}
	got = strings.ReplaceAll(recordingFile(m), "\\", "/")
	want = "Movies/No Country for Old Men/No Country for Old Men (2026-11-30 2000).ts"
	if got != want {
		t.Errorf("file = %q, want %q", got, want)
	}
}

// Recordings from before the Movies and TV Shows folders move into them, posters too, and the
// old folders go once empty.
func TestSortIntoKindFolders(t *testing.T) {
	a := testApp(t, nil)
	put := func(rel, body string) {
		p := filepath.Join(a.recDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	put("No Country for Old Men/No Country for Old Men (2026-12-04 1900).ts", "film")
	put("No Country for Old Men/poster.jpg", "poster")
	put("South Park/South Park - S04E15 (2026-12-01 2000).ts", "ep1")
	put("South Park/South Park - S04E16 (2026-12-01 2030).ts", "ep2")
	put("South Park/poster.jpg", "poster")
	a.recs.items["m"] = &Recording{ID: "m", Title: "No Country for Old Men", Categories: []string{"Movie"}, Status: "done", File: "No Country for Old Men/No Country for Old Men (2026-12-04 1900).ts"}
	a.recs.items["e1"] = &Recording{ID: "e1", Title: "South Park", Status: "done", File: "South Park/South Park - S04E15 (2026-12-01 2000).ts"}
	a.recs.items["e2"] = &Recording{ID: "e2", Title: "South Park", Status: "done", File: "South Park/South Park - S04E16 (2026-12-01 2030).ts"}
	a.recs.items["done"] = &Recording{ID: "done", Title: "Creed III", Categories: []string{"Movie"}, Status: "done", File: "Movies/Creed III/Creed III.ts"}

	a.sortIntoKindFolders()

	for id, want := range map[string]string{
		"m":    "Movies/No Country for Old Men/No Country for Old Men (2026-12-04 1900).ts",
		"e1":   "TV Shows/South Park/South Park - S04E15 (2026-12-01 2000).ts",
		"e2":   "TV Shows/South Park/South Park - S04E16 (2026-12-01 2030).ts",
		"done": "Movies/Creed III/Creed III.ts",
	} {
		r, _ := a.recs.get(id)
		if got := filepath.ToSlash(r.File); got != want {
			t.Errorf("%s: file = %q, want %q", id, got, want)
		}
		if id != "done" && fileSize(filepath.Join(a.recDir, r.File)) == 0 {
			t.Errorf("%s: nothing at %s", id, r.File)
		}
	}
	for _, p := range []string{"Movies/No Country for Old Men/poster.jpg", "TV Shows/South Park/poster.jpg"} {
		if fileSize(filepath.Join(a.recDir, filepath.FromSlash(p))) == 0 {
			t.Errorf("poster not moved: %s", p)
		}
	}
	for _, d := range []string{"No Country for Old Men", "South Park"} {
		if _, err := os.Stat(filepath.Join(a.recDir, d)); !os.IsNotExist(err) {
			t.Errorf("old folder %s still there", d)
		}
	}
}

func TestXtreamGuide(t *testing.T) {
	got := xtreamGuide("http://host:8080/get.php?username=u&password=p&type=m3u_plus")
	if got != "http://host:8080/xmltv.php?password=p&username=u" {
		t.Errorf("guide = %q", got)
	}
	if xtreamGuide("http://host/list.m3u") != "" {
		t.Error("only get.php links have an Xtream guide")
	}
}

func TestCategories(t *testing.T) {
	entries, _, err := parseM3U(strings.NewReader(samplePlaylist))
	if err != nil {
		t.Fatal(err)
	}
	got := categories(entries, map[string]bool{"Hidden": true})
	want := []Category{{"Entertainment", 1, false}, {"News, Weather", 1, false}, {"Hidden", 1, true}}
	if len(got) != len(want) {
		t.Fatalf("categories = %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("category %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestFindBreaks(t *testing.T) {
	// Black + silent moments: a show scene change at 40 s (silent but not black: ignored), then a
	// break of four 30-second ads from 300 s, a lone black+silent moment at 700 s, and two 15-second
	// ads from 1000 s (30 s in all: too short to count as a break).
	at := func(t float64) [2]float64 { return [2]float64{t, t + 0.4} }
	var blacks, silences [][2]float64
	for _, p := range []float64{300, 330, 360, 390, 420, 700, 1000, 1015, 1030} {
		blacks = append(blacks, at(p))
		silences = append(silences, at(p+0.1))
	}
	silences = append(silences, at(40))
	got := findBreaks(blacks, silences)
	if len(got) != 1 || math.Abs(got[0][0]-300.2) > 0.5 || math.Abs(got[0][1]-420.2) > 0.5 {
		t.Errorf("breaks = %v, want one from 300 to 420 s", got)
	}
}

func TestIsMovie(t *testing.T) {
	for _, c := range []struct {
		a    Airing
		want bool
	}{
		{Airing{Categories: []string{"Movies"}}, true},          // HDHomeRun
		{Airing{Categories: []string{"Comedy", "Movie"}}, true}, // XMLTV
		{Airing{Categories: []string{"Film"}}, true},
		{Airing{SeriesID: "MV001234560000"}, true},
		{Airing{Categories: []string{"Movie review"}}, false},
		{Airing{Categories: []string{"Sports"}, SeriesID: "SH0001"}, false},
	} {
		if got := isMovie(c.a); got != c.want {
			t.Errorf("isMovie(%+v) = %v", c.a, got)
		}
	}
}

// A break with promos of odd lengths between the ads (as diginets like Laff run them) is still one
// break; scene fades minutes apart in the show aren't a break; a fade just after a break doesn't
// stretch it.
func TestBreaksWithPromos(t *testing.T) {
	// Show fades at 100 and 400 s. A break from 600 s: 30, 30, 22 (a promo), 30, 15, 7 (a bumper), 30 s.
	// Then a scene fade 40 s after the break's last ad.
	points := []float64{100, 400}
	p := 600.0
	points = append(points, p)
	for _, g := range []float64{30, 30, 22, 30, 15, 7, 30} {
		p += g
		points = append(points, p)
	}
	points = append(points, p+40)
	got := breaksFrom(points)
	if len(got) != 1 || got[0][0] != 600 || got[0][1] != p {
		t.Errorf("breaks = %v, want one from 600 to %.0f s", got, p)
	}
	// The show alone: fades now and then, never at ad spacing for long.
	if got := breaksFrom([]float64{60, 75, 400, 800, 1200}); len(got) != 0 {
		t.Errorf("found breaks in the show: %v", got)
	}
}
