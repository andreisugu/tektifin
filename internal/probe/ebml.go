package probe

import (
	"context"
	"encoding/binary"
	"fmt"
	"math"
	"path"
	"strings"

	"github.com/andreisugu/tektifin/internal/store"
)

// RangeReader abstracts HTTP Range reads for both WebDAV and unit tests.
type RangeReader interface {
	ReadRange(ctx context.Context, relPath string, start, end int64) ([]byte, int64, error)
}

// Result contains the technical metadata extracted from a media container.
type Result struct {
	Container    string
	RuntimeTicks int64
	Streams      []store.MediaStream
	Chapters     []store.Chapter
	Segments     []store.MediaSegment
}

// Probe inspects a remote video file via minimal HTTP Range reads (zero ffmpeg/ffprobe).
func Probe(ctx context.Context, r RangeReader, relPath string, fileSize int64) (*Result, error) {
	ext := strings.ToLower(strings.TrimPrefix(path.Ext(relPath), "."))
	switch ext {
	case "mkv", "webm", "mka":
		return probeMKV(ctx, r, relPath, fileSize, ext)
	case "mp4", "m4v", "mov":
		return probeMP4(ctx, r, relPath, fileSize, ext)
	default:
		// Graceful fallback for exotic containers: still direct-playable by libmpv!
		return &Result{Container: ext}, nil
	}
}

const (
	ebmlIDHeader              uint32 = 0x1A45DFA3
	ebmlIDSegment             uint32 = 0x18538067
	ebmlIDSeekHead            uint32 = 0x114D9B74
	ebmlIDSeek                uint32 = 0x4DBB
	ebmlIDSeekID              uint32 = 0x53AB
	ebmlIDSeekPosition        uint32 = 0x53AC
	ebmlIDInfo                uint32 = 0x1549A966
	ebmlIDTimestampScale      uint32 = 0x2AD7B1
	ebmlIDDuration            uint32 = 0x4489
	ebmlIDTracks              uint32 = 0x1654AE6B
	ebmlIDTrackEntry          uint32 = 0xAE
	ebmlIDTrackNumber         uint32 = 0xD7
	ebmlIDTrackType           uint32 = 0x83
	ebmlIDFlagDefault         uint32 = 0x88
	ebmlIDFlagForced          uint32 = 0x55AA
	ebmlIDFlagHearingImpaired uint32 = 0x55AB
	ebmlIDCodecID             uint32 = 0x86
	ebmlIDLanguage            uint32 = 0x22B59C
	ebmlIDLanguageIETF        uint32 = 0x22B59D
	ebmlIDTrackName           uint32 = 0x536E
	ebmlIDDefaultDur          uint32 = 0x23E383
	ebmlIDBlockAddMap         uint32 = 0x41E4
	ebmlIDBlockAddType        uint32 = 0x41E7
	ebmlIDVideo               uint32 = 0xE0
	ebmlIDPixelWidth          uint32 = 0xB0
	ebmlIDPixelHeight         uint32 = 0xBA
	ebmlIDColour              uint32 = 0x55B0
	ebmlIDBitsPerChannel      uint32 = 0x55B2
	ebmlIDTransferChar        uint32 = 0x55BA
	ebmlIDPrimaries           uint32 = 0x55BB
	ebmlIDAudio               uint32 = 0xE1
	ebmlIDChannels            uint32 = 0x9F
	ebmlIDSampleFreq          uint32 = 0xB5
	ebmlIDChapters            uint32 = 0x1043A770
	ebmlIDEditionEntry        uint32 = 0x45B9
	ebmlIDChapterAtom         uint32 = 0xB6
	ebmlIDChapTimeStart       uint32 = 0x91
	ebmlIDChapTimeEnd         uint32 = 0x92
	ebmlIDChapDisplay         uint32 = 0x80
	ebmlIDChapString          uint32 = 0x85
	ebmlIDCluster             uint32 = 0x1F43B675
)

