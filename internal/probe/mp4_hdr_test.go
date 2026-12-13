package probe

import (
	"bytes"
	"context"
	"encoding/binary"
	"math"
	"strings"
	"testing"

	"github.com/andreisugu/tektifin/internal/store"
)

// mp4VisualEntry builds a VisualSampleEntry: 8-byte box header, 78 fixed bytes, then child boxes.
func mp4VisualEntry(fourcc string, width, height int, children ...[]byte) []byte {
	entry := make([]byte, 86)
	for _, c := range children {
		entry = append(entry, c...)
	}
	binary.BigEndian.PutUint32(entry[0:4], uint32(len(entry)))
	copy(entry[4:8], fourcc)
	binary.BigEndian.PutUint16(entry[32:34], uint16(width))
	binary.BigEndian.PutUint16(entry[34:36], uint16(height))
	return entry
}

func mp4Stsd(entry []byte) []byte {
	payload := make([]byte, 8)
	binary.BigEndian.PutUint32(payload[4:8], 1) // entry_count
	return mp4Box("stsd", append(payload, entry...))
}

func mp4Stts(sampleCount, sampleDelta uint32) []byte {
	payload := make([]byte, 16)
	binary.BigEndian.PutUint32(payload[4:8], 1) // entry_count
	binary.BigEndian.PutUint32(payload[8:12], sampleCount)
	binary.BigEndian.PutUint32(payload[12:16], sampleDelta)
	return mp4Box("stts", payload)
}

func mp4Mdhd(timescale uint32) []byte {
	payload := make([]byte, 24)
	binary.BigEndian.PutUint32(payload[12:16], timescale)
	return mp4Box("mdhd", payload)
}

func mp4Mvhd(timescale, duration uint32) []byte {
	payload := make([]byte, 100)
	binary.BigEndian.PutUint32(payload[12:16], timescale)
	binary.BigEndian.PutUint32(payload[16:20], duration)
	return mp4Box("mvhd", payload)
}

func mp4VideoTrak(fourcc string, width, height int, timescale, sampleDelta uint32, children ...[]byte) []byte {
	tkhd := make([]byte, 84)
	binary.BigEndian.PutUint32(tkhd[76:80], uint32(width)<<16)
	binary.BigEndian.PutUint32(tkhd[80:84], uint32(height)<<16)
	hdlr := make([]byte, 24)
	copy(hdlr[8:12], "vide")
	stbl := bytes.Join([][]byte{
		mp4Stsd(mp4VisualEntry(fourcc, width, height, children...)),
		mp4Stts(1, sampleDelta),
	}, nil)
	mdia := bytes.Join([][]byte{
		mp4Mdhd(timescale),
		mp4Box("hdlr", hdlr),
		mp4Box("minf", mp4Box("stbl", stbl)),
	}, nil)
	return mp4Box("trak", bytes.Join([][]byte{mp4Box("tkhd", tkhd), mp4Box("mdia", mdia)}, nil))
}

func mp4ShortEntry(fourcc string) []byte {
	entry := make([]byte, 40)
	binary.BigEndian.PutUint32(entry[0:4], uint32(len(entry)))
	copy(entry[4:8], fourcc)
	return entry
}

func mp4Colr(primaries, transfer uint16) []byte {
	payload := make([]byte, 11) // colour_type, primaries, transfer, matrix, full_range
	copy(payload[0:4], "nclx")
	binary.BigEndian.PutUint16(payload[4:6], primaries)
	binary.BigEndian.PutUint16(payload[6:8], transfer)
	return mp4Box("colr", payload)
}

func mp4HvcC(bitDepth int) []byte {
	payload := make([]byte, 23)
	payload[0] = 1
	payload[1] = 0x02 // profile_idc 2 (Main10)
	payload[17] = byte((bitDepth - 8) & 0x07)
	return mp4Box("hvcC", payload)
}

func mp4Av1C(bitDepth int) []byte {
	payload := make([]byte, 4)
	payload[0] = 0x81 // marker bit + version 1
	switch bitDepth {
	case 10:
		payload[2] = 1 << 6
	case 12:
		payload[2] = (1 << 6) | (1 << 5)
	}
	return mp4Box("av1C", payload)
}

