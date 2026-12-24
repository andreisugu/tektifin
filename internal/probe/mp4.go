package probe

import (
	"context"
	"encoding/binary"
	"fmt"
	"math"
	"strings"

	"github.com/andreisugu/tektifin/internal/store"
)

func probeMP4(ctx context.Context, r RangeReader, relPath string, fileSize int64, ext string) (*Result, error) {
	const headSize = 256 * 1024
	end := int64(headSize - 1)
	if fileSize > 0 && fileSize-1 < end {
		end = fileSize - 1
	}
	buf, total, err := r.ReadRange(ctx, relPath, 0, end)
	if err != nil {
		return nil, fmt.Errorf("mp4 head range: %w", err)
	}
	if total > 0 {
		fileSize = total
	}

	res := &Result{Container: ext}
	moovPayload, moovAbsOffset, moovSize := findTopLevelMoov(buf)

	// Case 1: complete moov was inside the initial 256 KiB faststart head!
	if moovPayload != nil {
		parseMP4Moov(moovPayload, res)
		return res, nil
	}

	// Case 2: moov box started in head or right after mdat; fetch it directly by offset.
	// Feature-length 1080p/4K MP4s commonly have 3–12 MiB moov atoms due to stsz/stco tables.
	const maxMoovSize = 16 * 1024 * 1024
	if moovAbsOffset > 0 && moovSize > 8 && moovSize <= maxMoovSize {
		chunk, _, err := r.ReadRange(ctx, relPath, moovAbsOffset, moovAbsOffset+moovSize-1)
		if err == nil && len(chunk) >= 8 {
			actualSize, hdrLen, boxType := readBoxHeader(chunk)
			if boxType == "moov" && actualSize > int64(len(chunk)) && actualSize <= maxMoovSize {
				// Non-faststart MP4 where moov after mdat was larger than the initial 512 KiB guess.
				if full, _, ferr := r.ReadRange(ctx, relPath, moovAbsOffset, moovAbsOffset+actualSize-1); ferr == nil && len(full) >= hdrLen {
					chunk = full
				}
			}
			if hdrLen > 0 && hdrLen < len(chunk) {
				parseMP4Moov(chunk[hdrLen:], res)
				return res, nil
			}
		}
	}

	// Case 3: non-faststart MP4 where moov lives at the tail of the file.
	if fileSize > headSize {
		tailLen := int64(512 * 1024)
		start := fileSize - tailLen
		if start < 0 {
			start = 0
		}
		tail, _, err := r.ReadRange(ctx, relPath, start, fileSize-1)
		if err == nil {
			if p := scanBufferForMoov(tail); p != nil {
				parseMP4Moov(p, res)
				return res, nil
			}
		}
	}

	return res, nil
}

func findTopLevelMoov(buf []byte) (payload []byte, absOffset int64, totalSize int64) {
	var offset int64
	for int(offset)+8 <= len(buf) {
		boxSize, hdrLen, boxType := readBoxHeader(buf[offset:])
		if boxSize < int64(hdrLen) {
			break
		}
		if boxType == "moov" {
			if offset+boxSize <= int64(len(buf)) {
				return buf[offset+int64(hdrLen) : offset+boxSize], offset, boxSize
			}
			return nil, offset, boxSize
		}
		// If this box (like mdat) spans past our head buffer, the next box starts at offset+boxSize!
		if offset+boxSize > int64(len(buf)) {
			return nil, offset + boxSize, 512 * 1024
		}
		offset += boxSize
	}
	return nil, 0, 0
}

func scanBufferForMoov(buf []byte) []byte {
	for i := 4; i+4 <= len(buf); i++ {
		if buf[i] == 'm' && buf[i+1] == 'o' && buf[i+2] == 'o' && buf[i+3] == 'v' {
			start := i - 4
			boxSize, hdrLen, boxType := readBoxHeader(buf[start:])
			if boxType == "moov" && boxSize >= int64(hdrLen) && start+int(boxSize) <= len(buf) {
				return buf[start+hdrLen : start+int(boxSize)]
			}
		}
	}
	return nil
}

