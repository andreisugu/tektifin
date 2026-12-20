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
// keys that must stay omitted.
type p17StreamMatrixCase struct {
	name       string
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
// stream: IsAVC by codec, AudioSpatialFormat="None", IsHearingImpaired=false,
// no Localized* keys, store-derived VideoRange untouched, no external stream.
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
// IsHearingImpaired stays omitted: the captures show true/false on subtitles
// but store.MediaStream has no HI flag, so that emission is deferred to the
// persistence task.
func p17SubtitleStreamCase(name, codec string, index int, external bool, relPath string) p17StreamMatrixCase {
	want := map[string]any{
		"IsAVC":                  false,
		"AudioSpatialFormat":     "None",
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
		},
		wantKeys:   want,
		wantAbsent: []string{"IsHearingImpaired"},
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
	const subDir = "Movies/Fixture (2024)"
	cases := []p17StreamMatrixCase{
		// audio_subs capture, "Audio Stereo" source (MP4).
		p17VideoStreamCase("audio_subs/Audio Stereo video h264", "h264", true, 0),
		p17AudioStreamCase("audio_subs/Audio Stereo audio aac stereo", 1, 2, "stereo"),
		// audio_subs capture, "Audio Surround" source (MP4, 5.1 AAC).
		p17VideoStreamCase("audio_subs/Audio Surround video h264", "h264", true, 0),
		p17AudioStreamCase("audio_subs/Audio Surround audio aac 5.1", 1, 6, "5.1"),
		// audio_subs capture, "Probe Subs" source (MKV): 4 external sidecars.
		p17SubtitleStreamCase("audio_subs/Probe Subs external subrip forced", "subrip", 0, true, subDir+"/Fixture (2024).eng.forced.srt"),
		p17SubtitleStreamCase("audio_subs/Probe Subs external subrip sdh", "subrip", 1, true, subDir+"/Fixture (2024).eng.sdh.srt"),
		p17SubtitleStreamCase("audio_subs/Probe Subs external subrip eng", "subrip", 2, true, subDir+"/Fixture (2024).eng.srt"),
		p17SubtitleStreamCase("audio_subs/Probe Subs external subrip bare", "subrip", 3, true, subDir+"/Fixture (2024).srt"),
		p17VideoStreamCase("audio_subs/Probe Subs video h264", "h264", true, 4),
		// audio_subs capture, "Probe Subs" source: 3 embedded subrip streams.
		p17SubtitleStreamCase("audio_subs/Probe Subs embedded subrip default", "subrip", 5, false, ""),
		p17SubtitleStreamCase("audio_subs/Probe Subs embedded subrip forced", "subrip", 6, false, ""),
		p17SubtitleStreamCase("audio_subs/Probe Subs embedded subrip hi", "subrip", 7, false, ""),
		// audio_subs capture, "Probe Subs MP4" source (MP4 + mov_text).
		p17VideoStreamCase("audio_subs/Probe Subs MP4 video h264", "h264", true, 0),
		p17AudioStreamCase("audio_subs/Probe Subs MP4 audio aac stereo", 1, 2, "stereo"),
		p17SubtitleStreamCase("audio_subs/Probe Subs MP4 embedded mov_text", "mov_text", 2, false, ""),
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
			got := p17MarshalSingleStream(t, tc.stream)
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
// keys and keep their store-derived (or omitted) VideoRange, and embedded text
// subtitles still get SupportsExternalStream=true with IsHearingImpaired
// omitted.
func TestP17MediaStreamDefaultsNegativeCases(t *testing.T) {
	cases := []p17StreamMatrixCase{
		// Unknown video codec: IsAVC false (still emitted), AudioSpatialFormat
		// omitted, and VideoRange stays omitted because the store has no value
		// (official video-when-unset behavior is unproven).
		{
			name: "unknown codec vp9 video",
			stream: store.MediaStream{
				StreamIndex: 0, StreamType: "Video", Codec: "vp9", Width: 64, Height: 64,
			},
			wantKeys: map[string]any{
				"IsAVC":                  false,
				"IsHearingImpaired":      false,
				"SupportsExternalStream": false,
			},
			wantAbsent: append([]string{
				"AudioSpatialFormat", "VideoRange", "VideoRangeType",
			}, p17LocalizedKeys...),
		},
		// Video stream with store-known HDR range: emitted untouched.
		{
			name: "h264 video store HDR range untouched",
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
		// the type-constant fields still apply.
		{
			name: "unknown codec truehd audio",
			stream: store.MediaStream{
				StreamIndex: 1, StreamType: "Audio", Codec: "truehd", Channels: 8, ChannelLayout: "7.1",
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
		{
			name: "image subtitle hdmv_pgs_subtitle embedded",
			stream: store.MediaStream{
				StreamIndex: 2, StreamType: "Subtitle", Codec: "hdmv_pgs_subtitle", Language: "eng",
			},
			wantKeys: map[string]any{
				"IsAVC":                    false,
				"VideoRange":               "Unknown",
				"VideoRangeType":           "Unknown",
				"SupportsExternalStream":   false,
				"LocalizedDefault":         "Default",
				"LocalizedExternal":        "External",
				"LocalizedForced":          "Forced",
				"LocalizedHearingImpaired": "Hearing Impaired",
				"LocalizedUndefined":       "Undefined",
			},
			wantAbsent: []string{"AudioSpatialFormat", "IsHearingImpaired"},
		},
		// Embedded text subtitle: SupportsExternalStream=true regardless of
		// IsExternal, IsHearingImpaired omitted.
		{
			name: "embedded subrip subtitle external-stream true",
			stream: store.MediaStream{
				StreamIndex: 3, StreamType: "Subtitle", Codec: "subrip", Language: "eng",
			},
			wantKeys: map[string]any{
				"IsAVC":                    false,
				"AudioSpatialFormat":       "None",
				"VideoRange":               "Unknown",
				"VideoRangeType":           "Unknown",
				"SupportsExternalStream":   true,
				"LocalizedDefault":         "Default",
				"LocalizedExternal":        "External",
				"LocalizedForced":          "Forced",
				"LocalizedHearingImpaired": "Hearing Impaired",
				"LocalizedUndefined":       "Undefined",
			},
			wantAbsent: []string{"IsHearingImpaired"},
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
				"VideoRange":               "Unknown",
				"VideoRangeType":           "Unknown",
				"SupportsExternalStream":   true,
				"LocalizedDefault":         "Default",
				"LocalizedExternal":        "External",
				"LocalizedForced":          "Forced",
				"LocalizedHearingImpaired": "Hearing Impaired",
				"LocalizedUndefined":       "Undefined",
			},
			wantAbsent: []string{"IsHearingImpaired"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := p17MarshalSingleStream(t, tc.stream)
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

// p17MarshalSingleStream maps one store stream through buildSingleMediaSource
// and returns the emitted JSON object of the resulting MediaStreamDto.
func p17MarshalSingleStream(t *testing.T, s store.MediaStream) map[string]any {
	t.Helper()
	msi := buildSingleMediaSource(
		"item1", "item1", "Fixture", "Movies/Fixture (2024)/Fixture (2024).mkv",
		"mkv", 8_000_000, 1700000000, 10_000_000,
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