func mp4AvcC(profile byte) []byte {
	payload := make([]byte, 10)
	payload[0] = 1
	payload[1] = profile
	return mp4Box("avcC", payload)
}

func mp4DvConfig(boxType string, blCompat byte) []byte {
	payload := make([]byte, 24)
	payload[0] = 1  // dv_version_major
	payload[2] = 10 // dv_profile 10 (AV1) / 5 (HEVC) — not used for classification
	payload[3] = blCompat << 4
	return mp4Box(boxType, payload)
}

type mp4Chapter struct {
	ticks int64
	name  string
}

func mp4Chpl(version byte, chapters []mp4Chapter) []byte {
	var b bytes.Buffer
	b.Write([]byte{version, 0, 0, 0})
	if version == 1 {
		b.Write(make([]byte, 4)) // reserved
	}
	b.WriteByte(byte(len(chapters)))
	for _, c := range chapters {
		var ts [8]byte
		binary.BigEndian.PutUint64(ts[:], uint64(c.ticks))
		b.Write(ts[:])
		b.WriteByte(byte(len(c.name)))
		b.WriteString(c.name)
	}
	return mp4Box("chpl", b.Bytes())
}

func mp4File(boxes ...[]byte) []byte {
	return bytes.Join(boxes, nil)
}

func probeBytes(t *testing.T, name string, data []byte) *Result {
	t.Helper()
	res, err := Probe(context.Background(), memReader{name: data}, name, int64(len(data)))
	if err != nil {
		t.Fatalf("probe %s: %v", name, err)
	}
	return res
}

func wantFPS(t *testing.T, got, want float64) {
	t.Helper()
	if math.Abs(got-want) > 0.001 {
		t.Fatalf("frame rate=%v want %v", got, want)
	}
}

func videoStream(t *testing.T, res *Result) store.MediaStream {
	t.Helper()
	for _, s := range res.Streams {
		if s.StreamType == "Video" {
			return s
		}
	}
	t.Fatalf("no video stream in %+v", res.Streams)
	return store.MediaStream{}
}

func TestMP4SDRFrameRate(t *testing.T) {
	trak := mp4VideoTrak("avc1", 1920, 1080, 24000, 1001, mp4AvcC(100))
	file := mp4File(mp4Box("ftyp", []byte("isom\x00\x00\x02\x00isom")), mp4Box("moov", mp4File(mp4Mvhd(1000, 900000), trak)))

	res := probeBytes(t, "sdr.mp4", file)
	if res.RuntimeTicks != 900*10_000_000 {
		t.Fatalf("runtime ticks=%d", res.RuntimeTicks)
	}
	v := videoStream(t, res)
	if v.Codec != "h264" || v.Width != 1920 || v.Height != 1080 {
		t.Fatalf("bad sdr stream: %+v", v)
	}
	if v.VideoRange != "SDR" || v.VideoRangeType != "SDR" {
		t.Fatalf("range=%q type=%q want SDR/SDR", v.VideoRange, v.VideoRangeType)
	}
	if v.BitDepth != 8 {
		t.Fatalf("bit depth=%d want 8", v.BitDepth)
	}
	wantFPS(t, v.FrameRate, 23.976)
	if strings.Contains(v.DisplayTitle, "HDR") {
		t.Fatalf("sdr title should not advertise HDR: %q", v.DisplayTitle)
	}
}

func TestMP4HDR10HEVC(t *testing.T) {
	trak := mp4VideoTrak("hvc1", 3840, 2160, 24000, 1001, mp4HvcC(10), mp4Colr(9, 16))
	file := mp4File(mp4Box("ftyp", []byte("isom\x00\x00\x02\x00isom")), mp4Box("moov", mp4File(mp4Mvhd(1000, 3600000), trak)))

	v := videoStream(t, probeBytes(t, "hdr10.mp4", file))
	if v.Codec != "hevc" || v.VideoRange != "HDR" || v.VideoRangeType != "HDR10" {
		t.Fatalf("codec=%q range=%q type=%q want hevc/HDR/HDR10", v.Codec, v.VideoRange, v.VideoRangeType)
	}
	if v.BitDepth != 10 {
		t.Fatalf("bit depth=%d want 10", v.BitDepth)
	}
	wantFPS(t, v.FrameRate, 23.976)
	if !strings.Contains(v.DisplayTitle, "HDR10") {
		t.Fatalf("display title missing HDR10: %q", v.DisplayTitle)
	}
	if !strings.Contains(v.DisplayTitle, "10-bit") || !strings.Contains(v.DisplayTitle, "4K") {
		t.Fatalf("display title missing 4K/10-bit: %q", v.DisplayTitle)
	}
}