func parseMP4Moov(buf []byte, res *Result) {
	pos := 0
	streamIdx := 0
	for pos+8 <= len(buf) {
		boxSize, hdrLen, boxType := readBoxHeader(buf[pos:])
		if boxSize < int64(hdrLen) || pos+int(boxSize) > len(buf) {
			break
		}
		payload := buf[pos+hdrLen : pos+int(boxSize)]
		switch boxType {
		case "mvhd":
			res.RuntimeTicks = parseMP4Mvhd(payload)
		case "trak":
			if ms, ok := parseMP4Trak(payload, streamIdx); ok {
				res.Streams = append(res.Streams, ms)
				streamIdx++
			}
		case "udta":
			parseMP4Udta(payload, res)
		}
		pos += int(boxSize)
	}

	// Finalize chapter end ticks against the movie runtime, then derive Jellyfin skip segments.
	if n := len(res.Chapters); n > 0 {
		if last := &res.Chapters[n-1]; last.EndTicks <= last.StartTicks && res.RuntimeTicks > last.StartTicks {
			last.EndTicks = res.RuntimeTicks
		}
		res.Segments = ClassifyChapterSegments(res.Chapters, res.RuntimeTicks)
	}
}

// parseMP4Udta reads QuickTime/Nero user data boxes; only the chapter list (chpl) is of interest.
func parseMP4Udta(buf []byte, res *Result) {
	pos := 0
	for pos+8 <= len(buf) {
		boxSize, hdrLen, boxType := readBoxHeader(buf[pos:])
		if boxSize < int64(hdrLen) || pos+int(boxSize) > len(buf) {
			break
		}
		payload := buf[pos+hdrLen : pos+int(boxSize)]
		if boxType == "chpl" {
			if chapters := parseMP4Chpl(payload); len(chapters) > 0 {
				res.Chapters = chapters
			}
		}
		pos += int(boxSize)
	}
}

// parseMP4Chpl decodes the Nero/HandBrake/MP4Box chapter list box. Timestamps are 100ns ticks,
// which is exactly Jellyfin's tick unit, so no rescaling is needed.
func parseMP4Chpl(payload []byte) []store.Chapter {
	if len(payload) < 5 {
		return nil
	}
	// FullBox version+flags, then (v1 only) 4 reserved bytes, then the entry count.
	off := 4
	if payload[0] == 1 {
		off = 8
	}
	if len(payload) < off+1 {
		return nil
	}
	count := int(payload[off])
	off++
	var out []store.Chapter
	for i := 0; i < count; i++ {
		if len(payload) < off+9 {
			break
		}
		start := int64(binary.BigEndian.Uint64(payload[off : off+8]))
		off += 8
		nameLen := int(payload[off])
		off++
		if len(payload) < off+nameLen {
			break
		}
		name := strings.TrimSpace(strings.TrimRight(string(payload[off:off+nameLen]), "\x00"))
		off += nameLen
		out = append(out, store.Chapter{StartTicks: start, Name: name})
	}
	for i := 0; i+1 < len(out); i++ {
		if out[i+1].StartTicks > out[i].StartTicks {
			out[i].EndTicks = out[i+1].StartTicks
		}
	}
	return out
}

func parseMP4Mvhd(buf []byte) int64 {
	if len(buf) < 20 {
		return 0
	}
	ver := buf[0]
	var timescale uint64
	var duration uint64
	if ver == 0 && len(buf) >= 20 {
		timescale = uint64(binary.BigEndian.Uint32(buf[12:16]))
		duration = uint64(binary.BigEndian.Uint32(buf[16:20]))
	} else if ver == 1 && len(buf) >= 32 {
		timescale = uint64(binary.BigEndian.Uint32(buf[20:24]))
		duration = binary.BigEndian.Uint64(buf[24:32])
	}
	if timescale == 0 || duration == 0 {
		return 0
	}
	return int64((float64(duration) / float64(timescale)) * 10_000_000.0)
}

