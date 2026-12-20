package jellyfin

import (
	"encoding/json"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/andreisugu/tektifin/internal/store"
)

// TestP17MediaSourceInfoDirectPlayWireFields verifies the three MediaSourceInfo
// fields that official Jellyfin 10.10.7 always emits for a direct-play File
// source, per the checked-in golden p17_client_flow PlaybackInfo captures:
// "HasSegments": false, "UseMostCompatibleTranscodingProfile": false and
// "RequiredHttpHeaders": {}. It calls the mapping helper chain directly
// (buildMediaSources -> buildSingleMediaSource -> stampDirectPlaySourceFieldsP17).
func TestP17MediaSourceInfoDirectPlayWireFields(t *testing.T) {
	t.Parallel()
	item := &store.Item{
		ID:           "item1",
		Name:         "Fixture",
		RelPath:      "Movies/Fixture/Fixture.mkv",
		Container:    "mkv",
		SizeBytes:    8_000_000,
		MtimeUnix:    1700000000,
		RuntimeTicks: 10_000_000,
		Streams: []store.MediaStream{
			{StreamIndex: 0, StreamType: "Video", Codec: "h264", Width: 1920, Height: 1080, IsDefault: true},
			{StreamIndex: 1, StreamType: "Audio", Codec: "aac", Language: "eng", Channels: 2, IsDefault: true},
			{StreamIndex: 2, StreamType: "Subtitle", Codec: "subrip", Language: "eng", IsDefault: true, IsExternal: true, ExternalRelPath: "Movies/Fixture/Fixture.eng.srt"},
		},
	}
	sources := buildMediaSources(item, nil, nil)
	if len(sources) != 1 {
		t.Fatalf("sources = %d, want 1", len(sources))
	}
	raw, err := json.Marshal(sources[0])
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}

	// Exact emitted key set: the 30 pre-existing fields (all populated by this
	// fixture) plus the 3 stamped direct-play fields.
	want := []string{
		"Bitrate", "Container", "DefaultAudioStreamIndex", "DefaultSubtitleStreamIndex",
		"DirectStreamUrl", "ETag", "Formats", "GenPtsInput", "HasSegments", "Id",
		"IgnoreDts", "IgnoreIndex", "IsInfiniteStream", "IsRemote", "MediaAttachments",
		"MediaStreams", "Name", "Path", "Protocol", "ReadAtNativeFramerate",
		"RequiredHttpHeaders", "RequiresClosing", "RequiresLooping", "RequiresOpening",
		"RunTimeTicks", "Size", "SupportsDirectPlay", "SupportsDirectStream",
		"SupportsProbing", "SupportsTranscoding", "Type",
		"UseMostCompatibleTranscodingProfile", "VideoType",
	}
	got := make([]string, 0, len(fields))
	for k := range fields {
		got = append(got, k)
	}
	sort.Strings(got)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("emitted keys = %v, want %v\nraw: %s", got, want, raw)
	}

	if v, ok := fields["HasSegments"]; !ok || v != false {
		t.Errorf("HasSegments = %v (present %v), want false always emitted: %s", v, ok, raw)
	}
	if v, ok := fields["UseMostCompatibleTranscodingProfile"]; !ok || v != false {
		t.Errorf("UseMostCompatibleTranscodingProfile = %v (present %v), want false always emitted: %s", v, ok, raw)
	}
	headers, ok := fields["RequiredHttpHeaders"]
	if !ok {
		t.Fatalf("RequiredHttpHeaders missing, want {}: %s", raw)
	}
	if m, isMap := headers.(map[string]any); !isMap || len(m) != 0 {
		t.Errorf("RequiredHttpHeaders = %#v, want empty object (not null/absent): %s", headers, raw)
	}
}

// TestP17StampDirectPlaySourceFieldsP17ZeroValue guards the nil-map case: a
// hand-built MediaSourceInfo must still marshal RequiredHttpHeaders as {} (the
// captured official shape), never as null.
func TestP17StampDirectPlaySourceFieldsP17ZeroValue(t *testing.T) {
	t.Parallel()
	var msi MediaSourceInfo
	stampDirectPlaySourceFieldsP17(&msi)
	raw, err := json.Marshal(msi)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	headers, ok := fields["RequiredHttpHeaders"]
	if !ok {
		t.Fatalf("RequiredHttpHeaders missing on zero-value source: %s", raw)
	}
	if m, isMap := headers.(map[string]any); !isMap || len(m) != 0 {
		t.Errorf("RequiredHttpHeaders = %#v, want empty object: %s", headers, raw)
	}
	if v, ok := fields["HasSegments"]; !ok || v != false {
		t.Errorf("HasSegments = %v (present %v), want false: %s", v, ok, raw)
	}
	if v, ok := fields["UseMostCompatibleTranscodingProfile"]; !ok || v != false {
		t.Errorf("UseMostCompatibleTranscodingProfile = %v (present %v), want false: %s", v, ok, raw)
	}
}

// TestP17MediaSourceInfoContractKinds pins the contract JSON types and the
// always-emitted (no omitempty) semantics of the three stamped fields:
// contract.json marks HasSegments/UseMostCompatibleTranscodingProfile as
// non-nullable booleans and RequiredHttpHeaders as a map, and the golden
// captures show all three present on every direct-play source.
func TestP17MediaSourceInfoContractKinds(t *testing.T) {
	t.Parallel()
	typ := reflect.TypeOf(MediaSourceInfo{})
	for _, tc := range []struct {
		field    string
		wantKind reflect.Kind
	}{
		{"HasSegments", reflect.Bool},
		{"UseMostCompatibleTranscodingProfile", reflect.Bool},
		{"RequiredHttpHeaders", reflect.Map},
	} {
		f, ok := typ.FieldByName(tc.field)
		if !ok {
			t.Errorf("MediaSourceInfo.%s is missing", tc.field)
			continue
		}
		if f.Type.Kind() != tc.wantKind {
			t.Errorf("MediaSourceInfo.%s kind = %s, want %s", tc.field, f.Type.Kind(), tc.wantKind)
		}
		tag := f.Tag.Get("json")
		if tag != tc.field {
			t.Errorf("MediaSourceInfo.%s json tag = %q, want %q (no omitempty: always emitted)", tc.field, tag, tc.field)
		}
		if strings.Contains(tag, "omitempty") {
			t.Errorf("MediaSourceInfo.%s must not use omitempty: official always emits it", tc.field)
		}
	}
}