func TestMP4HLGAV1(t *testing.T) {
	trak := mp4VideoTrak("av01", 3840, 2160, 30000, 1001, mp4Av1C(10), mp4Colr(9, 18))
	file := mp4File(mp4Box("ftyp", []byte("isom\x00\x00\x02\x00isom")), mp4Box("moov", mp4File(mp4Mvhd(1000, 1800000), trak)))

	v := videoStream(t, probeBytes(t, "hlg.mp4", file))
	if v.Codec != "av1" || v.VideoRange != "HDR" || v.VideoRangeType != "HLG" {
		t.Fatalf("codec=%q range=%q type=%q want av1/HDR/HLG", v.Codec, v.VideoRange, v.VideoRangeType)
	}
	if v.BitDepth != 10 {
		t.Fatalf("bit depth=%d want 10", v.BitDepth)
	}
	wantFPS(t, v.FrameRate, 29.97)
	if !strings.Contains(v.DisplayTitle, "HLG") {
		t.Fatalf("display title missing HLG: %q", v.DisplayTitle)
	}
}

func TestMP4DolbyVision(t *testing.T) {
	t.Run("dvh1 with HDR10 base layer", func(t *testing.T) {
		trak := mp4VideoTrak("dvh1", 3840, 2160, 24000, 1001, mp4HvcC(10), mp4DvConfig("dvcC", 1))
		file := mp4File(mp4Box("ftyp", []byte("isom\x00\x00\x02\x00isom")), mp4Box("moov", mp4File(mp4Mvhd(1000, 3600000), trak)))

		v := videoStream(t, probeBytes(t, "dovi-hdr10.mp4", file))
		if v.Codec != "hevc" || v.VideoRange != "HDR" || v.VideoRangeType != "DOVIWithHDR10" {
			t.Fatalf("codec=%q range=%q type=%q want hevc/HDR/DOVIWithHDR10", v.Codec, v.VideoRange, v.VideoRangeType)
		}
		if v.BitDepth != 10 {
			t.Fatalf("bit depth=%d want 10", v.BitDepth)
		}
		if !strings.Contains(v.DisplayTitle, "DOVIWithHDR10") {
			t.Fatalf("display title missing DOVIWithHDR10: %q", v.DisplayTitle)
		}
	})

	t.Run("dvh1 with PQ colr but no dvcC", func(t *testing.T) {
		trak := mp4VideoTrak("dvhe", 3840, 2160, 24000, 1001, mp4HvcC(10), mp4Colr(9, 16))
		v := videoStream(t, probeBytes(t, "dovi-pq.mp4",
			mp4File(mp4Box("ftyp", []byte("isom\x00\x00\x02\x00isom")), mp4Box("moov", mp4File(mp4Mvhd(1000, 3600000), trak)))))
		if v.VideoRangeType != "DOVIWithHDR10" {
			t.Fatalf("type=%q want DOVIWithHDR10", v.VideoRangeType)
		}
	})

	t.Run("pure dvcC profile 5", func(t *testing.T) {
		trak := mp4VideoTrak("dvhe", 3840, 2160, 24000, 1001, mp4HvcC(10), mp4DvConfig("dvcC", 0))
		v := videoStream(t, probeBytes(t, "dovi.mp4",
			mp4File(mp4Box("ftyp", []byte("isom\x00\x00\x02\x00isom")), mp4Box("moov", mp4File(mp4Mvhd(1000, 3600000), trak)))))
		if v.VideoRange != "HDR" || v.VideoRangeType != "DOVI" {
			t.Fatalf("range=%q type=%q want HDR/DOVI", v.VideoRange, v.VideoRangeType)
		}
	})

	t.Run("dvav and dav1 fourcc mapping", func(t *testing.T) {
		cases := map[string]string{"dvh1": "hevc", "dvhe": "hevc", "dvav": "h264", "dva1": "h264", "dav1": "av1"}
		for fourcc, wantCodec := range cases {
			if got := mapMP4Codec(fourcc); got != wantCodec {
				t.Fatalf("mapMP4Codec(%q)=%q want %q", fourcc, got, wantCodec)
			}
			if !isMP4VideoFourCC(fourcc) {
				t.Fatalf("%q should be a video fourcc", fourcc)
			}
		}
	})

	t.Run("dvhev1 HDR10 base layer via dvvC", func(t *testing.T) {
		trak := mp4VideoTrak("hev1", 3840, 2160, 24000, 1001, mp4HvcC(10), mp4DvConfig("dvvC", 1))
		v := videoStream(t, probeBytes(t, "dovi-dvvc.mp4",
			mp4File(mp4Box("ftyp", []byte("isom\x00\x00\x02\x00isom")), mp4Box("moov", mp4File(mp4Mvhd(1000, 3600000), trak)))))
		if v.VideoRangeType != "DOVIWithHDR10" {
			t.Fatalf("type=%q want DOVIWithHDR10", v.VideoRangeType)
		}
	})
}

