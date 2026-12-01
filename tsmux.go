package main

import (
	"encoding/binary"
)

// tsMux joins an HLS stream's video segments with its separate audio segments (a "demuxed audio"
// rendition, #EXT-X-MEDIA TYPE=AUDIO: Pluto sends many channels this way) into one MPEG-TS
// stream with both, so recordings and players have sound. Each pair of segments covers the same
// stretch of time, so their packets are interleaved in proportion; both carry the same clock
// (PTS), so they stay in sync. The output has its own PAT and PMT listing the video segment's
// streams and the audio segment's audio, with audio PIDs moved if they collide with video ones.
type tsMux struct {
	videoPMT, audioPMT int // the sources' PMT PIDs (from their PATs)
	video, audio       []tsStream
	pcr                int
	remap              map[int]int // audio PID → PID in the output
	version            byte
	lastTable          string // the program as last written, to bump the version when it changes
	ccPAT, ccPMT       byte
}

type tsStream struct {
	kind   byte // stream_type: 0x1b H.264, 0x0f AAC, 0x81 AC-3…
	pid    int
	esInfo []byte // descriptors, kept as the source had them
}

const muxPMTPID = 0x1FF0 // the output's PMT (well clear of the PIDs streams use)

func newTSMux() *tsMux { return &tsMux{videoPMT: -1, audioPMT: -1, remap: map[int]int{}} }

func isAudioType(t byte) bool {
	switch t {
	case 0x03, 0x04, 0x0f, 0x11, 0x81, 0x87:
		return true
	}
	return false
}

// readTables picks the PAT and PMT out of a segment (the first of each).
func (m *tsMux) readTables(b []byte, audio bool) {
	pmtPID := &m.videoPMT
	if audio {
		pmtPID = &m.audioPMT
	}
	for i := 0; i+188 <= len(b); i += 188 {
		p := b[i : i+188]
		if p[0] != 0x47 || p[1]&0x40 == 0 {
			continue
		}
		pid := int(p[1]&0x1f)<<8 | int(p[2])
		payload := tsPayload(p)
		if len(payload) < 1 {
			continue
		}
		sec := payload[1+int(payload[0]):] // after the pointer field
		switch {
		case pid == 0 && len(sec) >= 12 && sec[0] == 0x00:
			*pmtPID = int(sec[10]&0x1f)<<8 | int(sec[11])
		case pid == *pmtPID && len(sec) >= 12 && sec[0] == 0x02:
			secLen := int(sec[1]&0x0f)<<8 | int(sec[2])
			if 3+secLen > len(sec) || secLen < 13 {
				continue
			}
			pcr := int(sec[8]&0x1f)<<8 | int(sec[9])
			infoLen := int(sec[10]&0x0f)<<8 | int(sec[11])
			var streams []tsStream
			for q := 12 + infoLen; q+5 <= 3+secLen-4; {
				esLen := int(sec[q+3]&0x0f)<<8 | int(sec[q+4])
				if q+5+esLen > len(sec) {
					break
				}
				streams = append(streams, tsStream{kind: sec[q], pid: int(sec[q+1]&0x1f)<<8 | int(sec[q+2]),
					esInfo: append([]byte(nil), sec[q+5:q+5+esLen]...)})
				q += 5 + esLen
			}
			if audio {
				m.audio = nil
				for _, s := range streams {
					if isAudioType(s.kind) {
						m.audio = append(m.audio, s)
					}
				}
			} else {
				m.video, m.pcr = streams, pcr
			}
			return
		}
	}
}

// videoHasAudio: the video segments carry sound themselves (then the separate audio isn't added,
// or there'd be two copies).
func (m *tsMux) videoHasAudio() bool {
	for _, s := range m.video {
		if isAudioType(s.kind) {
			return true
		}
	}
	return false
}

