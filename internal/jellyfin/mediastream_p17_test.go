package jellyfin

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/andreisugu/tektifin/internal/store"
)

// p17StreamMatrixCase is one captured official stream replayed through
// buildSingleMediaSource. wantKeys lists the exact expected emitted values for
// the fields owned by stampMediaStreamDefaultsP17; wantAbsent lists in-scope
// keys that must stay omitted. container is the item container for the
// container-aware IsAVC rule; empty defaults to "mkv" (the
// buildSingleMediaSource default and the container of the P1-P3 captures).
type p17StreamMatrixCase struct {
	name       string
	container  string
	stream     store.MediaStream
	wantKeys   map[string]any
	wantAbsent []string
}

var p17LocalizedAll = map[string]any{
	"LocalizedDefault":         "Default",
	"LocalizedExternal":        "External",
	"LocalizedForced":          "Forced",
	"LocalizedHearingImpaired": "Hearing Impaired",
	"LocalizedUndefined":       "Undefined",
}

var p17LocalizedAudio = map[string]any{
	"LocalizedDefault":  "Default",
	"LocalizedExternal": "External",
}

var p17LocalizedKeys = []string{
	"LocalizedDefault", "LocalizedExternal", "LocalizedForced",
	"LocalizedHearingImpaired", "LocalizedUndefined",
}

// p17VideoStreamCase builds the expectation shared by every captured video
// stream: IsAVC by codec and container, AudioSpatialFormat="None",
// IsHearingImpaired=false, no Localized* keys, store-derived VideoRange
// untouched, no external stream.
func p17VideoStreamCase(name, codec string, isAVC bool, index int) p17StreamMatrixCase {
	return p17StreamMatrixCase{
		name: name,
		stream: store.MediaStream{
			StreamIndex: index, StreamType: "Video", Codec: codec,
			VideoRange: "SDR", VideoRangeType: "SDR", Width: 64, Height: 64,
		},
		wantKeys: map[string]any{
			"IsAVC":                  isAVC,
			"AudioSpatialFormat":     "None",
			"IsHearingImpaired":      false,
			"VideoRange":             "SDR",
			"VideoRangeType":         "SDR",
			"SupportsExternalStream": false,
		},
		wantAbsent: p17LocalizedKeys,
	}
}

// p17AudioStreamCase builds the expectation shared by every captured audio
// stream: IsAVC=false, AudioSpatialFormat="None", IsHearingImpaired=false,
// LocalizedDefault+LocalizedExternal only, VideoRange/Type="Unknown".
func p17AudioStreamCase(name string, index int, channels int, layout string) p17StreamMatrixCase {
	want := map[string]any{
		"IsAVC":                  false,
		"AudioSpatialFormat":     "None",
		"IsHearingImpaired":      false,
		"VideoRange":             "Unknown",
		"VideoRangeType":         "Unknown",
		"SupportsExternalStream": false,
	}
	for k, v := range p17LocalizedAudio {
		want[k] = v
	}
	return p17StreamMatrixCase{
		name: name,
		stream: store.MediaStream{
			StreamIndex: index, StreamType: "Audio", Codec: "aac",
			Channels: channels, ChannelLayout: layout, SampleRate: 44100,
		},
		wantKeys: want,
		wantAbsent: []string{
			"LocalizedForced", "LocalizedHearingImpaired", "LocalizedUndefined",
		},
	}
}

// p17SubtitleStreamCase builds the expectation shared by every captured
// subtitle stream (external sidecar or embedded, subrip or mov_text):
// IsAVC=false, AudioSpatialFormat="None", all five Localized* constants,
// VideoRange/Type="Unknown", SupportsExternalStream=true even when embedded.
// IsHearingImpaired is emitted from the persisted store flag — true AND
// false — matching the captures, which show the key present on every captured
// subtitle stream (hi mirrors the captured value: the .sdh. sidecar and the
// embedded hearing_impaired disposition are true, all others false).
func p17SubtitleStreamCase(name, codec string, index int, external bool, relPath string, hi bool) p17StreamMatrixCase {
	want := map[string]any{
		"IsAVC":                  false,
		"AudioSpatialFormat":     "None",
		"IsHearingImpaired":      hi,
		"VideoRange":             "Unknown",
		"VideoRangeType":         "Unknown",
		"SupportsExternalStream": true,
	}
	for k, v := range p17LocalizedAll {
		want[k] = v
	}
	return p17StreamMatrixCase{
		name: name,
		stream: store.MediaStream{
			StreamIndex: index, StreamType: "Subtitle", Codec: codec,
			Language: "eng", IsExternal: external, ExternalRelPath: relPath,
			HearingImpaired: hi,
		},
		wantKeys: want,
	}
}

