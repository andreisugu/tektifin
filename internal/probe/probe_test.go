package probe

import (
	"bytes"
	"context"
	"encoding/binary"
	"math"
	"testing"
)

type memReader map[string][]byte

func (m memReader) ReadRange(_ context.Context, relPath string, start, end int64) ([]byte, int64, error) {
	b := m[relPath]
	total := int64(len(b))
	if start < 0 {
		start = total + start
		if start < 0 {
			start = 0
		}
		return b[start:], total, nil
	}
	if start >= total {
		return nil, total, nil
	}
	if end >= total {
		end = total - 1
	}
	return b[start : end+1], total, nil
}

func ebmlElem(id uint32, payload []byte) []byte {
	var out bytes.Buffer
	// Write ID bytes (1..4)
	switch {
	case id <= 0xFF:
		out.WriteByte(byte(id))
	case id <= 0xFFFF:
		out.Write([]byte{byte(id >> 8), byte(id)})
	case id <= 0xFFFFFF:
		out.Write([]byte{byte(id >> 16), byte(id >> 8), byte(id)})
	default:
		out.Write([]byte{byte(id >> 24), byte(id >> 16), byte(id >> 8), byte(id)})
	}
	// Write size as 2-byte VINT (0x4000 | len) for simplicity up to 16382 bytes
	sz := uint16(len(payload))
	out.Write([]byte{byte(0x40 | (sz >> 8)), byte(sz)})
	out.Write(payload)
	return out.Bytes()
}