func parseMP4Trak(buf []byte, idx int) (store.MediaStream, bool) {
	ms := store.MediaStream{
		StreamIndex: idx,
		IsDefault:   idx == 0,
	}
	var tkWidth, tkHeight int
	var handler string
	st := &mp4TrakState{}

	pos := 0
	for pos+8 <= len(buf) {
		boxSize, hdrLen, boxType := readBoxHeader(buf[pos:])
		if boxSize < int64(hdrLen) || pos+int(boxSize) > len(buf) {
			break
		}
		payload := buf[pos+hdrLen : pos+int(boxSize)]
		switch boxType {
		case "tkhd":
			tkWidth, tkHeight = parseMP4Tkhd(payload)
		case "mdia":
			handler = parseMP4Mdia(payload, &ms, st)
		}
		pos += int(boxSize)
	}

	switch handler {
	case "vide":
		ms.StreamType = "Video"
		if ms.Width == 0 {
			ms.Width = tkWidth
		}
		if ms.Height == 0 {
			ms.Height = tkHeight
		}
		applyMP4VideoHDR(&ms, st)
	case "soun":
		ms.StreamType = "Audio"
		if ms.Channels == 0 {
			ms.Channels = 2
		}
		ms.ChannelLayout = channelLayoutName(ms.Channels)
	case "sbtl", "text", "subt":
		ms.StreamType = "Subtitle"
	default:
		return store.MediaStream{}, false
	}

	ms.DisplayTitle = BuildDisplayTitle(&ms)
	return ms, true
}

func parseMP4Tkhd(buf []byte) (int, int) {
	if len(buf) < 84 {
		return 0, 0
	}
	ver := buf[0]
	wOff := 76
	if ver == 1 {
		wOff = 88
	}
	if len(buf) < wOff+8 {
		return 0, 0
	}
	// 16.16 fixed-point width & height
	w := int(binary.BigEndian.Uint32(buf[wOff:wOff+4]) >> 16)
	h := int(binary.BigEndian.Uint32(buf[wOff+4:wOff+8]) >> 16)
	return w, h
}

func parseMP4Mdia(buf []byte, ms *store.MediaStream, st *mp4TrakState) string {
	var handler string
	pos := 0
	for pos+8 <= len(buf) {
		boxSize, hdrLen, boxType := readBoxHeader(buf[pos:])
		if boxSize < int64(hdrLen) || pos+int(boxSize) > len(buf) {
			break
		}
		payload := buf[pos+hdrLen : pos+int(boxSize)]
		switch boxType {
		case "mdhd":
			ms.Language = parseMP4MdhdLang(payload)
			st.timescale = parseMP4MdhdTimescale(payload)
		case "hdlr":
			if len(payload) >= 12 {
				handler = string(payload[8:12])
			}
		case "minf":
			parseMP4Minf(payload, ms, st)
		}
		pos += int(boxSize)
	}
	return handler
}

func parseMP4MdhdTimescale(buf []byte) uint32 {
	if len(buf) < 20 {
		return 0
	}
	if buf[0] == 1 {
		if len(buf) < 24 {
			return 0
		}
		return binary.BigEndian.Uint32(buf[20:24])
	}
	return binary.BigEndian.Uint32(buf[12:16])
}

func parseMP4MdhdLang(buf []byte) string {
	if len(buf) < 22 {
		return ""
	}
	off := 20
	if buf[0] == 1 {
		off = 32
	}
	if len(buf) < off+2 {
		return ""
	}
	packed := binary.BigEndian.Uint16(buf[off : off+2])
	c1 := byte(((packed >> 10) & 0x1F) + 0x60)
	c2 := byte(((packed >> 5) & 0x1F) + 0x60)
	c3 := byte((packed & 0x1F) + 0x60)
	lang := string([]byte{c1, c2, c3})
	if lang == "und" || lang == "```" {
		return ""
	}
	return normalizeLang(lang)
}

func parseMP4Minf(buf []byte, ms *store.MediaStream, st *mp4TrakState) {
	pos := 0
	for pos+8 <= len(buf) {
		boxSize, hdrLen, boxType := readBoxHeader(buf[pos:])
		if boxSize < int64(hdrLen) || pos+int(boxSize) > len(buf) {
			break
		}
		payload := buf[pos+hdrLen : pos+int(boxSize)]
		if boxType == "stbl" {
			parseMP4Stbl(payload, ms, st)
		}
		pos += int(boxSize)
	}
}