// join returns a video segment and its audio segment as one: our PAT and PMT, then the video's
// packets with the audio's interleaved in proportion.
func (m *tsMux) join(video, audio []byte) []byte {
	m.readTables(video, false)
	m.readTables(audio, true)
	if len(m.video) == 0 {
		return video // not understood: leave it as it was
	}
	if m.videoHasAudio() || len(m.audio) == 0 {
		audio = nil
	}
	// Audio PIDs that clash with a video one move to a free PID.
	used := map[int]bool{0: true, muxPMTPID: true, m.pcr: true}
	for _, s := range m.video {
		used[s.pid] = true
	}
	streams := append([]tsStream(nil), m.video...)
	if audio != nil {
		for _, s := range m.audio {
			to, ok := m.remap[s.pid]
			if !ok || used[to] {
				to = s.pid
				for used[to] {
					to++
				}
				m.remap[s.pid] = to
			}
			used[to] = true
			streams = append(streams, tsStream{kind: s.kind, pid: to, esInfo: s.esInfo})
		}
	}

	keep := func(b []byte, audio bool) [][]byte {
		var out [][]byte
		for i := 0; i+188 <= len(b); i += 188 {
			p := b[i : i+188]
			if p[0] != 0x47 {
				continue
			}
			pid := int(p[1]&0x1f)<<8 | int(p[2])
			if pid == 0 || pid == m.videoPMT || pid == m.audioPMT || pid == 0x1fff {
				continue // tables (ours replace them) and padding
			}
			if audio {
				to, ok := m.remap[pid]
				if !ok {
					continue // not an audio stream (ID3 tags, a second program…)
				}
				q := append([]byte(nil), p...)
				q[1] = q[1]&0xe0 | byte(to>>8)&0x1f
				q[2] = byte(to)
				p = q
			}
			out = append(out, p)
		}
		return out
	}
	vp, ap := keep(video, false), keep(audio, true)

	out := make([]byte, 0, (len(vp)+len(ap)+2)*188)
	out = append(out, m.tables(streams)...)
	j := 0
	for i, p := range vp {
		out = append(out, p...)
		for ; j < len(ap) && j*len(vp) <= (i+1)*len(ap); j++ {
			out = append(out, ap[j]...)
		}
	}
	for ; j < len(ap); j++ {
		out = append(out, ap[j]...)
	}
	return out
}

// tables: a PAT and a PMT (one packet each) for the joined stream.
func (m *tsMux) tables(streams []tsStream) []byte {
	pmt := []byte{0x02, 0, 0, 0x00, 0x01, 0, 0x00, 0x00, byte(0xe0 | m.pcr>>8), byte(m.pcr), 0xf0, 0x00}
	for _, s := range streams {
		pmt = append(pmt, s.kind, byte(0xe0|s.pid>>8), byte(s.pid), byte(0xf0|len(s.esInfo)>>8), byte(len(s.esInfo)))
		pmt = append(pmt, s.esInfo...)
	}
	if string(pmt) != m.lastTable {
		if m.lastTable != "" {
			m.version = (m.version + 1) & 0x1f
		}
		m.lastTable = string(pmt)
	}
	pmt[5] = 0xc1 | m.version<<1
	pat := []byte{0x00, 0, 0, 0x00, 0x01, 0xc1 | m.version<<1, 0x00, 0x00, 0x00, 0x01, byte(0xe0 | muxPMTPID>>8), byte(muxPMTPID & 0xff)}
	out := tablePacket(0, pat, &m.ccPAT)
	return append(out, tablePacket(muxPMTPID, pmt, &m.ccPMT)...)
}

// tablePacket wraps a PSI section (its length and CRC filled in) in one TS packet.
func tablePacket(pid int, sec []byte, cc *byte) []byte {
	n := len(sec) + 4 - 3 // section_length: what follows it, CRC included
	sec[1] = 0xb0 | byte(n>>8)&0x0f
	sec[2] = byte(n)
	sec = binary.BigEndian.AppendUint32(sec, crc32MPEG(sec))
	p := make([]byte, 188)
	for i := range p {
		p[i] = 0xff
	}
	p[0], p[1], p[2], p[3] = 0x47, 0x40|byte(pid>>8)&0x1f, byte(pid), 0x10|*cc&0x0f
	*cc++
	p[4] = 0 // pointer field
	copy(p[5:], sec)
	return p
}

// tsPayload: a packet's payload (after any adaptation field), or nil.
func tsPayload(p []byte) []byte {
	afc := (p[3] >> 4) & 3
	i := 4
	if afc&2 != 0 {
		i += 1 + int(p[4])
	}
	if afc&1 == 0 || i >= 188 {
		return nil
	}
	return p[i:]
}

var crcTable = func() (t [256]uint32) {
	for i := range t {
		c := uint32(i) << 24
		for k := 0; k < 8; k++ {
			if c&0x80000000 != 0 {
				c = c<<1 ^ 0x04c11db7
			} else {
				c <<= 1
			}
		}
		t[i] = c
	}
	return
}()

// crc32MPEG is the CRC that MPEG-TS tables end with.
func crc32MPEG(b []byte) uint32 {
	c := uint32(0xffffffff)
	for _, x := range b {
		c = c<<8 ^ crcTable[byte(c>>24)^x]
	}
	return c
}