func TestProbeSyntheticMKV(t *testing.T) {
	// Info: TimestampScale=1_000_000 (1ms), Duration=1440000.0 (24 min)
	var durBytes [8]byte
	binary.BigEndian.PutUint64(durBytes[:], math.Float64bits(1440000.0))
	infoPayload := append(
		ebmlElem(ebmlIDTimestampScale, []byte{0x0F, 0x42, 0x40}),
		ebmlElem(ebmlIDDuration, durBytes[:])...,
	)

	// Tracks: 1080p HEVC video + Japanese Opus 2ch audio + English ASS subtitle
	vidSub := append(ebmlElem(ebmlIDPixelWidth, []byte{0x07, 0x80}), ebmlElem(ebmlIDPixelHeight, []byte{0x04, 0x38})...)
	vidTrack := bytes.Join([][]byte{
		ebmlElem(ebmlIDTrackType, []byte{1}),
		ebmlElem(ebmlIDCodecID, []byte("V_MPEGH/ISO/HEVC")),
		ebmlElem(ebmlIDVideo, vidSub),
	}, nil)

	var srBytes [4]byte
	binary.BigEndian.PutUint32(srBytes[:], math.Float32bits(48000))
	audSub := append(ebmlElem(ebmlIDChannels, []byte{2}), ebmlElem(ebmlIDSampleFreq, srBytes[:])...)
	audTrack := bytes.Join([][]byte{
		ebmlElem(ebmlIDTrackType, []byte{2}),
		ebmlElem(ebmlIDCodecID, []byte("A_OPUS")),
		ebmlElem(ebmlIDLanguage, []byte("jpn")),
		ebmlElem(ebmlIDAudio, audSub),
	}, nil)

	subTrack := bytes.Join([][]byte{
		ebmlElem(ebmlIDTrackType, []byte{17}),
		ebmlElem(ebmlIDCodecID, []byte("S_TEXT/ASS")),
		ebmlElem(ebmlIDLanguage, []byte("eng")),
		ebmlElem(ebmlIDTrackName, []byte("Signs & Songs")),
	}, nil)

	tracksPayload := bytes.Join([][]byte{
		ebmlElem(ebmlIDTrackEntry, vidTrack),
		ebmlElem(ebmlIDTrackEntry, audTrack),
		ebmlElem(ebmlIDTrackEntry, subTrack),
	}, nil)

	// Chapters: 0s Prologue, 60s OP (90s long), 150s Part A, 1320s Ending (90s long)
	makeChap := func(startSec uint64, name string) []byte {
		var ns [8]byte
		binary.BigEndian.PutUint64(ns[:], startSec*1_000_000_000)
		return ebmlElem(ebmlIDChapterAtom, append(
			ebmlElem(ebmlIDChapTimeStart, ns[:]),
			ebmlElem(ebmlIDChapDisplay, ebmlElem(ebmlIDChapString, []byte(name)))...,
		))
	}
	edition := ebmlElem(ebmlIDEditionEntry, bytes.Join([][]byte{
		makeChap(0, "Prologue"),
		makeChap(60, "OP"),
		makeChap(150, "Part A"),
		makeChap(1320, "Ending"),
	}, nil))
	chaptersEl := ebmlElem(ebmlIDChapters, edition)

	segPayload := bytes.Join([][]byte{ebmlElem(ebmlIDInfo, infoPayload), ebmlElem(ebmlIDTracks, tracksPayload), chaptersEl}, nil)
	mkv := append(ebmlElem(ebmlIDHeader, []byte{0x42, 0x82, 0x88, 'm', 'a', 't', 'r', 'o', 's', 'k', 'a'}), ebmlElem(ebmlIDSegment, segPayload)...)

	res, err := Probe(context.Background(), memReader{"test.mkv": mkv}, "test.mkv", int64(len(mkv)))
	if err != nil {
		t.Fatal(err)
	}
	wantTicks := int64(1440 * 10_000_000)
	if res.RuntimeTicks != wantTicks {
		t.Fatalf("runtime ticks=%d want %d", res.RuntimeTicks, wantTicks)
	}
	if len(res.Streams) != 3 {
		t.Fatalf("expected 3 streams, got %+v", res.Streams)
	}
	if len(res.Chapters) != 4 || res.Chapters[1].Name != "OP" {
		t.Fatalf("expected 4 chapters, got %+v", res.Chapters)
	}
	if len(res.Segments) != 2 || res.Segments[0].Type != "Intro" || res.Segments[0].StartTicks != 60*10_000_000 || res.Segments[0].EndTicks != 150*10_000_000 || res.Segments[1].Type != "Outro" {
		t.Fatalf("expected Intro+Outro segments, got %+v", res.Segments)
	}
	if res.Streams[0].Codec != "hevc" || res.Streams[0].Width != 1920 || res.Streams[0].Height != 1080 {
		t.Fatalf("bad video stream: %+v", res.Streams[0])
	}
	if res.Streams[1].Codec != "opus" || res.Streams[1].Language != "jpn" || res.Streams[1].Channels != 2 {
		t.Fatalf("bad audio stream: %+v", res.Streams[1])
	}
	if res.Streams[2].Codec != "ass" || res.Streams[2].Language != "eng" || res.Streams[2].Title != "Signs & Songs" {
		t.Fatalf("bad sub stream: %+v", res.Streams[2])
	}
}

func mp4Box(boxType string, payload []byte) []byte {
	out := make([]byte, 8+len(payload))
	binary.BigEndian.PutUint32(out[0:4], uint32(len(out)))
	copy(out[4:8], boxType)
	copy(out[8:], payload)
	return out
}

