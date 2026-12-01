package main

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// tsFile builds a small MPEG-TS segment: a PAT, a PMT (at pmtPID) listing streams, and n packets
// for each stream's PID.
func tsFile(pmtPID int, streams []tsStream, n int) []byte {
	var cc byte
	pat := []byte{0x00, 0, 0, 0x00, 0x01, 0xc1, 0, 0, 0x00, 0x01, byte(0xe0 | pmtPID>>8), byte(pmtPID)}
	pmt := []byte{0x02, 0, 0, 0x00, 0x01, 0xc1, 0, 0, byte(0xe0 | streams[0].pid>>8), byte(streams[0].pid), 0xf0, 0}
	for _, s := range streams {
		pmt = append(pmt, s.kind, byte(0xe0|s.pid>>8), byte(s.pid), 0xf0, 0)
	}
	out := append(tablePacket(0, pat, &cc), tablePacket(pmtPID, pmt, &cc)...)
	for i := 0; i < n; i++ {
		for _, s := range streams {
			p := make([]byte, 188)
			p[0], p[1], p[2], p[3] = 0x47, byte(s.pid>>8)&0x1f, byte(s.pid), 0x10|byte(i)&0x0f
			p[4] = s.kind
			out = append(out, p...)
		}
	}
	return out
}

func countPIDs(b []byte) map[int]int {
	n := map[int]int{}
	for i := 0; i+188 <= len(b); i += 188 {
		n[int(b[i+1]&0x1f)<<8|int(b[i+2])]++
	}
	return n
}

func TestTSMuxJoinsSeparateSound(t *testing.T) {
	video := tsFile(32, []tsStream{{kind: 0x1b, pid: 80}}, 100)
	audio := tsFile(4096, []tsStream{{kind: 0x0f, pid: 80}}, 10) // the same PID as the video: moved
	m := newTSMux()
	out := m.join(video, audio)
	check := newTSMux()
	check.readTables(out, false)
	if len(check.video) != 2 || check.video[0].pid != 80 || check.video[1].kind != 0x0f || check.video[1].pid == 80 {
		t.Fatalf("joined program = %+v, want H.264 on 80 and AAC on another PID", check.video)
	}
	n := countPIDs(out)
	if n[80] != 100 || n[check.video[1].pid] != 10 {
		t.Errorf("packets = %v, want 100 video and 10 sound", n)
	}
	// Sound is spread through the segment, not piled at one end.
	first := -1
	for i := 0; i+188 <= len(out); i += 188 {
		if int(out[i+1]&0x1f)<<8|int(out[i+2]) == check.video[1].pid {
			first = i / 188
			break
		}
	}
	if first < 0 || first > 20 {
		t.Errorf("the first sound packet is packet %d, want it near the start", first)
	}
	// Video that has its own sound: the separate sound isn't added again.
	both := tsFile(32, []tsStream{{kind: 0x1b, pid: 256}, {kind: 0x0f, pid: 257}}, 50)
	out = newTSMux().join(both, audio)
	if n := countPIDs(out); n[256] != 50 || n[257] != 50 || len(n) != 4 { // PAT, PMT, video, sound
		t.Errorf("packets = %v, want the video's own two streams only", n)
	}
}

// Pluto numbers its video and audio playlists differently: pieces are paired by their clock time.
func TestHLSWithSeparateSound(t *testing.T) {
	video := tsFile(32, []tsStream{{kind: 0x1b, pid: 80}}, 40)
	audio := tsFile(4096, []tsStream{{kind: 0x0f, pid: 81}}, 4)
	start := time.Date(2026, 12, 1, 22, 0, 0, 0, time.UTC)
	list := func(firstSeq int, prefix string) string {
		s := fmt.Sprintf("#EXTM3U\n#EXT-X-TARGETDURATION:5\n#EXT-X-MEDIA-SEQUENCE:%d\n#EXT-X-PROGRAM-DATE-TIME:%s\n", firstSeq, start.Format(time.RFC3339Nano))
		for i := 0; i < 3; i++ {
			s += fmt.Sprintf("#EXTINF:5,\n%s%d.ts\n", prefix, i)
		}
		return s + "#EXT-X-ENDLIST\n"
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/master.m3u8", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("#EXTM3U\n" +
			"#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID=\"aud\",NAME=\"English\",DEFAULT=YES,URI=\"a.m3u8\"\n" +
			"#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID=\"aud\",NAME=\"Described\",URI=\"ad.m3u8\",CHARACTERISTICS=\"public.accessibility.describes-video\"\n" +
			"#EXT-X-STREAM-INF:BANDWIDTH=1000,AUDIO=\"aud\"\nv.m3u8\n"))
	})
	mux.HandleFunc("/v.m3u8", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(list(100, "v"))) })
	mux.HandleFunc("/a.m3u8", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(list(119, "a"))) })
	mux.HandleFunc("/ad.m3u8", func(w http.ResponseWriter, r *http.Request) { t.Error("took the audio-description track") })
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path[1] == 'a' {
			w.Write(audio)
		} else {
			w.Write(video)
		}
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	var out bytes.Buffer
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	copyStream(ctx, srv.URL+"/master.m3u8", &out, nil)
	if n := countPIDs(out.Bytes()); n[80] != 3*40 || n[81] != 3*4 {
		t.Errorf("packets = %v, want 120 video and 12 sound (every piece with its sound)", n)
	}
}
