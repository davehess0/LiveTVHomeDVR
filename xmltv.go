package main

import (
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

type xText struct {
	V string `xml:",chardata"`
}

type xProgramme struct {
	Start    string  `xml:"start,attr"`
	Stop     string  `xml:"stop,attr"`
	Channel  string  `xml:"channel,attr"`
	Title    []xText `xml:"title"`
	Sub      []xText `xml:"sub-title"`
	Desc     []xText `xml:"desc"`
	Category []xText `xml:"category"`
	Icon     []struct {
		Src string `xml:"src,attr"`
	} `xml:"icon"`
	EpisodeNum []struct {
		System string `xml:"system,attr"`
		V      string `xml:",chardata"`
	} `xml:"episode-num"`
	New      *struct{} `xml:"new"`
	Previous *struct{} `xml:"previously-shown"`
}

type xChannel struct {
	ID    string  `xml:"id,attr"`
	Names []xText `xml:"display-name"`
}

// guideWindow is how far the guide is kept: an hour back (what's on now) and two weeks ahead
// (for recordings set up in advance).
const guideBack, guideAhead = time.Hour, 14 * 24 * time.Hour

// loadXMLTV streams an XMLTV guide and returns the airings for the given channels, matched by
// tvg-id, then by a forgiving version of the name.
func loadXMLTV(ctx context.Context, u string, chans []*Channel) (map[string][]Airing, error) {
	body, err := fetch(ctx, u)
	if err != nil {
		return nil, err
	}
	defer body.Close()
	return parseXMLTV(body, chans, time.Now())
}

func parseXMLTV(r io.Reader, chans []*Channel, now time.Time) (map[string][]Airing, error) {
	want := map[string][]string{} // guide key → our channel ids
	for _, c := range chans {
		for _, k := range c.guideKeys {
			want[k] = append(want[k], c.ID)
		}
	}
	from, to := now.Add(-guideBack).Unix(), now.Add(guideAhead).Unix()
	ours := map[string][]string{} // XMLTV channel id → our channel ids
	match := func(xid string, names []string) []string {
		if ids, ok := ours[xid]; ok {
			return ids
		}
		ids := want["id:"+key(xid)]
		if ids == nil {
			for _, n := range names {
				if ids = want["name:"+loose(n)]; ids != nil {
					break
				}
			}
		}
		if ids == nil { // some guides use ids like "bbcamerica.us"
			ids = want["name:"+loose(xid)]
		}
		ours[xid] = ids
		return ids
	}

	out := map[string][]Airing{}
	dec := xml.NewDecoder(r)
	dec.Strict = false
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			if len(out) > 0 {
				break // a guide cut off near the end: keep what was read
			}
			return nil, fmt.Errorf("not a readable XMLTV guide (%v)", err)
		}
		se, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		switch se.Name.Local {
		case "channel":
			var xc xChannel
			if dec.DecodeElement(&xc, &se) == nil {
				var names []string
				for _, n := range xc.Names {
					names = append(names, n.V)
				}
				delete(ours, xc.ID)
				match(xc.ID, names)
			}
		case "programme":
			var p xProgramme
			if dec.DecodeElement(&p, &se) != nil {
				continue
			}
			ids := match(p.Channel, nil)
			if len(ids) == 0 {
				continue
			}
			start, end := xmltvTime(p.Start), xmltvTime(p.Stop)
			if start == 0 || end <= start || end < from || start > to {
				continue
			}
			a := Airing{Start: start, End: end, Title: first(p.Title), EpisodeTitle: first(p.Sub), Synopsis: first(p.Desc)}
			if a.Title == "" {
				continue
			}
			for _, c := range p.Category {
				a.Categories = append(a.Categories, strings.TrimSpace(c.V))
			}
			if len(p.Icon) > 0 {
				a.Image = p.Icon[0].Src
			}
			a.Episode = episode(p)
			a.First = p.New != nil
			for _, id := range ids {
				out[id] = append(out[id], a)
			}
		}
	}
	for id := range out {
		l := out[id]
		sort.Slice(l, func(i, j int) bool { return l[i].Start < l[j].Start })
	}
	return out, nil
}

func first(t []xText) string {
	if len(t) == 0 {
		return ""
	}
	return strings.TrimSpace(t[0].V)
}

// xmltvTime reads "20261130160000 +0000". A time with no zone is UTC (most guides that leave it
// out mean UTC, and the launcher reads it the same way).
func xmltvTime(s string) int64 {
	s = strings.TrimSpace(s)
	if len(s) < 14 {
		return 0
	}
	layout, v := "20060102150405", s[:14]
	if rest := strings.TrimSpace(s[14:]); rest != "" {
		layout, v = "20060102150405 -0700", s[:14]+" "+rest
	}
	t, err := time.Parse(layout, v)
	if err != nil {
		return 0
	}
	return t.Unix()
}

var onscreenRe = regexp.MustCompile(`(?i)^S(\d+)\s*E(\d+)`)

// episode turns xmltv_ns ("1.4.", zero-based) or on-screen numbering into "S02E05".
func episode(p xProgramme) string {
	for _, e := range p.EpisodeNum {
		if strings.EqualFold(e.System, "xmltv_ns") {
			parts := strings.Split(strings.ReplaceAll(e.V, " ", ""), ".")
			if len(parts) >= 2 {
				s, err1 := strconv.Atoi(strings.Split(parts[0], "/")[0])
				ep, err2 := strconv.Atoi(strings.Split(parts[1], "/")[0])
				if err1 == nil && err2 == nil {
					return fmt.Sprintf("S%02dE%02d", s+1, ep+1)
				}
			}
		}
	}
	for _, e := range p.EpisodeNum {
		if m := onscreenRe.FindStringSubmatch(strings.TrimSpace(e.V)); m != nil {
			s, _ := strconv.Atoi(m[1])
			ep, _ := strconv.Atoi(m[2])
			return fmt.Sprintf("S%02dE%02d", s, ep)
		}
	}
	return ""
}