func TestProbeSyntheticMP4(t *testing.T) {
	// mvhd v0: timescale=1000, duration=90000 (90s)
	mvhd := make([]byte, 100)
	binary.BigEndian.PutUint32(mvhd[12:16], 1000)
	binary.BigEndian.PutUint32(mvhd[16:20], 90000)

	// Video track: tkhd 1280x720 + mdia(hdlr=vide + minf/stbl/stsd=avc1)
	tkhd := make([]byte, 84)
	binary.BigEndian.PutUint32(tkhd[76:80], 1280<<16)
	binary.BigEndian.PutUint32(tkhd[80:84], 720<<16)

	hdlr := make([]byte, 24)
	copy(hdlr[8:12], "vide")

	sampleEntry := make([]byte, 40)
	binary.BigEndian.PutUint32(sampleEntry[0:4], 40)
	copy(sampleEntry[4:8], "avc1")
	binary.BigEndian.PutUint16(sampleEntry[32:34], 1280)
	binary.BigEndian.PutUint16(sampleEntry[34:36], 720)
	stsd := make([]byte, 8+len(sampleEntry))
	binary.BigEndian.PutUint32(stsd[4:8], 1)
	copy(stsd[8:], sampleEntry)

	minf := mp4Box("minf", mp4Box("stbl", mp4Box("stsd", stsd)))
	mdia := mp4Box("mdia", append(mp4Box("hdlr", hdlr), minf...))
	trak := mp4Box("trak", append(mp4Box("tkhd", tkhd), mdia...))
	moov := mp4Box("moov", append(mp4Box("mvhd", mvhd), trak...))
	mp4 := append(mp4Box("ftyp", []byte("isom\x00\x00\x02\x00isom")), moov...)

	res, err := Probe(context.Background(), memReader{"clip.mp4": mp4}, "clip.mp4", int64(len(mp4)))
	if err != nil {
		t.Fatal(err)
	}
	if res.RuntimeTicks != 90*10_000_000 {
		t.Fatalf("mp4 runtime ticks=%d want %d", res.RuntimeTicks, 90*10_000_000)
	}
	if len(res.Streams) != 1 || res.Streams[0].Codec != "h264" || res.Streams[0].Width != 1280 || res.Streams[0].Height != 720 {
		t.Fatalf("bad mp4 stream: %+v", res.Streams)
	}
}

func TestFilenameAndSidecarParsers(t *testing.T) {
	ep1 := ParseEpisodeFilename("Fairy Tail - S01E01 - The Fairy Tail Bluray-1080p.mkv", 1)
	if ep1.Season != 1 || ep1.Episode != 1 || ep1.Title != "The Fairy Tail" {
		t.Fatalf("ep1=%+v", ep1)
	}
	ep2 := ParseEpisodeFilename("The Mentalist - S03E23-E24 - Strawberries and Cream WEBDL-1080p.mkv", 3)
	if ep2.Season != 3 || ep2.Episode != 23 || ep2.EpisodeEnd != 24 || ep2.Title != "Strawberries and Cream" {
		t.Fatalf("ep2=%+v", ep2)
	}
	title, year := ParseMovieTitleYear("Harry Potter and the Philosopher's Stone (2001)")
	if title != "Harry Potter and the Philosopher's Stone" || year != 2001 {
		t.Fatalf("movie=%q year=%d", title, year)
	}
	sub, ok := ParseSidecarSubtitle(
		"The Mentalist - S02E01 - Redemption",
		"The Mentalist - S02E01 - Redemption.ro.forced.vtt",
		"Shows/The Mentalist/Season 02/The Mentalist - S02E01 - Redemption.ro.forced.vtt",
		3,
	)
	if !ok || sub.Language != "ron" || !sub.IsForced || sub.Codec != "vtt" || !sub.IsExternal {
		t.Fatalf("sidecar=%+v ok=%v", sub, ok)
	}
}