// TestP17MediaStreamOfficialDefaultsMatrix replays the 19 streams captured
// from official Jellyfin 10.10.7 (digest-pinned fixture image, en-US) during
// the p17 media probe — 5 h264 video, 1 hevc video, 5 aac audio, 7 subrip
// subtitles (4 external sidecars + 3 embedded) and 1 mov_text subtitle, across
// MP4 and MKV containers — and asserts the per-stream emission matrix for the
// fields stamped by stampMediaStreamDefaultsP17. Expected values are derived
// from the capture matrices; paths are synthetic, never container host paths.
func TestP17MediaStreamOfficialDefaultsMatrix(t *testing.T) {
	t.Parallel()
	const subDir = "Movies/Fixture (2024)"
	cases := []p17StreamMatrixCase{
		// audio_subs capture, "Audio Stereo" source (MP4).
		p17VideoStreamCase("audio_subs/Audio Stereo video h264", "h264", true, 0),
		p17AudioStreamCase("audio_subs/Audio Stereo audio aac stereo", 1, 2, "stereo"),
		// audio_subs capture, "Audio Surround" source (MP4, 5.1 AAC).
		p17VideoStreamCase("audio_subs/Audio Surround video h264", "h264", true, 0),
		p17AudioStreamCase("audio_subs/Audio Surround audio aac 5.1", 1, 6, "5.1"),
		// audio_subs capture, "Probe Subs" source (MKV): 4 external sidecars.
		p17SubtitleStreamCase("audio_subs/Probe Subs external subrip forced", "subrip", 0, true, subDir+"/Fixture (2024).eng.forced.srt", false),
		p17SubtitleStreamCase("audio_subs/Probe Subs external subrip sdh", "subrip", 1, true, subDir+"/Fixture (2024).eng.sdh.srt", true),
		p17SubtitleStreamCase("audio_subs/Probe Subs external subrip eng", "subrip", 2, true, subDir+"/Fixture (2024).eng.srt", false),
		p17SubtitleStreamCase("audio_subs/Probe Subs external subrip bare", "subrip", 3, true, subDir+"/Fixture (2024).srt", false),
		p17VideoStreamCase("audio_subs/Probe Subs video h264", "h264", true, 4),
		// audio_subs capture, "Probe Subs" source: 3 embedded subrip streams.
		p17SubtitleStreamCase("audio_subs/Probe Subs embedded subrip default", "subrip", 5, false, "", false),
		p17SubtitleStreamCase("audio_subs/Probe Subs embedded subrip forced", "subrip", 6, false, "", false),
		// idx 7 is the captured embedded hearing_impaired disposition stream
		// (MKV FlagHearingImpaired): IsHearingImpaired=true from the
		// persisted flag. The captured DisplayTitle segment ("English -
		// Hearing Impaired - SUBRIP") is NOT replayed here: the local
		// DisplayTitle builder appends flag segments after the codec while
		// official inserts them before it, so no segment is invented.
		p17SubtitleStreamCase("audio_subs/Probe Subs embedded subrip hi", "subrip", 7, false, "", true),
		// audio_subs capture, "Probe Subs MP4" source (MP4 + mov_text).
		p17VideoStreamCase("audio_subs/Probe Subs MP4 video h264", "h264", true, 0),
		p17AudioStreamCase("audio_subs/Probe Subs MP4 audio aac stereo", 1, 2, "stereo"),
		p17SubtitleStreamCase("audio_subs/Probe Subs MP4 embedded mov_text", "mov_text", 2, false, "", false),
		// codecs capture, "Probe H264 MKV" source.
		p17VideoStreamCase("codecs/Probe H264 MKV video h264", "h264", true, 0),
		p17AudioStreamCase("codecs/Probe H264 MKV audio aac stereo", 1, 2, "stereo"),
		// codecs capture, "Probe HEVC MKV" source.
		p17VideoStreamCase("codecs/Probe HEVC MKV video hevc", "hevc", false, 0),
		p17AudioStreamCase("codecs/Probe HEVC MKV audio aac stereo", 1, 2, "stereo"),
	}
	if len(cases) != 19 {
		t.Fatalf("matrix cases = %d, want 19 captured streams", len(cases))
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.marshal(t)
			for k, want := range tc.wantKeys {
				v, ok := got[k]
				if !ok {
					t.Errorf("key %s missing, want %v; emitted: %v", k, want, got)
					continue
				}
				if !reflect.DeepEqual(v, want) {
					t.Errorf("key %s = %v, want %v", k, v, want)
				}
			}
			for _, k := range tc.wantAbsent {
				if v, ok := got[k]; ok {
					t.Errorf("key %s must be omitted, got %v", k, v)
				}
			}
		})
	}
}