func probeMKV(ctx context.Context, r RangeReader, relPath string, fileSize int64, ext string) (*Result, error) {
	const initialRead = 256 * 1024 // 256 KiB covers 99%+ of MKV/WebM headers in a single RTT
	end := int64(initialRead - 1)
	if fileSize > 0 && fileSize-1 < end {
		end = fileSize - 1
	}
	buf, total, err := r.ReadRange(ctx, relPath, 0, end)
	if err != nil {
		return nil, fmt.Errorf("mkv head range: %w", err)
	}
	if total > 0 {
		fileSize = total
	}
	if len(buf) < 16 {
		return nil, fmt.Errorf("mkv too short (%d bytes)", len(buf))
	}

	res := &Result{Container: ext}
	segDataOffset, parsedInfo, parsedTracks, parsedChapters, seeks, err := parseMKVHead(buf, res)
	if err != nil {
		return nil, err
	}

	// Follow SeekHead entries if Info, Tracks, or Chapters live beyond the first 256 KiB.
	if (!parsedInfo || !parsedTracks || !parsedChapters) && segDataOffset > 0 {
		for _, wantID := range []uint32{ebmlIDInfo, ebmlIDTracks, ebmlIDChapters} {
			if (wantID == ebmlIDInfo && parsedInfo) ||
				(wantID == ebmlIDTracks && parsedTracks) ||
				(wantID == ebmlIDChapters && parsedChapters) {
				continue
			}
			relPos, ok := seeks[wantID]
			if !ok {
				continue
			}
			absPos := segDataOffset + relPos
			if fileSize > 0 && absPos >= fileSize {
				continue
			}
			chunkEnd := absPos + 131072 - 1 // 128 KiB window is plenty for Info, Tracks, or Chapters
			if fileSize > 0 && chunkEnd >= fileSize {
				chunkEnd = fileSize - 1
			}
			chunk, _, err := r.ReadRange(ctx, relPath, absPos, chunkEnd)
			if err != nil || len(chunk) < 4 {
				continue
			}
			id, idLen := readEBMLID(chunk)
			if id != wantID {
				continue
			}
			sz, szLen := readEBMLSize(chunk[idLen:])
			if szLen == 0 || sz < 0 {
				continue
			}
			payloadStart := idLen + szLen
			payloadEnd := payloadStart + int(sz)
			if payloadEnd > len(chunk) {
				payloadEnd = len(chunk)
			}
			payload := chunk[payloadStart:payloadEnd]
			switch wantID {
			case ebmlIDInfo:
				res.RuntimeTicks = parseMKVInfo(payload)
				parsedInfo = true
			case ebmlIDTracks:
				res.Streams = parseMKVTracks(payload)
				parsedTracks = true
			case ebmlIDChapters:
				res.Chapters = parseMKVChapters(payload)
				parsedChapters = true
			}
		}
	}

	if len(res.Chapters) > 0 {
		res.Segments = ClassifyChapterSegments(res.Chapters, res.RuntimeTicks)
	}

	return res, nil
}