// TestProbeMKVFlagHearingImpaired builds a synthetic MKV whose subtitle track
// entries carry the Matroska FlagHearingImpaired disposition (EBML ID 0x55AB)
// and asserts the prober persists it into store.MediaStream.HearingImpaired —
// the capture-proven mapping official 10.10.7 applies ("Probe Subs" idx 7:
// embedded hearing_impaired subrip -> IsHearingImpaired=true).
func TestProbeMKVFlagHearingImpaired(t *testing.T) {
	hiSubTrack := bytes.Join([][]byte{
		ebmlElem(ebmlIDTrackType, []byte{17}),
		ebmlElem(ebmlIDCodecID, []byte("S_TEXT/UTF8")),
		ebmlElem(ebmlIDLanguage, []byte("eng")),
		ebmlElem(ebmlIDFlagHearingImpaired, []byte{1}),
	}, nil)
	plainSubTrack := bytes.Join([][]byte{
		ebmlElem(ebmlIDTrackType, []byte{17}),
		ebmlElem(ebmlIDCodecID, []byte("S_TEXT/UTF8")),
		ebmlElem(ebmlIDLanguage, []byte("spa")),
		ebmlElem(ebmlIDFlagHearingImpaired, []byte{0}),
	}, nil)
	noFlagSubTrack := bytes.Join([][]byte{
		ebmlElem(ebmlIDTrackType, []byte{17}),
		ebmlElem(ebmlIDCodecID, []byte("S_TEXT/ASS")),
		ebmlElem(ebmlIDLanguage, []byte("jpn")),
	}, nil)
	tracksPayload := bytes.Join([][]byte{
		ebmlElem(ebmlIDTrackEntry, hiSubTrack),
		ebmlElem(ebmlIDTrackEntry, plainSubTrack),
		ebmlElem(ebmlIDTrackEntry, noFlagSubTrack),
	}, nil)
	segPayload := bytes.Join([][]byte{ebmlElem(ebmlIDTracks, tracksPayload)}, nil)
	mkv := append(ebmlElem(ebmlIDHeader, []byte{0x42, 0x82, 0x88, 'm', 'a', 't', 'r', 'o', 's', 'k', 'a'}), ebmlElem(ebmlIDSegment, segPayload)...)

	res, err := Probe(context.Background(), memReader{"hi.mkv": mkv}, "hi.mkv", int64(len(mkv)))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Streams) != 3 {
		t.Fatalf("expected 3 streams, got %+v", res.Streams)
	}
	if !res.Streams[0].HearingImpaired {
		t.Errorf("stream 0 (FlagHearingImpaired=1): HearingImpaired=false, want true: %+v", res.Streams[0])
	}
	if res.Streams[1].HearingImpaired {
		t.Errorf("stream 1 (FlagHearingImpaired=0): HearingImpaired=true, want false: %+v", res.Streams[1])
	}
	if res.Streams[2].HearingImpaired {
		t.Errorf("stream 2 (no flag element): HearingImpaired=true, want false: %+v", res.Streams[2])
	}
	for i, s := range res.Streams {
		if s.StreamType != "Subtitle" {
			t.Errorf("stream %d type=%q, want Subtitle", i, s.StreamType)
		}
	}
}

// TestSidecarHearingImpairedTokens pins the external-subtitle filename token
// mapping proven by the official 10.10.7 captures: .sdh. and .hi. set the
// persisted HI flag, while .cc. and bare/language-only names do not (.cc. is
// unproven in the captures and stays a title token only).
func TestSidecarHearingImpairedTokens(t *testing.T) {
	const stem = "Fixture (2024)"
	cases := []struct {
		name      string
		subName   string
		wantHI    bool
		wantTitle string
	}{
		{"sdh token", "Fixture (2024).eng.sdh.srt", true, "SDH"},
		{"hi token", "Fixture (2024).eng.hi.srt", true, "HI"},
		{"cc token stays title-only", "Fixture (2024).eng.cc.srt", false, "CC"},
		{"language only", "Fixture (2024).eng.srt", false, ""},
		{"bare", "Fixture (2024).srt", false, ""},
		{"forced is not HI", "Fixture (2024).eng.forced.srt", false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ms, ok := ParseSidecarSubtitle(stem, tc.subName, "Movies/"+tc.subName, 1)
			if !ok {
				t.Fatalf("ParseSidecarSubtitle(%q) did not match", tc.subName)
			}
			if ms.HearingImpaired != tc.wantHI {
				t.Errorf("HearingImpaired=%v, want %v (stream %+v)", ms.HearingImpaired, tc.wantHI, ms)
			}
			if ms.Title != tc.wantTitle {
				t.Errorf("Title=%q, want %q", ms.Title, tc.wantTitle)
			}
			if !ms.IsExternal || ms.StreamType != "Subtitle" {
				t.Errorf("sidecar stream lost its external/subtitle shape: %+v", ms)
			}
		})
	}
}