func TestMP4ChplChapters(t *testing.T) {
	chapters := []mp4Chapter{
		{ticks: 0, name: "Prologue"},
		{ticks: 60 * 10_000_000, name: "Opening"},
		{ticks: 150 * 10_000_000, name: "Episode"},
		{ticks: 1320 * 10_000_000, name: "Ending"},
	}

	for _, version := range []byte{0, 1} {
		t.Run(string(rune('0'+version)), func(t *testing.T) {
			trak := mp4VideoTrak("hvc1", 1920, 1080, 24000, 1001, mp4HvcC(10))
			udta := mp4Box("udta", mp4Chpl(version, chapters))
			file := mp4File(mp4Box("ftyp", []byte("isom\x00\x00\x02\x00isom")),
				mp4Box("moov", mp4File(mp4Mvhd(1000, 1_440_000), trak, udta)))
			res := probeBytes(t, "chapters.mp4", file)

			if len(res.Chapters) != 4 {
				t.Fatalf("got %d chapters: %+v", len(res.Chapters), res.Chapters)
			}
			for i, want := range chapters {
				if res.Chapters[i].Name != want.name || res.Chapters[i].StartTicks != want.ticks {
					t.Fatalf("chapter %d = %+v want %s@%d", i, res.Chapters[i], want.name, want.ticks)
				}
			}
			// Intermediate end ticks come from the next chapter, the last from the movie runtime.
			if res.Chapters[1].EndTicks != 150*10_000_000 {
				t.Fatalf("Opening end ticks=%d", res.Chapters[1].EndTicks)
			}
			if res.Chapters[3].EndTicks != 1440*10_000_000 {
				t.Fatalf("Ending end ticks=%d", res.Chapters[3].EndTicks)
			}
			if len(res.Segments) != 2 {
				t.Fatalf("segments=%+v want Intro+Outro", res.Segments)
			}
			if res.Segments[0].Type != "Intro" || res.Segments[0].StartTicks != 60*10_000_000 || res.Segments[0].EndTicks != 150*10_000_000 {
				t.Fatalf("bad intro segment: %+v", res.Segments[0])
			}
			if res.Segments[1].Type != "Outro" || res.Segments[1].StartTicks != 1320*10_000_000 || res.Segments[1].EndTicks != 1440*10_000_000 {
				t.Fatalf("bad outro segment: %+v", res.Segments[1])
			}
		})
	}
}