func parseMP4Stbl(buf []byte, ms *store.MediaStream, st *mp4TrakState) {
	pos := 0
	for pos+8 <= len(buf) {
		boxSize, hdrLen, boxType := readBoxHeader(buf[pos:])
		if boxSize < int64(hdrLen) || pos+int(boxSize) > len(buf) {
			break
		}
		payload := buf[pos+hdrLen : pos+int(boxSize)]
		switch boxType {
		case "stsd":
			if len(payload) < 16 {
				break
			}
			// Skip version+flags (4) + entry_count (4)
			entry := payload[8:]
			if len(entry) >= 16 {
				_, _, fourcc := readBoxHeader(entry)
				ms.Codec = mapMP4Codec(fourcc)
				lower := strings.ToLower(fourcc)
				isVideo := isMP4VideoFourCC(fourcc)
				if isVideo {
					// Video sample entry dimensions at offset 32..36
					if len(entry) >= 36 {
						ms.Width = int(binary.BigEndian.Uint16(entry[32:34]))
						ms.Height = int(binary.BigEndian.Uint16(entry[34:36]))
					}
					// Dolby Vision sample entries (dvh1/dvhe/dva1/dvav/dav1) signal DV in the FourCC itself.
					switch lower {
					case "dvh1", "dvhe", "dva1", "dvav", "dav1":
						st.hasDV = true
					}
					parseMP4VisualSampleChildren(entry, st)
				}
				// Audio sample entry channels/samplerate at offset 24..34
				if isMP4AudioFourCC(fourcc) && len(entry) >= 34 {
					ms.Channels = int(binary.BigEndian.Uint16(entry[24:26]))
					ms.SampleRate = int(binary.BigEndian.Uint16(entry[32:34]))
				}
			}
		case "stts":
			// Time-to-Sample FullBox: version+flags, entry_count, then sample_count/sample_delta.
			if len(payload) >= 16 {
				if count := binary.BigEndian.Uint32(payload[4:8]); count >= 1 {
					st.sampleDelta = binary.BigEndian.Uint32(payload[12:16])
				}
			}
		}
		pos += int(boxSize)
	}
}

// mp4TrakState accumulates the per-track details that live too deep in the tree to return directly.
type mp4TrakState struct {
	timescale   uint32
	sampleDelta uint32
	bitDepth    int
	hasPQ       bool
	hasHLG      bool
	hasDV       bool
	dvBLCompat  int
}

// parseMP4VisualSampleChildren walks the child boxes of a VisualSampleEntry, which start after the
// 8-byte box header plus 78 bytes of fixed fields (ISO/IEC 14496-12 §12.1.3).
func parseMP4VisualSampleChildren(entry []byte, st *mp4TrakState) {
	const visualSampleEntryFixed = 86
	if len(entry) <= visualSampleEntryFixed {
		return
	}
	pos := visualSampleEntryFixed
	for pos+8 <= len(entry) {
		boxSize, hdrLen, boxType := readBoxHeader(entry[pos:])
		if boxSize < int64(hdrLen) || pos+int(boxSize) > len(entry) {
			break
		}
		payload := entry[pos+hdrLen : pos+int(boxSize)]
		switch boxType {
		case "colr":
			parseMP4Colr(payload, st)
		case "dvcC", "dvvC", "dvwC":
			parseMP4DolbyVisionConfig(payload, st)
		case "hvcC":
			if len(payload) >= 18 {
				if bd := 8 + int(payload[17]&0x07); bd >= 8 && bd <= 16 {
					st.bitDepth = bd
				}
			}
		case "av1C":
			parseMP4Av1C(payload, st)
		case "vpcC":
			if len(payload) >= 7 {
				if bd := int((payload[6] >> 4) & 0x0F); bd >= 8 && bd <= 12 {
					st.bitDepth = bd
				}
			}
		case "avcC":
			parseMP4AvcC(payload, st)
		}
		pos += int(boxSize)
	}
}

// parseMP4Colr reads an ICC/nclx colour information box and detects PQ (HDR10) or HLG transfer curves.
func parseMP4Colr(payload []byte, st *mp4TrakState) {
	if len(payload) < 10 || string(payload[0:4]) != "nclx" {
		return
	}
	switch binary.BigEndian.Uint16(payload[6:8]) {
	case 16: // SMPTE ST 2084 PQ (HDR10)
		st.hasPQ = true
	case 18: // ARIB STD-B67 HLG
		st.hasHLG = true
	}
}

// parseMP4DolbyVisionConfig reads the base-layer compatibility id of a Dolby Vision config box.
func parseMP4DolbyVisionConfig(payload []byte, st *mp4TrakState) {
	st.hasDV = true
	if len(payload) >= 4 {
		st.dvBLCompat = int((payload[3] >> 4) & 0x0F)
	}
}