// TestP17MediaStreamDefaultsNegativeCases pins the gating rules: unobserved
// codecs keep AudioSpatialFormat omitted and IsAVC=false, image subtitle
// codecs keep SupportsExternalStream=false, video streams emit no Localized*
// keys and keep their store-derived VideoRange (or the P7 SDR default when
// the store has none), and subtitle streams emit IsHearingImpaired from the
// persisted store flag (false when unset) instead of omitting the key.
func TestP17MediaStreamDefaultsNegativeCases(t *testing.T) {
	t.Parallel()
	cases := []p17StreamMatrixCase{
		// Unknown video codec: IsAVC false (still emitted), AudioSpatialFormat
		// omitted, and — per the P7 verdict — a video stream whose store has
		// no VideoRange emits the official color-unknown default SDR/SDR
		// (previously omitted as PROBE-NEEDED).
		{
			name: "unknown codec vp9 video",
			stream: store.MediaStream{
				StreamIndex: 0, StreamType: "Video", Codec: "vp9", Width: 64, Height: 64,
			},
			wantKeys: map[string]any{
				"IsAVC":                  false,
				"IsHearingImpaired":      false,
				"VideoRange":             "SDR",
				"VideoRangeType":         "SDR",
				"SupportsExternalStream": false,
			},
			wantAbsent: append([]string{
				"AudioSpatialFormat",
			}, p17LocalizedKeys...),
		},
		// Video stream with store-known HDR range: emitted untouched (P7
		// tagged capture keeps the store value; only the unset case defaults).
		{
			name: "tagged video store HDR range kept (P7)",
			stream: store.MediaStream{
				StreamIndex: 0, StreamType: "Video", Codec: "h264",
				VideoRange: "HDR", VideoRangeType: "HDR10", Width: 3840, Height: 2160,
			},
			wantKeys: map[string]any{
				"IsAVC":                  true,
				"AudioSpatialFormat":     "None",
				"IsHearingImpaired":      false,
				"VideoRange":             "HDR",
				"VideoRangeType":         "HDR10",
				"SupportsExternalStream": false,
			},
			wantAbsent: p17LocalizedKeys,
		},
		// Unknown audio codec: AudioSpatialFormat omitted (PROBE-NEEDED), but
		// the type-constant fields still apply. ac3 stays unproven — the
		// P4-P9 capture proved eac3 (a different codec) emits "None", and
		// truehd joined the proven set there too.
		{
			name: "unknown codec ac3 audio",
			stream: store.MediaStream{
				StreamIndex: 1, StreamType: "Audio", Codec: "ac3", Channels: 6, ChannelLayout: "5.1",
			},
			wantKeys: map[string]any{
				"IsAVC":                  false,
				"IsHearingImpaired":      false,
				"VideoRange":             "Unknown",
				"VideoRangeType":         "Unknown",
				"SupportsExternalStream": false,
				"LocalizedDefault":       "Default",
				"LocalizedExternal":      "External",
			},
			wantAbsent: []string{
				"AudioSpatialFormat", "LocalizedForced",
				"LocalizedHearingImpaired", "LocalizedUndefined",
			},
		},
		// Image subtitle codec: SupportsExternalStream stays false and
		// AudioSpatialFormat stays omitted (unobserved codec), while the
		// subtitle Localized* constants and "Unknown" range still apply.
		// IsHearingImpaired is now emitted from the store flag on every
		// subtitle stream by stream type (false here); the PGS codec itself
		// remains unproven in the captures for the other stamped fields.
		{
			name: "image subtitle hdmv_pgs_subtitle embedded",
			stream: store.MediaStream{
				StreamIndex: 2, StreamType: "Subtitle", Codec: "hdmv_pgs_subtitle", Language: "eng",
			},
			wantKeys: map[string]any{
				"IsAVC":                    false,
				"IsHearingImpaired":        false,
				"VideoRange":               "Unknown",
				"VideoRangeType":           "Unknown",
				"SupportsExternalStream":   false,
				"LocalizedDefault":         "Default",
				"LocalizedExternal":        "External",
				"LocalizedForced":          "Forced",
				"LocalizedHearingImpaired": "Hearing Impaired",
				"LocalizedUndefined":       "Undefined",
			},
			wantAbsent: []string{"AudioSpatialFormat"},
		},
		// Embedded text subtitle: SupportsExternalStream=true regardless of
		// IsExternal, IsHearingImpaired emitted from the store flag (false
		// when the store has no HI flag set).
		{
			name: "embedded subrip subtitle external-stream true",
			stream: store.MediaStream{
				StreamIndex: 3, StreamType: "Subtitle", Codec: "subrip", Language: "eng",
			},
			wantKeys: map[string]any{
				"IsAVC":                    false,
				"AudioSpatialFormat":       "None",
				"IsHearingImpaired":        false,
				"VideoRange":               "Unknown",
				"VideoRangeType":           "Unknown",
				"SupportsExternalStream":   true,
				"LocalizedDefault":         "Default",
				"LocalizedExternal":        "External",
				"LocalizedForced":          "Forced",
				"LocalizedHearingImpaired": "Hearing Impaired",
				"LocalizedUndefined":       "Undefined",
			},
		},
		// Codec matching is case-insensitive for the stamped rules.
		{
			name: "case-insensitive H264 video",
			stream: store.MediaStream{
				StreamIndex: 0, StreamType: "Video", Codec: "H264",
				VideoRange: "SDR", VideoRangeType: "SDR",
			},
			wantKeys: map[string]any{
				"IsAVC":                  true,
				"AudioSpatialFormat":     "None",
				"IsHearingImpaired":      false,
				"VideoRange":             "SDR",
				"VideoRangeType":         "SDR",
				"SupportsExternalStream": false,
			},
			wantAbsent: p17LocalizedKeys,
		},
		{
			name: "case-insensitive AAC audio",
			stream: store.MediaStream{
				StreamIndex: 1, StreamType: "Audio", Codec: "AAC", Channels: 2, ChannelLayout: "stereo",
			},
			wantKeys: map[string]any{
				"IsAVC":                  false,
				"AudioSpatialFormat":     "None",
				"IsHearingImpaired":      false,
				"VideoRange":             "Unknown",
				"VideoRangeType":         "Unknown",
				"SupportsExternalStream": false,
				"LocalizedDefault":       "Default",
				"LocalizedExternal":      "External",
			},
			wantAbsent: []string{
				"LocalizedForced", "LocalizedHearingImpaired", "LocalizedUndefined",
			},
		},
		{
			name: "case-insensitive SUBRIP subtitle",
			stream: store.MediaStream{
				StreamIndex: 2, StreamType: "Subtitle", Codec: "SUBRIP", Language: "eng",
			},
			wantKeys: map[string]any{
				"IsAVC":                    false,
				"AudioSpatialFormat":       "None",
				"IsHearingImpaired":        false,
				"VideoRange":               "Unknown",
				"VideoRangeType":           "Unknown",
				"SupportsExternalStream":   true,
				"LocalizedDefault":         "Default",
				"LocalizedExternal":        "External",
				"LocalizedForced":          "Forced",
				"LocalizedHearingImpaired": "Hearing Impaired",
				"LocalizedUndefined":       "Undefined",
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.marshal(t)
			for k, want := range tc.wantKeys {
				v, ok := got[k]
				if !ok {
					t.Errorf("key %s missing, want %v; emitted: %v", k, want, got)
					continue
				}
				if !reflect.DeepEqual(v, want) {
					t.Errorf("key %s = %v, want %v", k, v, want)
				}
			}
			for _, k := range tc.wantAbsent {
				if v, ok := got[k]; ok {
					t.Errorf("key %s must be omitted, got %v", k, v)
				}
			}
		})
	}
}