func TestMP4MalformedBoxesDegradeGracefully(t *testing.T) {
	t.Run("truncated colr and hvcC", func(t *testing.T) {
		truncatedColr := mp4Box("colr", []byte("nclx"))  // 4-byte payload, no transfer bytes
		truncatedHvcC := mp4Box("hvcC", []byte{1, 0x02}) // 2 of 23 bytes
		oversized := make([]byte, 8)                     // declared size way past the entry
		binary.BigEndian.PutUint32(oversized[0:4], 1<<20)
		copy(oversized[4:8], "abcd")
		trak := mp4VideoTrak("hvc1", 1920, 1080, 24000, 1001, truncatedColr, truncatedHvcC, oversized)
		file := mp4File(mp4Box("ftyp", []byte("isom\x00\x00\x02\x00isom")),
			mp4Box("moov", mp4File(mp4Mvhd(1000, 900000), trak)))

		v := videoStream(t, probeBytes(t, "broken-hdr.mp4", file))
		if v.VideoRange != "SDR" || v.VideoRangeType != "SDR" {
			t.Fatalf("range=%q type=%q want SDR/SDR", v.VideoRange, v.VideoRangeType)
		}
		if v.BitDepth != 0 {
			t.Fatalf("bit depth=%d want 0 (unknown)", v.BitDepth)
		}
		wantFPS(t, v.FrameRate, 23.976)
	})

	t.Run("short sample entry", func(t *testing.T) {
		tkhd := make([]byte, 84)
		hdlr := make([]byte, 24)
		copy(hdlr[8:12], "vide")
		stbl := mp4File(mp4Stsd(mp4ShortEntry("hvc1")), mp4Stts(1, 1001))
		mdia := mp4File(mp4Mdhd(24000), mp4Box("hdlr", hdlr), mp4Box("minf", mp4Box("stbl", stbl)))
		trak := mp4Box("trak", mp4File(mp4Box("tkhd", tkhd), mp4Box("mdia", mdia)))
		file := mp4File(mp4Box("ftyp", []byte("isom\x00\x00\x02\x00isom")),
			mp4Box("moov", mp4File(mp4Mvhd(1000, 900000), trak)))

		v := videoStream(t, probeBytes(t, "short-entry.mp4", file))
		if v.Codec != "hevc" || v.VideoRangeType != "SDR" || v.BitDepth != 0 {
			t.Fatalf("unexpected stream: %+v", v)
		}
	})

	t.Run("truncated chpl", func(t *testing.T) {
		payload := []byte{1, 0, 0, 0, 0, 0, 0, 0, 4} // v1, count 4, then entries cut short
		var ts [8]byte
		binary.BigEndian.PutUint64(ts[:], uint64(60*10_000_000))
		payload = append(payload, ts[:]...)
		payload = append(payload, 7)
		payload = append(payload, []byte("Open")...) // 4 of 7 name bytes

		trak := mp4VideoTrak("avc1", 1280, 720, 24000, 1001, mp4AvcC(100))
		udta := mp4Box("udta", mp4Box("chpl", payload))
		file := mp4File(mp4Box("ftyp", []byte("isom\x00\x00\x02\x00isom")),
			mp4Box("moov", mp4File(mp4Mvhd(1000, 1_440_000), trak, udta)))

		res := probeBytes(t, "broken-chpl.mp4", file)
		if len(res.Chapters) != 0 {
			t.Fatalf("chapters=%+v want none (entry truncated mid-name)", res.Chapters)
		}
		if len(res.Segments) != 0 {
			t.Fatalf("segments=%+v want none", res.Segments)
		}
	})

	t.Run("chpl with zero entries", func(t *testing.T) {
		payload := []byte{1, 0, 0, 0, 0, 0, 0, 0, 0}
		trak := mp4VideoTrak("avc1", 1280, 720, 24000, 1001, mp4AvcC(100))
		file := mp4File(mp4Box("ftyp", []byte("isom\x00\x00\x02\x00isom")),
			mp4Box("moov", mp4File(mp4Mvhd(1000, 900000), trak, mp4Box("udta", mp4Box("chpl", payload)))))

		res := probeBytes(t, "empty-chpl.mp4", file)
		if len(res.Chapters) != 0 || len(res.Segments) != 0 {
			t.Fatalf("chapters=%+v segments=%+v want empty", res.Chapters, res.Segments)
		}
	})
}