// parseMP4Av1C derives bit depth from the AV1CodecConfigurationRecord (high_bitdepth / twelve_bit flags).
func parseMP4Av1C(payload []byte, st *mp4TrakState) {
	if len(payload) < 3 {
		return
	}
	bd := 8
	if (payload[2]>>6)&0x01 == 1 {
		bd = 10
		if (payload[2]>>5)&0x01 == 1 {
			bd = 12
		}
	}
	st.bitDepth = bd
}

// parseMP4AvcC infers bit depth from the AVC decoder configuration record profile indication.
// Only profiles with a single possible bit depth are resolved; High 4:2:2 / High 4:4:4 need the SPS
// scaling list, so they stay unknown (0) exactly like the MKV path leaves them.
func parseMP4AvcC(payload []byte, st *mp4TrakState) {
	if len(payload) < 10 || st.bitDepth != 0 {
		return
	}
	switch payload[1] {
	case 66, 77, 88, 100: // Baseline / Main / Extended / High
		st.bitDepth = 8
	case 110: // High 10
		st.bitDepth = 10
	}
}

// applyMP4VideoHDR finalizes range, bit depth and frame rate for a video track after the tree is walked.
func applyMP4VideoHDR(ms *store.MediaStream, st *mp4TrakState) {
	if st == nil {
		ms.VideoRange = "SDR"
		ms.VideoRangeType = "SDR"
		return
	}
	if st.bitDepth >= 8 && st.bitDepth <= 16 {
		ms.BitDepth = st.bitDepth
	}
	if st.timescale > 0 && st.sampleDelta > 0 {
		fps := float64(st.timescale) / float64(st.sampleDelta)
		if fps >= 10 && fps <= 240 {
			ms.FrameRate = math.Round(fps*1000) / 1000
		}
	}
	switch {
	case st.hasDV:
		ms.VideoRange = "HDR"
		switch {
		case st.dvBLCompat == 1 || st.hasPQ:
			ms.VideoRangeType = "DOVIWithHDR10"
		case st.dvBLCompat == 4 || st.hasHLG:
			ms.VideoRangeType = "DOVIWithHLG"
		default:
			ms.VideoRangeType = "DOVI"
		}
	case st.hasPQ:
		ms.VideoRange = "HDR"
		ms.VideoRangeType = "HDR10"
	case st.hasHLG:
		ms.VideoRange = "HDR"
		ms.VideoRangeType = "HLG"
	default:
		ms.VideoRange = "SDR"
		ms.VideoRangeType = "SDR"
	}
}

func readBoxHeader(b []byte) (size int64, hdrLen int, boxType string) {
	if len(b) < 8 {
		return 0, 0, ""
	}
	sz32 := binary.BigEndian.Uint32(b[0:4])
	boxType = string(b[4:8])
	if sz32 == 1 {
		if len(b) < 16 {
			return 0, 0, ""
		}
		return int64(binary.BigEndian.Uint64(b[8:16])), 16, boxType
	}
	if sz32 == 0 {
		return int64(len(b)), 8, boxType
	}
	return int64(sz32), 8, boxType
}

func boxHeaderLen(b []byte) int {
	_, hl, _ := readBoxHeader(b)
	return hl
}

func mapMP4Codec(fourcc string) string {
	switch strings.ToLower(strings.TrimSpace(fourcc)) {
	case "avc1", "avc3", "dvav", "dva1":
		return "h264"
	case "hvc1", "hev1", "dvh1", "dvhe":
		return "hevc"
	case "av01", "dav1":
		return "av1"
	case "vp09":
		return "vp9"
	case "mp4v":
		return "mpeg4"
	case "mp4a":
		return "aac"
	case "opus":
		return "opus"
	case "ac-3":
		return "ac3"
	case "ec-3":
		return "eac3"
	case "flac":
		return "flac"
	case "tx3g":
		return "mov_text"
	case "wvtt":
		return "vtt"
	default:
		return strings.ToLower(strings.TrimSpace(fourcc))
	}
}

func isMP4VideoFourCC(f string) bool {
	switch strings.ToLower(f) {
	case "avc1", "avc3", "hvc1", "hev1", "av01", "vp09", "mp4v",
		"dvh1", "dvhe", "dva1", "dvav", "dav1":
		return true
	}
	return false
}

func isMP4AudioFourCC(f string) bool {
	switch strings.ToLower(f) {
	case "mp4a", "opus", "ac-3", "ec-3", "flac":
		return true
	}
	return false
}