func parseMKVHead(buf []byte, res *Result) (segDataOffset int64, gotInfo, gotTracks, gotChapters bool, seeks map[uint32]int64, err error) {
	seeks = make(map[uint32]int64)
	pos := 0

	// 1. Validate EBML header magic
	id, idLen := readEBMLID(buf[pos:])
	if id != ebmlIDHeader || idLen == 0 {
		return 0, false, false, false, nil, fmt.Errorf("missing EBML header (got 0x%x)", id)
	}
	sz, szLen := readEBMLSize(buf[pos+idLen:])
	if szLen == 0 || sz < 0 {
		return 0, false, false, false, nil, fmt.Errorf("invalid EBML header size")
	}
	pos += idLen + szLen + int(sz)
	if pos >= len(buf) {
		return 0, false, false, false, nil, fmt.Errorf("EBML header exceeds buffer")
	}

	// 2. Locate Segment element
	for pos < len(buf) {
		elID, elIDLen := readEBMLID(buf[pos:])
		if elIDLen == 0 {
			break
		}
		elSz, elSzLen := readEBMLSize(buf[pos+elIDLen:])
		if elSzLen == 0 {
			break
		}
		if elID == ebmlIDSegment {
			pos += elIDLen + elSzLen
			segDataOffset = int64(pos)
			break
		}
		if elSz < 0 {
			break
		}
		pos += elIDLen + elSzLen + int(elSz)
	}
	if segDataOffset == 0 {
		return 0, false, false, false, nil, fmt.Errorf("missing MKV Segment element")
	}

	// 3. Walk top-level Segment children until Cluster or end of head buffer
	for pos < len(buf) {
		elID, elIDLen := readEBMLID(buf[pos:])
		if elIDLen == 0 {
			break
		}
		elSz, elSzLen := readEBMLSize(buf[pos+elIDLen:])
		if elSzLen == 0 {
			break
		}
		if elID == ebmlIDCluster {
			break
		}
		payloadStart := pos + elIDLen + elSzLen
		if elSz < 0 {
			break
		}
		payloadEnd := payloadStart + int(elSz)
		if payloadEnd > len(buf) {
			if elID == ebmlIDTracks && len(buf)-payloadStart > 64 {
				res.Streams = parseMKVTracks(buf[payloadStart:])
				if len(res.Streams) > 0 {
					gotTracks = true
				}
			}
			break
		}
		payload := buf[payloadStart:payloadEnd]
		switch elID {
		case ebmlIDSeekHead:
			parseMKVSeekHead(payload, seeks)
		case ebmlIDInfo:
			res.RuntimeTicks = parseMKVInfo(payload)
			gotInfo = true
		case ebmlIDTracks:
			res.Streams = parseMKVTracks(payload)
			gotTracks = true
		case ebmlIDChapters:
			res.Chapters = parseMKVChapters(payload)
			gotChapters = true
		}
		pos = payloadEnd
		if gotInfo && gotTracks && gotChapters {
			break
		}
	}
	return segDataOffset, gotInfo, gotTracks, gotChapters, seeks, nil
}

func parseMKVSeekHead(buf []byte, out map[uint32]int64) {
	pos := 0
	for pos < len(buf) {
		id, il := readEBMLID(buf[pos:])
		if il == 0 {
			break
		}
		sz, sl := readEBMLSize(buf[pos+il:])
		if sl == 0 || sz < 0 {
			break
		}
		start := pos + il + sl
		end := start + int(sz)
		if end > len(buf) {
			break
		}
		if id == ebmlIDSeek {
			var targetID uint32
			var targetPos int64 = -1
			p := start
			for p < end {
				cid, cil := readEBMLID(buf[p:end])
				if cil == 0 {
					break
				}
				csz, csl := readEBMLSize(buf[p+cil : end])
				if csl == 0 || csz < 0 {
					break
				}
				cs := p + cil + csl
				ce := cs + int(csz)
				if ce > end {
					break
				}
				switch cid {
				case ebmlIDSeekID:
					targetID = uint32(readUintBE(buf[cs:ce]))
				case ebmlIDSeekPosition:
					targetPos = int64(readUintBE(buf[cs:ce]))
				}
				p = ce
			}
			if targetID != 0 && targetPos >= 0 {
				if _, exists := out[targetID]; !exists {
					out[targetID] = targetPos
				}
			}
		}
		pos = end
	}
}

func parseMKVInfo(buf []byte) int64 {
	var scale uint64 = 1_000_000 // Default 1ms per Matroska spec
	var dur float64
	pos := 0
	for pos < len(buf) {
		id, il := readEBMLID(buf[pos:])
		if il == 0 {
			break
		}
		sz, sl := readEBMLSize(buf[pos+il:])
		if sl == 0 || sz < 0 {
			break
		}
		start := pos + il + sl
		end := start + int(sz)
		if end > len(buf) {
			break
		}
		switch id {
		case ebmlIDTimestampScale:
			if v := readUintBE(buf[start:end]); v > 0 {
				scale = v
			}
		case ebmlIDDuration:
			dur = readFloatBE(buf[start:end])
		}
		pos = end
	}
	if dur <= 0 {
		return 0
	}
	// Duration * TimestampScale gives nanoseconds; Jellyfin tick = 100ns.
	return int64((dur * float64(scale)) / 100.0)
}

