package jellyfin

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/andreisugu/tektifin/internal/store"
)

func TestP17SharedDTOContractFields(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		typ    reflect.Type
		fields map[string]reflect.Kind
	}{
		{
			name: "SessionInfoDto",
			typ:  reflect.TypeOf(SessionInfoDto{}),
			fields: map[string]reflect.Kind{
				"AdditionalUsers":          reflect.Slice,
				"DeviceType":               reflect.String,
				"HasCustomDeviceName":      reflect.Bool,
				"LastPausedDate":           reflect.Pointer,
				"LastPlaybackCheckIn":      reflect.String,
				"NowPlayingQueue":          reflect.Slice,
				"NowPlayingQueueFullItems": reflect.Slice,
				"PlaylistItemId":           reflect.String,
				"RemoteEndPoint":           reflect.String,
				"TranscodingInfo":          reflect.Pointer,
				"UserPrimaryImageTag":      reflect.String,
			},
		},
		{
			name: "PlayerStateInfo",
			typ:  reflect.TypeOf(PlayerStateInfo{}),
			fields: map[string]reflect.Kind{
				"LiveStreamId":  reflect.String,
				"PlaybackOrder": reflect.String,
				"PositionTicks": reflect.Pointer,
				"RepeatMode":    reflect.String,
				"VolumeLevel":   reflect.Pointer,
			},
		},
		{
			name: "UserDto",
			typ:  reflect.TypeOf(UserDto{}),
			fields: map[string]reflect.Kind{
				"PrimaryImageAspectRatio": reflect.Pointer,
				"ServerName":              reflect.String,
			},
		},
		{
			name: "PlaybackInfoResponse",
			typ:  reflect.TypeOf(PlaybackInfoResponse{}),
			fields: map[string]reflect.Kind{
				"ErrorCode": reflect.String,
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			for name, wantKind := range tc.fields {
				field, ok := tc.typ.FieldByName(name)
				if !ok {
					t.Errorf("%s.%s is missing", tc.name, name)
					continue
				}
				if field.Type.Kind() != wantKind {
					t.Errorf("%s.%s kind = %s, want %s", tc.name, name, field.Type.Kind(), wantKind)
				}
				tag := strings.Split(field.Tag.Get("json"), ",")[0]
				if tag != name {
					t.Errorf("%s.%s JSON name = %q, want %q", tc.name, name, tag, name)
				}
			}
		})
	}
}

