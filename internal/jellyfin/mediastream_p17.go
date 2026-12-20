package jellyfin

import (
	"strings"

	"github.com/andreisugu/tektifin/internal/store"
)

// Evidence base for the rules in this file: 19 streams captured from official
// Jellyfin 10.10.7 (digest-pinned fixture image, en-US) during the p17 media
// probe — h264/hevc video, aac audio (stereo and 5.1) and subrip/mov_text
// subtitles (external sidecars and embedded), across MP4 and MKV containers —
// extended by the P4-P9 probe captures (TS-container h264, eac3/dts/flac/opus/
// truehd audio, embedded ass/webvtt subtitles, tagged and untagged color).
//
// The stamped values are official-proven defaults derivable from the existing
// store.MediaStream fields. Anything that still needs persistence (Score,
// Level, CodecTag, ...) is deliberately left unset here and owned by the
// store/probe work; subtitle IsHearingImpaired is now persisted by that layer
// (MKV FlagHearingImpaired + .sdh./.hi. sidecar tokens) and mapped below.

// p17ObservedNoneSpatialCodecs lists the codecs for which the captures show
// AudioSpatialFormat="None" on every stream: h264/hevc/aac/subrip/mov_text
// from the P1-P3 probe, extended by eac3/dts/flac/opus/truehd audio and
// ass/vtt/webvtt subtitles from the P4-P9 residual-codec capture (plain
// stereo TrueHD carries no Atmos metadata; the ass/webvtt subtitle streams
// in the codecs2/Probe Subs ASS VTT capture emit "None" too).
// Unobserved codecs (ac3, mp3, vp9, image subtitles, ...) keep the key
// omitted: their official value is PROBE-NEEDED and must not be fabricated.
// Atmos/DTS:X spatial-metadata variants remain unproven (no such metadata is
// producible with stock ffmpeg) and are NOT covered by this gate.
var p17ObservedNoneSpatialCodecs = map[string]bool{
	"h264":     true,
	"hevc":     true,
	"aac":      true,
	"eac3":     true,
	"dts":      true,
	"flac":     true,
	"opus":     true,
	"truehd":   true,
	"subrip":   true,
	"mov_text": true,
	"ass":      true,
	"vtt":      true,
	"webvtt":   true,
}

// p17TextSubtitleCodecs lists the text subtitle codecs for which official
// emits SupportsExternalStream=true on every captured subtitle stream,
// including embedded ones. Image subtitle codecs (hdmv_pgs_subtitle, ...) are
// unproven and stay false.
//
// Both WebVTT spellings are keyed: official 10.10.7 emits Codec="webvtt"
// (the ffprobe codec_name) for WebVTT-in-MKV, while the local probe
// normalizes the same track to "vtt" — either spelling must match.
var p17TextSubtitleCodecs = map[string]bool{
	"subrip":   true,
	"ass":      true,
	"vtt":      true,
	"webvtt":   true,
	"mov_text": true,
}

// p17AVCCContainers lists the item containers for which the captures prove
// h264 arrives AVCC-packaged (IsAVC=true, NalLengthSize="4"): MP4 and MKV.
// MPEG-TS is proven the opposite — Annex-B packaging emits IsAVC=false with
// NalLengthSize="0" — so TS h264 must NOT be stamped true. Every other
// container (m4v, mov, mpg, avi, webm, ...) is UNPROVEN either way:
// PROBE-NEEDED, and IsAVC stays false there rather than fabricated true.
// NalLengthSize itself stays unimplemented (persistence field).
var p17AVCCContainers = map[string]bool{
	"mp4": true,
	"mkv": true,
}

// stampMediaStreamDefaultsP17 applies the official-proven MediaStreamDto
// defaults for the captured stream types. It must run after the store-derived
// fields are mapped so the VideoRange rule can see whether the store had a
// value. container is the item's container (lowercase file extension or
// prober result; buildSingleMediaSource defaults it to "mkv" when empty) and
// drives the container-aware IsAVC rule.
func stampMediaStreamDefaultsP17(sd *MediaStreamDto, s store.MediaStream, container string) {
	// IsAVC is emitted on every captured stream (no omitempty). It tracks the
	// bitstream packaging, not just the codec: true exactly for h264 in the
	// proven-AVCC containers {mp4, mkv}; TS-container h264 is proven false
	// (Annex-B), and all other containers stay false (PROBE-NEEDED, see
	// p17AVCCContainers).
	sd.IsAVC = strings.EqualFold(s.Codec, "h264") && p17AVCCContainers[strings.ToLower(container)]

	// AudioSpatialFormat="None" was captured on every probed stream, but only
	// for the observed codecs; anything else keeps the key omitted.
	if p17ObservedNoneSpatialCodecs[strings.ToLower(s.Codec)] {
		sd.AudioSpatialFormat = "None"
	}

	// Official emits IsHearingImpaired on every captured stream: false on
	// video/audio, and the persisted flag value — true AND false — on
	// subtitle streams (P1-P3 captures show the key present on all captured
	// subtitle streams: embedded hearing_impaired disposition and .sdh.
	// sidecars true, every other captured subtitle false). The flag is
	// persisted by the probe/store layer.
	hi := false
	if s.StreamType == "Subtitle" {
		hi = s.HearingImpaired
	}
	sd.IsHearingImpaired = &hi

	// Localized* are pure constants by stream type in the captures, emitted
	// regardless of the actual flags. The values are the en-US strings; en-US
	// is the only locale the captures prove.
	switch s.StreamType {
	case "Audio":
		sd.LocalizedDefault = "Default"
		sd.LocalizedExternal = "External"
	case "Subtitle":
		sd.LocalizedDefault = "Default"
		sd.LocalizedExternal = "External"
		sd.LocalizedForced = "Forced"
		sd.LocalizedHearingImpaired = "Hearing Impaired"
		sd.LocalizedUndefined = "Undefined"
	}

	// VideoRange/VideoRangeType when the store has no value: official emits
	// "Unknown" on every audio and subtitle stream, and "SDR"/"SDR" on video
	// whose color is unknown (P7 untagged MP4/MKV captures — NOT "Unknown"
	// and NOT omission). A store-known value (mapped by the caller) is kept
	// untouched. ColorRange was never emitted in any capture and
	// ColorSpace/ColorTransfer/ColorPrimaries appear only when tagged — all
	// four stay persistence-owner fields and are not stamped here.
	if s.VideoRange == "" {
		if s.StreamType == "Video" {
			sd.VideoRange = "SDR"
			sd.VideoRangeType = "SDR"
		} else {
			sd.VideoRange = "Unknown"
			sd.VideoRangeType = "Unknown"
		}
	}

	// Official emits SupportsExternalStream=true on all captured subtitle
	// streams, including embedded ones; false on video/audio. Gated to text
	// subtitle codecs because image subtitles are unproven.
	sd.SupportsExternalStream = s.StreamType == "Subtitle" && p17TextSubtitleCodecs[strings.ToLower(s.Codec)]
}
