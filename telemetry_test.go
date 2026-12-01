package main

import (
	"strings"
	"testing"
)

// Nothing that could hold a password, token or key reaches Sentry.
func TestScrub(t *testing.T) {
	in := `Error opening input file http://user:pw@prov.example.com:8080/live/dave/s3cret/123.ts?token=abc ` +
		`and https://cdn.example.com/a.m3u8?X-Plex-Token=zzz api_key=hunter2 password: "pw2"`
	out := scrub(in)
	for _, leak := range []string{"dave", "s3cret", "token=abc", "zzz", "hunter2", "pw2", "user:pw"} {
		if strings.Contains(out, leak) {
			t.Errorf("%q leaked: %s", leak, out)
		}
	}
	for _, keep := range []string{"http://prov.example.com:8080/…", "https://cdn.example.com/…", "Error opening input file"} {
		if !strings.Contains(out, keep) {
			t.Errorf("lost %q: %s", keep, out)
		}
	}
}

func TestGroupKey(t *testing.T) {
	a := groupKey("web player couldn't play 4.1 WDAF (converted to H.264): error 3 in seg00012.ts")
	b := groupKey("web player couldn't play 4.1 WDAF (converted to H.264): error 7 in seg00031.ts")
	if a != b {
		t.Errorf("%q != %q", a, b)
	}
}