func parseMKVTracks(buf []byte) []store.MediaStream {
	var streams []store.MediaStream
	pos := 0
	idx := 0
	for pos < len(buf) {
		id, il := readEBMLID(buf[pos:])
		if il == 0 {
			break
		}
		sz, sl := readEBMLSize(buf[pos+il:])
		if sl == 0 || sz < 0 {
			break
		}
		start := pos + il + sl
		end := start + int(sz)
		if end > len(buf) {
			break
		}
		if id == ebmlIDTrackEntry {
			if ms, ok := parseMKVTrackEntry(buf[start:end], idx); ok {
				streams = append(streams, ms)
				idx++
			}
		}
		pos = end
	}
	return streams
}

func parseMKVTrackEntry(buf []byte, fallbackIdx int) (store.MediaStream, bool) {
	ms := store.MediaStream{
		StreamIndex: fallbackIdx,
		IsDefault:   true, // Matroska spec default
	}
	var trackType uint64
	var codecID string
	var langLegacy, langIETF string
	var defaultDur uint64
	var isDOVI bool

	pos := 0
	for pos < len(buf) {
		id, il := readEBMLID(buf[pos:])
		if il == 0 {
			break
		}
		sz, sl := readEBMLSize(buf[pos+il:])
		if sl == 0 || sz < 0 {
			break
		}
		start := pos + il + sl
		end := start + int(sz)
		if end > len(buf) {
			break
		}
		val := buf[start:end]
		switch id {
		case ebmlIDTrackType:
			trackType = readUintBE(val)
		case ebmlIDFlagDefault:
			ms.IsDefault = readUintBE(val) != 0
		case ebmlIDFlagForced:
			ms.IsForced = readUintBE(val) != 0
		case ebmlIDFlagHearingImpaired:
			// Matroska hearing_impaired track disposition; official 10.10.7
			// maps it to IsHearingImpaired on the subtitle stream (P1-P3
			// probe capture, "Probe Subs" idx 7). The mapper only reads the
			// flag for Subtitle streams; other track types ignore it.
			ms.HearingImpaired = readUintBE(val) != 0
		case ebmlIDCodecID:
			codecID = strings.TrimRight(string(val), "\x00")
		case ebmlIDLanguage:
			langLegacy = strings.TrimRight(string(val), "\x00")
		case ebmlIDLanguageIETF:
			langIETF = strings.TrimRight(string(val), "\x00")
		case ebmlIDTrackName:
			ms.Title = strings.TrimRight(string(val), "\x00")
		case ebmlIDDefaultDur:
			defaultDur = readUintBE(val)
		case ebmlIDBlockAddMap:
			if parseMKVBlockAddDOVI(val) {
				isDOVI = true
			}
		case ebmlIDVideo:
			parseMKVVideo(val, &ms)
		case ebmlIDAudio:
			parseMKVAudio(val, &ms)
		}
		pos = end
	}

	switch trackType {
	case 1:
		ms.StreamType = "Video"
		if defaultDur > 0 {
			fps := 1e9 / float64(defaultDur)
			if fps >= 1 && fps <= 240 {
				ms.FrameRate = math.Round(fps*1000) / 1000
			}
		}
		if isDOVI {
			ms.VideoRange = "HDR"
			if ms.VideoRangeType == "HDR10" {
				ms.VideoRangeType = "DOVIWithHDR10"
			} else {
				ms.VideoRangeType = "DOVI"
			}
		} else if ms.VideoRange == "" {
			ms.VideoRange = "SDR"
			ms.VideoRangeType = "SDR"
		}
	case 2:
		ms.StreamType = "Audio"
		if ms.Channels == 0 {
			ms.Channels = 1
		}
		ms.ChannelLayout = channelLayoutName(ms.Channels)
	case 17:
		ms.StreamType = "Subtitle"
	default:
		return store.MediaStream{}, false
	}

	ms.Codec = mapMKVCodec(codecID)
	if langIETF != "" {
		ms.Language = normalizeLang(langIETF)
	} else if langLegacy != "" {
		ms.Language = normalizeLang(langLegacy)
	} else if ms.StreamType != "Video" {
		ms.Language = "eng"
	}
	ms.DisplayTitle = BuildDisplayTitle(&ms)
	return ms, true
}