// TestP17MediaStreamP4P9ProbeCorrections replays the P4-P9 official probe
// captures that corrected the integrated P1-P3 rules: TS-container h264
// (IsAVC false, Annex-B) vs the proven-AVCC containers, unproven containers
// (m4v) staying false, the webvtt codec key, the extended
// AudioSpatialFormat="None" gate (eac3/dts/flac/opus/truehd), and the P7
// video-when-unset SDR default. Expected values derive from the P4-P9 capture
// matrices (/tmp/p17-media-p4-p9-evidence); paths are synthetic.
func TestP17MediaStreamP4P9ProbeCorrections(t *testing.T) {
	t.Parallel()
	cases := []p17StreamMatrixCase{
		// P-residual verdict: TS-container h264 emits IsAVC=false with
		// NalLengthSize="0" (Annex-B packaging), unlike MP4/MKV AVCC
		// (IsAVC=true, NalLengthSize="4"). NalLengthSize itself stays
		// unimplemented — it is not a MediaStreamDto field (persistence
		// owner), so its absence is structural.
		{
			name:      "codecs2/Probe TS H264 video h264 in ts container",
			container: "ts",
			stream: store.MediaStream{
				StreamIndex: 0, StreamType: "Video", Codec: "h264",
				VideoRange: "SDR", VideoRangeType: "SDR", Width: 64, Height: 64,
			},
			wantKeys: map[string]any{
				"IsAVC":                  false,
				"AudioSpatialFormat":     "None",
				"IsHearingImpaired":      false,
				"VideoRange":             "SDR",
				"VideoRangeType":         "SDR",
				"SupportsExternalStream": false,
			},
			wantAbsent: p17LocalizedKeys,
		},
		// m4v is UNPROVEN either way (PROBE-NEEDED, see p17AVCCContainers):
		// IsAVC stays false rather than fabricated true, even though the
		// local MP4 prober also handles .m4v files.
		{
			name:      "m4v h264 video IsAVC false (PROBE-NEEDED container)",
			container: "m4v",
			stream: store.MediaStream{
				StreamIndex: 0, StreamType: "Video", Codec: "h264",
				VideoRange: "SDR", VideoRangeType: "SDR", Width: 64, Height: 64,
			},
			wantKeys: map[string]any{
				"IsAVC":                  false,
				"AudioSpatialFormat":     "None",
				"IsHearingImpaired":      false,
				"VideoRange":             "SDR",
				"VideoRangeType":         "SDR",
				"SupportsExternalStream": false,
			},
			wantAbsent: p17LocalizedKeys,
		},
		// Proven-AVCC controls: MP4 keeps IsAVC=true for h264, and the
		// container match is case-insensitive.
		{
			name:      "mp4 h264 video IsAVC true (AVCC control)",
			container: "mp4",
			stream: store.MediaStream{
				StreamIndex: 0, StreamType: "Video", Codec: "h264",
				VideoRange: "SDR", VideoRangeType: "SDR", Width: 64, Height: 64,
			},
			wantKeys: map[string]any{
				"IsAVC":                  true,
				"AudioSpatialFormat":     "None",
				"IsHearingImpaired":      false,
				"VideoRange":             "SDR",
				"VideoRangeType":         "SDR",
				"SupportsExternalStream": false,
			},
			wantAbsent: p17LocalizedKeys,
		},
		{
			name:      "case-insensitive container MP4 h264 IsAVC true",
			container: "MP4",
			stream: store.MediaStream{
				StreamIndex: 0, StreamType: "Video", Codec: "h264",
				VideoRange: "SDR", VideoRangeType: "SDR", Width: 64, Height: 64,
			},
			wantKeys: map[string]any{
				"IsAVC":                  true,
				"AudioSpatialFormat":     "None",
				"IsHearingImpaired":      false,
				"VideoRange":             "SDR",
				"VideoRangeType":         "SDR",
				"SupportsExternalStream": false,
			},
			wantAbsent: p17LocalizedKeys,
		},
		// P4-P9 verdict: embedded WebVTT-in-MKV emits Codec="webvtt" (the
		// ffprobe name, NOT "vtt") with IsTextSubtitleStream=true and
		// SupportsExternalStream=true. The same capture shows
		// AudioSpatialFormat="None" on the webvtt stream, so the spatial gate
		// covers it (parent amendment after verifying the codecs2 matrix
		// values directly). ColorRange/ColorSpace/ColorTransfer/
		// ColorPrimaries are not MediaStreamDto fields (persistence owner).
		{
			name: "codecs2/Probe Subs ASS VTT embedded webvtt subtitle",
			stream: store.MediaStream{
				StreamIndex: 3, StreamType: "Subtitle", Codec: "webvtt",
				Language: "spa", IsForced: true,
			},
			wantKeys: map[string]any{
				"IsAVC":                    false,
				"AudioSpatialFormat":       "None",
				"IsHearingImpaired":        false,
				"IsTextSubtitleStream":     true,
				"VideoRange":               "Unknown",
				"VideoRangeType":           "Unknown",
				"SupportsExternalStream":   true,
				"LocalizedDefault":         "Default",
				"LocalizedExternal":        "External",
				"LocalizedForced":          "Forced",
				"LocalizedHearingImpaired": "Hearing Impaired",
				"LocalizedUndefined":       "Undefined",
			},
		},
		// Embedded ass is covered by the existing keys ("ass" is in
		// p17TextSubtitleCodecs, the dto.go IsTextSubtitleStream rule, and
		// — per the same codecs2 capture values — the spatial gate); this
		// case verifies all proven fields stay true.
		{
			name: "codecs2/Probe Subs ASS VTT embedded ass subtitle",
			stream: store.MediaStream{
				StreamIndex: 2, StreamType: "Subtitle", Codec: "ass",
				Language: "eng", IsDefault: true,
			},
			wantKeys: map[string]any{
				"IsAVC":                    false,
				"AudioSpatialFormat":       "None",
				"IsHearingImpaired":        false,
				"IsTextSubtitleStream":     true,
				"VideoRange":               "Unknown",
				"VideoRangeType":           "Unknown",
				"SupportsExternalStream":   true,
				"LocalizedDefault":         "Default",
				"LocalizedExternal":        "External",
				"LocalizedForced":          "Forced",
				"LocalizedHearingImpaired": "Hearing Impaired",
				"LocalizedUndefined":       "Undefined",
			},
		},
		// P7 verdict: an untagged video (store has no VideoRange) emits
		// VideoRange/VideoRangeType="SDR"/"SDR" — the official default when
		// color is unknown — NOT "Unknown" and NOT omission. This resolves
		// the previous PROBE-NEEDED deferral. The tagged counterpart (store
		// value kept) is pinned in TestP17MediaStreamDefaultsNegativeCases.
		{
			name:      "video_meta/Probe Untagged MP4 video h264 store range empty defaults SDR",
			container: "mp4",
			stream: store.MediaStream{
				StreamIndex: 0, StreamType: "Video", Codec: "h264", Width: 64, Height: 64,
			},
			wantKeys: map[string]any{
				"IsAVC":                  true,
				"AudioSpatialFormat":     "None",
				"IsHearingImpaired":      false,
				"VideoRange":             "SDR",
				"VideoRangeType":         "SDR",
				"SupportsExternalStream": false,
			},
			wantAbsent: p17LocalizedKeys,
		},
	}
	// P4-P9 residual-codec verdict: all five audio codecs emit
	// AudioSpatialFormat="None" (plain stereo TrueHD carries no Atmos
	// metadata). Atmos/DTS:X spatial variants remain unproven.
	for _, codec := range []string{"eac3", "dts", "flac", "opus", "truehd"} {
		cases = append(cases, p17StreamMatrixCase{
			name: "codecs2/Probe Audio Codecs audio " + codec + " spatial None",
			stream: store.MediaStream{
				StreamIndex: 1, StreamType: "Audio", Codec: codec,
				Channels: 2, ChannelLayout: "stereo", SampleRate: 48000,
			},
			wantKeys: map[string]any{
				"IsAVC":                  false,
				"AudioSpatialFormat":     "None",
				"IsHearingImpaired":      false,
				"VideoRange":             "Unknown",
				"VideoRangeType":         "Unknown",
				"SupportsExternalStream": false,
				"LocalizedDefault":       "Default",
				"LocalizedExternal":      "External",
			},
			wantAbsent: []string{
				"LocalizedForced", "LocalizedHearingImpaired", "LocalizedUndefined",
			},
		})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.marshal(t)
			for k, want := range tc.wantKeys {
				v, ok := got[k]
				if !ok {
					t.Errorf("key %s missing, want %v; emitted: %v", k, want, got)
					continue
				}
				if !reflect.DeepEqual(v, want) {
					t.Errorf("key %s = %v, want %v", k, v, want)
				}
			}
			for _, k := range tc.wantAbsent {
				if v, ok := got[k]; ok {
					t.Errorf("key %s must be omitted, got %v", k, v)
				}
			}
		})
	}
}

