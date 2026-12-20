package jellyfin

import (
	"strings"

	"github.com/andreisugu/tektifin/internal/store"
)

// Evidence base for the rules in this file: 19 streams captured from official
// Jellyfin 10.10.7 (digest-pinned fixture image, en-US) during the p17 media
// probe — h264/hevc video, aac audio (stereo and 5.1) and subrip/mov_text
// subtitles (external sidecars and embedded), across MP4 and MKV containers.
//
// The stamped values are official-proven defaults derivable from the existing
// store.MediaStream fields. Anything that needs persistence (subtitle
// IsHearingImpaired true/false, Score, Level, CodecTag, ...) is deliberately
// left unset here and owned by the store/probe work.

// p17ObservedNoneSpatialCodecs lists the codecs for which the captures show
// AudioSpatialFormat="None" on every stream. Unobserved codecs (truehd, eac3,
// dts, flac, opus, vp9, image subtitles, ...) keep the key omitted: their
// official value is PROBE-NEEDED and must not be fabricated.
var p17ObservedNoneSpatialCodecs = map[string]bool{
	"h264":     true,
	"hevc":     true,
	"aac":      true,
	"subrip":   true,
	"mov_text": true,
}

// p17TextSubtitleCodecs lists the text subtitle codecs for which official
// emits SupportsExternalStream=true on every captured subtitle stream,
// including embedded ones. Image subtitle codecs (hdmv_pgs_subtitle, ...) are
// unproven and stay false.
var p17TextSubtitleCodecs = map[string]bool{
	"subrip":   true,
	"ass":      true,
	"vtt":      true,
	"mov_text": true,
}

// stampMediaStreamDefaultsP17 applies the official-proven MediaStreamDto
// defaults for the captured stream types. It must run after the store-derived
// fields are mapped so the VideoRange rule can see whether the store had a
// value.
func stampMediaStreamDefaultsP17(sd *MediaStreamDto, s store.MediaStream) {
	// IsAVC is emitted on every captured stream (no omitempty): true exactly
	// for h264, in both MP4 and MKV containers.
	sd.IsAVC = strings.EqualFold(s.Codec, "h264")

	// AudioSpatialFormat="None" was captured on all 19 streams, but only for
	// the observed codecs; anything else keeps the key omitted.
	if p17ObservedNoneSpatialCodecs[strings.ToLower(s.Codec)] {
		sd.AudioSpatialFormat = "None"
	}

	// Official emits IsHearingImpaired=false on every non-subtitle stream.
	// Subtitle true/false needs a persisted HI flag (store.MediaStream has
	// none), so subtitle streams keep the key omitted until that lands.
	if s.StreamType != "Subtitle" {
		hi := false
		sd.IsHearingImpaired = &hi
	}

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

	// Official emits VideoRange/VideoRangeType="Unknown" on every audio and
	// subtitle stream. Video streams keep the store-derived mapping (set by
	// the caller when known); the official video-when-unset behavior is
	// unproven and stays omitted.
	if s.StreamType != "Video" && s.VideoRange == "" {
		sd.VideoRange = "Unknown"
		sd.VideoRangeType = "Unknown"
	}

	// Official emits SupportsExternalStream=true on all captured subtitle
	// streams, including embedded ones; false on video/audio. Gated to text
	// subtitle codecs because image subtitles are unproven.
	sd.SupportsExternalStream = s.StreamType == "Subtitle" && p17TextSubtitleCodecs[strings.ToLower(s.Codec)]
}