func parseMKVVideo(buf []byte, ms *store.MediaStream) {
	pos := 0
	for pos < len(buf) {
		id, il := readEBMLID(buf[pos:])
		if il == 0 {
			break
		}
		sz, sl := readEBMLSize(buf[pos+il:])
		if sl == 0 || sz < 0 {
			break
		}
		start := pos + il + sl
		end := start + int(sz)
		if end > len(buf) {
			break
		}
		switch id {
		case ebmlIDPixelWidth:
			ms.Width = int(readUintBE(buf[start:end]))
		case ebmlIDPixelHeight:
			ms.Height = int(readUintBE(buf[start:end]))
		case ebmlIDColour:
			p := start
			for p < end {
				cid, cil := readEBMLID(buf[p:end])
				if cil == 0 {
					break
				}
				csz, csl := readEBMLSize(buf[p+cil : end])
				if csl == 0 || csz < 0 {
					break
				}
				cs := p + cil + csl
				ce := cs + int(csz)
				if ce > end {
					break
				}
				switch cid {
				case ebmlIDBitsPerChannel:
					ms.BitDepth = int(readUintBE(buf[cs:ce]))
				case ebmlIDTransferChar:
					switch readUintBE(buf[cs:ce]) {
					case 16: // SMPTE ST 2084 PQ (HDR10)
						ms.VideoRange = "HDR"
						ms.VideoRangeType = "HDR10"
					case 18: // ARIB STD-B67 HLG
						ms.VideoRange = "HDR"
						ms.VideoRangeType = "HLG"
					}
				case ebmlIDPrimaries:
					if readUintBE(buf[cs:ce]) == 9 && ms.VideoRange == "" && ms.BitDepth >= 10 {
						ms.VideoRange = "HDR"
						ms.VideoRangeType = "HDR10"
					}
				}
				p = ce
			}
		}
		pos = end
	}
}

func parseMKVBlockAddDOVI(buf []byte) bool {
	pos := 0
	for pos < len(buf) {
		id, il := readEBMLID(buf[pos:])
		if il == 0 {
			break
		}
		sz, sl := readEBMLSize(buf[pos+il:])
		if sl == 0 || sz < 0 {
			break
		}
		start := pos + il + sl
		end := start + int(sz)
		if end > len(buf) {
			break
		}
		if id == ebmlIDBlockAddType {
			v := readUintBE(buf[start:end])
			// 'dvcC' (0x64766343) or 'dvvC' (0x64767643) signals Dolby Vision RPU
			if v == 0x64766343 || v == 0x64767643 {
				return true
			}
		}
		pos = end
	}
	return false
}

func channelLayoutName(ch int) string {
	switch ch {
	case 1:
		return "mono"
	case 2:
		return "stereo"
	case 6:
		return "5.1"
	case 8:
		return "7.1"
	default:
		return ""
	}
}

func parseMKVAudio(buf []byte, ms *store.MediaStream) {
	pos := 0
	for pos < len(buf) {
		id, il := readEBMLID(buf[pos:])
		if il == 0 {
			break
		}
		sz, sl := readEBMLSize(buf[pos+il:])
		if sl == 0 || sz < 0 {
			break
		}
		start := pos + il + sl
		end := start + int(sz)
		if end > len(buf) {
			break
		}
		switch id {
		case ebmlIDChannels:
			ms.Channels = int(readUintBE(buf[start:end]))
		case ebmlIDSampleFreq:
			ms.SampleRate = int(readFloatBE(buf[start:end]))
		}
		pos = end
	}
}