// TestP17MediaStreamContractKinds pins the JSON kinds and the always-emitted
// (no omitempty) semantics of the stamped fields: official emits IsAVC and
// SupportsExternalStream on every stream, while AudioSpatialFormat,
// IsHearingImpaired and the Localized* constants are omitempty.
func TestP17MediaStreamContractKinds(t *testing.T) {
	t.Parallel()
	typ := reflect.TypeOf(MediaStreamDto{})
	for _, tc := range []struct {
		field    string
		wantKind reflect.Kind
		tag      string
	}{
		{"IsAVC", reflect.Bool, "IsAVC"},
		{"SupportsExternalStream", reflect.Bool, "SupportsExternalStream"},
		{"AudioSpatialFormat", reflect.String, "AudioSpatialFormat,omitempty"},
		{"IsHearingImpaired", reflect.Ptr, "IsHearingImpaired,omitempty"},
		{"LocalizedDefault", reflect.String, "LocalizedDefault,omitempty"},
		{"LocalizedExternal", reflect.String, "LocalizedExternal,omitempty"},
		{"LocalizedForced", reflect.String, "LocalizedForced,omitempty"},
		{"LocalizedHearingImpaired", reflect.String, "LocalizedHearingImpaired,omitempty"},
		{"LocalizedUndefined", reflect.String, "LocalizedUndefined,omitempty"},
	} {
		f, ok := typ.FieldByName(tc.field)
		if !ok {
			t.Errorf("MediaStreamDto.%s is missing", tc.field)
			continue
		}
		if f.Type.Kind() != tc.wantKind {
			t.Errorf("MediaStreamDto.%s kind = %s, want %s", tc.field, f.Type.Kind(), tc.wantKind)
		}
		if tag := f.Tag.Get("json"); tag != tc.tag {
			t.Errorf("MediaStreamDto.%s json tag = %q, want %q", tc.field, tag, tc.tag)
		}
	}
}

// marshal runs the case through buildSingleMediaSource; an empty container
// defaults to "mkv" (the buildSingleMediaSource default and the container of
// every P1-P3 matrix capture).
func (tc p17StreamMatrixCase) marshal(t *testing.T) map[string]any {
	t.Helper()
	container := tc.container
	if container == "" {
		container = "mkv"
	}
	return p17MarshalSingleStreamInContainer(t, tc.stream, container)
}

// p17MarshalSingleStreamInContainer maps one store stream through
// buildSingleMediaSource with an explicit item container (the IsAVC rule is
// container-aware) and returns the emitted JSON object of the resulting
// MediaStreamDto.
func p17MarshalSingleStreamInContainer(t *testing.T, s store.MediaStream, container string) map[string]any {
	t.Helper()
	msi := buildSingleMediaSource(
		"item1", "item1", "Fixture", "Movies/Fixture (2024)/Fixture (2024)."+container,
		container, 8_000_000, 1700000000, 10_000_000,
		[]store.MediaStream{s}, nil, nil,
	)
	if len(msi.MediaStreams) != 1 {
		t.Fatalf("MediaStreams = %d, want 1", len(msi.MediaStreams))
	}
	raw, err := json.Marshal(msi.MediaStreams[0])
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	return fields
}