func TestP17SessionDTOKnownIdleState(t *testing.T) {
	t.Parallel()
	sess := &store.Session{
		Token:      strings.Repeat("a", 64),
		Client:     "TestClient",
		Device:     "TestDevice",
		DeviceID:   "test-device",
		Version:    "1.0",
		LastSeenAt: 1_700_000_000,
	}
	u := &store.User{ID: "test-user", Username: "tester", AvatarTag: "avatar-tag"}
	got := toSessionDto(sess, u, "test-server")

	if got.LastPlaybackCheckIn != formatISO(sess.LastSeenAt) {
		t.Errorf("LastPlaybackCheckIn = %q, want %q", got.LastPlaybackCheckIn, formatISO(sess.LastSeenAt))
	}
	if got.UserPrimaryImageTag != u.AvatarTag {
		t.Errorf("UserPrimaryImageTag = %q, want %q", got.UserPrimaryImageTag, u.AvatarTag)
	}
	if got.PlayState == nil {
		t.Fatal("idle PlayState is nil")
	}
	if got.PlayState.PlaybackOrder != "Default" || got.PlayState.RepeatMode != "RepeatNone" {
		t.Errorf("idle playback defaults = %q/%q, want Default/RepeatNone", got.PlayState.PlaybackOrder, got.PlayState.RepeatMode)
	}
	if got.AdditionalUsers == nil || len(got.AdditionalUsers) != 0 {
		t.Errorf("AdditionalUsers = %#v, want an empty collection", got.AdditionalUsers)
	}
	if got.NowPlayingQueue == nil || len(got.NowPlayingQueue) != 0 {
		t.Errorf("NowPlayingQueue = %#v, want an empty collection", got.NowPlayingQueue)
	}
	if got.NowPlayingQueueFullItems == nil || len(got.NowPlayingQueueFullItems) != 0 {
		t.Errorf("NowPlayingQueueFullItems = %#v, want an empty collection", got.NowPlayingQueueFullItems)
	}
	if got.DeviceType != "" || got.LastPausedDate != nil || got.PlaylistItemId != "" || got.RemoteEndPoint != "" || got.TranscodingInfo != nil {
		t.Errorf("unknown session state was fabricated: %+v", got)
	}

	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"DeviceType", "LastPausedDate", "PlaylistItemId", "RemoteEndPoint", "TranscodingInfo"} {
		if _, present := fields[key]; present {
			t.Errorf("unknown optional field %s was emitted: %s", key, raw)
		}
	}
	for _, key := range []string{"AdditionalUsers", "NowPlayingQueue", "NowPlayingQueueFullItems"} {
		value, present := fields[key]
		if !present {
			t.Errorf("idle collection %s is missing: %s", key, raw)
			continue
		}
		if items, ok := value.([]any); !ok || len(items) != 0 {
			t.Errorf("idle collection %s = %#v, want []", key, value)
		}
	}
	playState, ok := fields["PlayState"].(map[string]any)
	if !ok {
		t.Fatalf("PlayState JSON = %#v, want object", fields["PlayState"])
	}
	if playState["PlaybackOrder"] != "Default" || playState["RepeatMode"] != "RepeatNone" {
		t.Errorf("PlayState defaults = %#v", playState)
	}
	for _, key := range []string{"LiveStreamId", "VolumeLevel", "PositionTicks", "PlayMethod"} {
		if _, present := playState[key]; present {
			t.Errorf("idle PlayState field %s was emitted: %s", key, raw)
		}
	}
}

func TestP17OptionalDTOJSONFields(t *testing.T) {
	t.Parallel()
	ratio := 1.5
	raw, err := json.Marshal(UserDto{PrimaryImageAspectRatio: &ratio, ServerName: "server-name"})
	if err != nil {
		t.Fatal(err)
	}
	var userFields map[string]any
	if err := json.Unmarshal(raw, &userFields); err != nil {
		t.Fatal(err)
	}
	if userFields["PrimaryImageAspectRatio"] != ratio || userFields["ServerName"] != "server-name" {
		t.Errorf("UserDto JSON = %s", raw)
	}

	raw, err = json.Marshal(PlaybackInfoResponse{})
	if err != nil {
		t.Fatal(err)
	}
	var playbackFields map[string]any
	if err := json.Unmarshal(raw, &playbackFields); err != nil {
		t.Fatal(err)
	}
	if _, present := playbackFields["ErrorCode"]; present {
		t.Errorf("successful PlaybackInfoResponse emitted ErrorCode: %s", raw)
	}
	raw, err = json.Marshal(PlaybackInfoResponse{ErrorCode: "NotAllowed"})
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &playbackFields); err != nil {
		t.Fatal(err)
	}
	if playbackFields["ErrorCode"] != "NotAllowed" {
		t.Errorf("PlaybackInfoResponse ErrorCode JSON = %s", raw)
	}

	volume := 80
	raw, err = json.Marshal(PlayerStateInfo{
		LiveStreamId:  "live-stream",
		PlaybackOrder: "Default",
		RepeatMode:    "RepeatNone",
		VolumeLevel:   &volume,
	})
	if err != nil {
		t.Fatal(err)
	}
	var stateFields map[string]any
	if err := json.Unmarshal(raw, &stateFields); err != nil {
		t.Fatal(err)
	}
	if stateFields["LiveStreamId"] != "live-stream" || stateFields["VolumeLevel"] != float64(volume) ||
		stateFields["PlaybackOrder"] != "Default" || stateFields["RepeatMode"] != "RepeatNone" {
		t.Errorf("PlayerStateInfo JSON = %s", raw)
	}
}