// readEBMLID reads a 1..4 byte EBML element ID (preserving the VINT marker bit).
func readEBMLID(b []byte) (uint32, int) {
	if len(b) == 0 || b[0] == 0 {
		return 0, 0
	}
	width := 0
	mask := byte(0x80)
	for i := 1; i <= 4; i++ {
		if b[0]&mask != 0 {
			width = i
			break
		}
		mask >>= 1
	}
	if width == 0 || len(b) < width {
		return 0, 0
	}
	var id uint32
	for i := 0; i < width; i++ {
		id = (id << 8) | uint32(b[i])
	}
	return id, width
}

// readEBMLSize reads a 1..8 byte EBML VINT size (stripping the VINT marker bit).
// Returns -1 for unknown/unbounded size (all data bits set to 1).
func readEBMLSize(b []byte) (int64, int) {
	if len(b) == 0 || b[0] == 0 {
		return 0, 0
	}
	width := 0
	mask := byte(0x80)
	for i := 1; i <= 8; i++ {
		if b[0]&mask != 0 {
			width = i
			break
		}
		mask >>= 1
	}
	if width == 0 || len(b) < width {
		return 0, 0
	}
	val := uint64(b[0] & (mask - 1))
	allOnes := uint64(mask - 1)
	for i := 1; i < width; i++ {
		val = (val << 8) | uint64(b[i])
		allOnes = (allOnes << 8) | 0xFF
	}
	if val == allOnes {
		return -1, width
	}
	return int64(val), width
}

func readUintBE(b []byte) uint64 {
	var v uint64
	for _, c := range b {
		v = (v << 8) | uint64(c)
	}
	return v
}

func readFloatBE(b []byte) float64 {
	switch len(b) {
	case 4:
		return float64(math.Float32frombits(binary.BigEndian.Uint32(b)))
	case 8:
		return math.Float64frombits(binary.BigEndian.Uint64(b))
	default:
		return 0
	}
}

func mapMKVCodec(id string) string {
	switch {
	case id == "V_MPEG4/ISO/AVC":
		return "h264"
	case id == "V_MPEGH/ISO/HEVC":
		return "hevc"
	case id == "V_AV1":
		return "av1"
	case id == "V_VP9":
		return "vp9"
	case id == "V_VP8":
		return "vp8"
	case id == "V_MPEG2":
		return "mpeg2video"
	case strings.HasPrefix(id, "V_MPEG4/ISO/"):
		return "mpeg4"
	case strings.HasPrefix(id, "A_AAC"):
		return "aac"
	case id == "A_OPUS":
		return "opus"
	case id == "A_VORBIS":
		return "vorbis"
	case id == "A_AC3":
		return "ac3"
	case id == "A_EAC3":
		return "eac3"
	case id == "A_TRUEHD":
		return "truehd"
	case strings.HasPrefix(id, "A_DTS"):
		return "dts"
	case id == "A_FLAC":
		return "flac"
	case id == "A_MPEG/L3":
		return "mp3"
	case strings.HasPrefix(id, "A_PCM"):
		return "pcm"
	case id == "S_TEXT/ASS", id == "S_TEXT/SSA", id == "S_ASS", id == "S_SSA":
		return "ass"
	case id == "S_TEXT/UTF8":
		return "subrip"
	case id == "S_TEXT/WEBVTT":
		return "vtt"
	case id == "S_HDMV/PGS":
		return "pgssub"
	case id == "S_VOBSUB":
		return "dvdsub"
	default:
		return strings.ToLower(strings.TrimPrefix(strings.TrimPrefix(strings.TrimPrefix(id, "V_"), "A_"), "S_"))
	}
}
