package jellyfin

import (
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/andreisugu/tektifin/internal/store"
)

type p17PlayStateWire struct {
	PositionTicks       *int64 `json:"PositionTicks"`
	CanSeek             bool   `json:"CanSeek"`
	IsPaused            bool   `json:"IsPaused"`
	IsMuted             bool   `json:"IsMuted"`
	VolumeLevel         *int   `json:"VolumeLevel"`
	MediaSourceId       string `json:"MediaSourceId"`
	PlayMethod          string `json:"PlayMethod"`
	PlaybackOrder       string `json:"PlaybackOrder"`
	RepeatMode          string `json:"RepeatMode"`
	AudioStreamIndex    *int   `json:"AudioStreamIndex"`
	SubtitleStreamIndex *int   `json:"SubtitleStreamIndex"`
	LiveStreamId        string `json:"LiveStreamId"`
}

type p17SessionWire struct {
	Id                       string            `json:"Id"`
	NowPlayingItem           *BaseItemDto      `json:"NowPlayingItem"`
	NowPlayingQueue          []QueueItem       `json:"NowPlayingQueue"`
	NowPlayingQueueFullItems []BaseItemDto     `json:"NowPlayingQueueFullItems"`
	PlayState                *p17PlayStateWire `json:"PlayState"`
	LastPausedDate           *string           `json:"LastPausedDate"`
	PlaylistItemId           string            `json:"PlaylistItemId"`
}

func p17Ticks(v int64) *int64 { return &v }

func p17TicksValue(v *int64) int64 {
	if v == nil {
		return 0
	}
	return *v
}

func p17SetRuntime(t *testing.T, e *batch1Env, itemID string, runtimeTicks int64) {
	t.Helper()
	it, err := e.st.GetItem(itemID, "", false)
	if err != nil {
		t.Fatalf("get item %s: %v", itemID, err)
	}
	it.RuntimeTicks = runtimeTicks
	if err := e.st.UpsertItem(it); err != nil {
		t.Fatalf("set runtime %s: %v", itemID, err)
	}
}

func p17UserData(t *testing.T, e *batch1Env, userID, itemID string) *store.UserData {
	t.Helper()
	it, err := e.st.GetItem(itemID, userID, false)
	if err != nil {
		t.Fatalf("get user data item %s: %v", itemID, err)
	}
	return it.UserData
}

func p17SessionForToken(t *testing.T, e *batch1Env, token string) p17SessionWire {
	t.Helper()
	var sessions []p17SessionWire
	e.getJSON("/Sessions", token, &sessions)
	for _, session := range sessions {
		if session.Id == token[:32] {
			return session
		}
	}
	t.Fatalf("session %.32s not found in %+v", token, sessions)
	return p17SessionWire{}
}

func p17PostPlayback(e *batch1Env, path, token, body string) int {
	rec := e.do(http.MethodPost, path, token, []byte(body))
	return rec.Code
}

func TestP17PlaybackLifecycleUserData(t *testing.T) {
	t.Parallel()
	e := newBatch1Env(t)
	p17SetRuntime(t, e, e.movieID, 310*10_000_000)
	initialPosition := int64(123)
	initialPlayed := true
	if _, err := e.st.UpdateUserData(e.admin.ID, e.movieID, &initialPosition, &initialPlayed, nil, nil, nil); err != nil {
		t.Fatalf("seed user data: %v", err)
	}

	start := `{"ItemId":"` + e.movieID + `","MediaSourceId":"` + e.movieID + `","PositionTicks":0,"CanSeek":true,"PlayMethod":"DirectPlay"}`
	if code := p17PostPlayback(e, "/Sessions/Playing", e.adminTok, start); code != http.StatusNoContent {
		t.Fatalf("start = %d, want 204", code)
	}
	ud := p17UserData(t, e, e.admin.ID, e.movieID)
	if ud == nil || ud.PlayCount != 1 || ud.Played || ud.PositionTicks != initialPosition || ud.LastPlayedAt <= 0 {
		t.Fatalf("start user data = %+v, want count 1, unplayed, preserved position and last-played set", ud)
	}
	lastPlayed := ud.LastPlayedAt

	progress := `{"ItemId":"` + e.movieID + `","MediaSourceId":"` + e.movieID + `","PositionTicks":200000000,"CanSeek":true}`
	if code := p17PostPlayback(e, "/Sessions/Playing/Progress", e.adminTok, progress); code != http.StatusNoContent {
		t.Fatalf("progress = %d, want 204", code)
	}
	ud = p17UserData(t, e, e.admin.ID, e.movieID)
	if ud.PlayCount != 1 || ud.Played || ud.PositionTicks != 200000000 || ud.LastPlayedAt != lastPlayed {
		t.Fatalf("progress user data = %+v, want eligible partial without count/timestamp changes", ud)
	}

	stop := `{"ItemId":"` + e.movieID + `","MediaSourceId":"` + e.movieID + `","PositionTicks":200000000}`
	for attempt := 0; attempt < 2; attempt++ {
		if code := p17PostPlayback(e, "/Sessions/Playing/Stopped", e.adminTok, stop); code != http.StatusNoContent {
			t.Fatalf("stop %d = %d, want 204", attempt, code)
		}
	}
	ud = p17UserData(t, e, e.admin.ID, e.movieID)
	if ud.PlayCount != 1 || ud.Played || ud.PositionTicks != 200000000 || ud.LastPlayedAt != lastPlayed {
		t.Fatalf("stop user data = %+v, want one partial play after duplicate stop", ud)
	}
	history, err := e.st.ListWatchHistory(10)
	if err != nil {
		t.Fatalf("watch history: %v", err)
	}
	if len(history) != 1 || history[0].WatchedSeconds != 20 {
		t.Fatalf("watch history = %+v, want one 20-second entry", history)
	}
}

func TestP17PlaybackStopVariants(t *testing.T) {
	t.Parallel()
	t.Run("nil position completes", func(t *testing.T) {
		e := newBatch1Env(t)
		p17SetRuntime(t, e, e.movieID, 310*10_000_000)
		body := `{"ItemId":"` + e.movieID + `"}`
		if code := p17PostPlayback(e, "/Sessions/Playing", e.adminTok, body); code != http.StatusNoContent {
			t.Fatalf("start = %d", code)
		}
		if code := p17PostPlayback(e, "/Sessions/Playing/Stopped", e.adminTok, body); code != http.StatusNoContent {
			t.Fatalf("stop = %d", code)
		}
		ud := p17UserData(t, e, e.admin.ID, e.movieID)
		if ud == nil || ud.PlayCount != 2 || !ud.Played || ud.PositionTicks != 0 {
			t.Fatalf("nil-position stop = %+v, want count 2 and played", ud)
		}
	})

	t.Run("failed preserves user data and history", func(t *testing.T) {
		e := newBatch1Env(t)
		p17SetRuntime(t, e, e.movieID, 310*10_000_000)
		start := `{"ItemId":"` + e.movieID + `","PositionTicks":0}`
		progress := `{"ItemId":"` + e.movieID + `","PositionTicks":200000000}`
		if code := p17PostPlayback(e, "/Sessions/Playing", e.adminTok, start); code != http.StatusNoContent {
			t.Fatalf("start = %d", code)
		}
		if code := p17PostPlayback(e, "/Sessions/Playing/Progress", e.adminTok, progress); code != http.StatusNoContent {
			t.Fatalf("progress = %d", code)
		}
		before := p17UserData(t, e, e.admin.ID, e.movieID)
		stop := `{"ItemId":"` + e.movieID + `","PositionTicks":200000000,"Failed":true}`
		if code := p17PostPlayback(e, "/Sessions/Playing/Stopped", e.adminTok, stop); code != http.StatusNoContent {
			t.Fatalf("failed stop = %d", code)
		}
		after := p17UserData(t, e, e.admin.ID, e.movieID)
		if !reflect.DeepEqual(after, before) {
			t.Fatalf("failed stop mutated user data: before=%+v after=%+v", before, after)
		}
		history, err := e.st.ListWatchHistory(10)
		if err != nil || len(history) != 0 {
			t.Fatalf("failed stop history = %+v err=%v, want empty", history, err)
		}
		if session := p17SessionForToken(t, e, e.adminTok); session.NowPlayingItem != nil {
			t.Fatalf("failed stop retained NowPlayingItem: %+v", session.NowPlayingItem)
		}
	})

	t.Run("failed unsupported kind preserves user data", func(t *testing.T) {
		e := newBatch1Env(t)
		position := int64(123)
		playCount := 4
		if _, err := e.st.UpdateUserData(e.admin.ID, e.serID, &position, nil, nil, &playCount, nil); err != nil {
			t.Fatalf("seed series user data: %v", err)
		}
		before := p17UserData(t, e, e.admin.ID, e.serID)
		stop := `{"ItemId":"` + e.serID + `","PositionTicks":200000000,"Failed":true,"AudioStreamIndex":1}`
		if code := p17PostPlayback(e, "/Sessions/Playing/Stopped", e.adminTok, stop); code != http.StatusNoContent {
			t.Fatalf("failed series stop = %d", code)
		}
		if after := p17UserData(t, e, e.admin.ID, e.serID); !reflect.DeepEqual(after, before) {
			t.Fatalf("failed series stop mutated user data: before=%+v after=%+v", before, after)
		}
	})

	t.Run("negative position is rejected before mutation", func(t *testing.T) {
		e := newBatch1Env(t)
		p17SetRuntime(t, e, e.movieID, 310*10_000_000)
		if code := p17PostPlayback(e, "/Sessions/Playing", e.adminTok, `{"ItemId":"`+e.movieID+`","PositionTicks":0}`); code != http.StatusNoContent {
			t.Fatalf("start = %d", code)
		}
		if code := p17PostPlayback(e, "/Sessions/Playing/Progress", e.adminTok, `{"ItemId":"`+e.movieID+`","PositionTicks":200000000}`); code != http.StatusNoContent {
			t.Fatalf("progress = %d", code)
		}
		before := p17UserData(t, e, e.admin.ID, e.movieID)
		rec := e.do(http.MethodPost, "/Sessions/Playing/Stopped", e.adminTok, []byte(`{"ItemId":"`+e.movieID+`","PositionTicks":-1}`))
		assertProductionError(t, rec, http.StatusBadRequest)
		after := p17UserData(t, e, e.admin.ID, e.movieID)
		if !reflect.DeepEqual(after, before) {
			t.Fatalf("negative stop mutated user data: before=%+v after=%+v", before, after)
		}
		if session := p17SessionForToken(t, e, e.adminTok); session.NowPlayingItem == nil {
			t.Fatalf("negative stop cleared the active session")
		}
	})
}

func TestP17PlaybackBodyValidationAndEmptyObject(t *testing.T) {
	t.Parallel()
	e := newBatch1Env(t)
	p17SetRuntime(t, e, e.movieID, 310*10_000_000)
	start := `{"ItemId":"` + e.movieID + `","MediaSourceId":"` + e.movieID + `","PositionTicks":0,"CanSeek":true,"PlayMethod":"DirectPlay"}`
	if code := p17PostPlayback(e, "/Sessions/Playing", e.adminTok, start); code != http.StatusNoContent {
		t.Fatalf("start = %d", code)
	}
	beforeSession := p17SessionForToken(t, e, e.adminTok)
	beforeData := p17UserData(t, e, e.admin.ID, e.movieID)
	for _, body := range []string{"", `{"ItemId":`, `null`, `{}garbage`, `{"PositionTicks":"abc"}`} {
		rec := e.do(http.MethodPost, "/Sessions/Playing/Progress", e.adminTok, []byte(body))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("progress %q = %d body=%s, want 400", body, rec.Code, rec.Body.String())
		}
		if after := p17SessionForToken(t, e, e.adminTok); !reflect.DeepEqual(after, beforeSession) {
			t.Fatalf("progress %q changed session: before=%+v after=%+v", body, beforeSession, after)
		}
		if after := p17UserData(t, e, e.admin.ID, e.movieID); !reflect.DeepEqual(after, beforeData) {
			t.Fatalf("progress %q changed user data: before=%+v after=%+v", body, beforeData, after)
		}
	}

	if code := p17PostPlayback(e, "/Sessions/Playing/Progress", e.adminTok, `{}`); code != http.StatusNoContent {
		t.Fatalf("empty object = %d, want 204", code)
	}
	idle := p17SessionForToken(t, e, e.adminTok)
	if idle.NowPlayingItem != nil || idle.PlayState == nil {
		t.Fatalf("empty-object session = %+v, want idle PlayState", idle)
	}
	if idle.PlayState.PositionTicks != nil || idle.PlayState.MediaSourceId != strings.Repeat("0", 32) ||
		idle.PlayState.PlayMethod != "DirectPlay" || idle.PlayState.RepeatMode != "RepeatNone" || idle.PlayState.PlaybackOrder != "Default" {
		t.Fatalf("empty-object PlayState = %+v", idle.PlayState)
	}
	if after := p17UserData(t, e, e.admin.ID, e.movieID); !reflect.DeepEqual(after, beforeData) {
		t.Fatalf("empty object changed user data: before=%+v after=%+v", beforeData, after)
	}

	badQueue := `{"ItemId":"` + e.movieID + `","NowPlayingQueue":["` + e.movieID + `"]}`
	rec := e.do(http.MethodPost, "/Sessions/Playing", e.adminTok, []byte(badQueue))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bare-string queue = %d body=%s, want 400", rec.Code, rec.Body.String())
	}
}

func TestP17PlaybackQueueAndPlayStateProjection(t *testing.T) {
	t.Parallel()
	e := newBatch1Env(t)
	p17SetRuntime(t, e, e.movieID, 310*10_000_000)
	movie, err := e.st.GetItem(e.movieID, "", false)
	if err != nil {
		t.Fatalf("get movie: %v", err)
	}
	movie.SortName = "dune"
	if err := e.st.UpsertItem(movie); err != nil {
		t.Fatalf("set movie sort name: %v", err)
	}
	episode, err := e.st.GetItem(e.epID, "", false)
	if err != nil {
		t.Fatalf("get episode: %v", err)
	}
	episode.SortName = "001 - pilot"
	if err := e.st.UpsertItem(episode); err != nil {
		t.Fatalf("set episode sort name: %v", err)
	}

	queue := `[{"Id":"` + e.movieID + `"},{"Id":"` + e.epID + `"}]`
	start := `{"ItemId":"` + e.movieID + `","MediaSourceId":"` + e.movieID + `","PositionTicks":0,"CanSeek":true,"IsPaused":false,"IsMuted":false,"PlayMethod":"DirectPlay","PlaybackOrder":"Default","RepeatMode":"RepeatNone","PlaylistItemId":"playlist-row","NowPlayingQueue":` + queue + `}`
	if code := p17PostPlayback(e, "/Sessions/Playing", e.adminTok, start); code != http.StatusNoContent {
		t.Fatalf("queue start = %d", code)
	}
	assertQueue := func(session p17SessionWire) {
		t.Helper()
		if len(session.NowPlayingQueue) != 2 || session.NowPlayingQueue[0].Id != e.movieID || session.NowPlayingQueue[1].Id != e.epID {
			t.Fatalf("NowPlayingQueue = %+v", session.NowPlayingQueue)
		}
		if len(session.NowPlayingQueueFullItems) != 2 || session.NowPlayingQueueFullItems[0].Id != e.epID || session.NowPlayingQueueFullItems[1].Id != e.movieID {
			t.Fatalf("FullItems = %+v, want SortName order episode then movie", session.NowPlayingQueueFullItems)
		}
	}
	started := p17SessionForToken(t, e, e.adminTok)
	if started.NowPlayingItem == nil || started.NowPlayingItem.Id != e.movieID || started.PlayState == nil {
		t.Fatalf("started session = %+v", started)
	}
	if started.PlayState.PositionTicks == nil || *started.PlayState.PositionTicks != 0 || started.PlaylistItemId != "playlist-row" {
		t.Fatalf("started PlayState/playlist = %+v %q", started.PlayState, started.PlaylistItemId)
	}
	assertQueue(started)

	progress := `{"ItemId":"` + e.movieID + `","MediaSourceId":"` + e.movieID + `","PositionTicks":200000000,"CanSeek":false,"IsPaused":true,"IsMuted":true,"VolumeLevel":40,"AudioStreamIndex":2,"SubtitleStreamIndex":3,"PlayMethod":"DirectPlay","PlaybackOrder":"Shuffle","RepeatMode":"RepeatAll","NowPlayingQueue":` + queue + `}`
	if code := p17PostPlayback(e, "/Sessions/Playing/Progress", e.adminTok, progress); code != http.StatusNoContent {
		t.Fatalf("full progress = %d", code)
	}
	full := p17SessionForToken(t, e, e.adminTok)
	if full.PlayState.PositionTicks == nil || *full.PlayState.PositionTicks != 200000000 || full.PlayState.CanSeek || !full.PlayState.IsPaused || !full.PlayState.IsMuted ||
		full.PlayState.VolumeLevel == nil || *full.PlayState.VolumeLevel != 40 || full.PlayState.AudioStreamIndex == nil || *full.PlayState.AudioStreamIndex != 2 ||
		full.PlayState.SubtitleStreamIndex == nil || *full.PlayState.SubtitleStreamIndex != 3 || full.PlayState.PlaybackOrder != "Shuffle" || full.PlayState.RepeatMode != "RepeatAll" {
		t.Fatalf("full PlayState = %+v", full.PlayState)
	}
	if full.LastPausedDate == nil {
		t.Fatalf("pause did not set LastPausedDate")
	}
	assertQueue(full)

	omitted := `{"ItemId":"` + e.movieID + `","MediaSourceId":"` + e.movieID + `","PositionTicks":300000000,"CanSeek":true,"IsPaused":false,"IsMuted":false,"PlayMethod":"DirectPlay","PlaybackOrder":"Default","RepeatMode":"RepeatNone","NowPlayingQueue":[]}`
	if code := p17PostPlayback(e, "/Sessions/Playing/Progress", e.adminTok, omitted); code != http.StatusNoContent {
		t.Fatalf("omitted-field progress = %d", code)
	}
	projected := p17SessionForToken(t, e, e.adminTok)
	if projected.PlayState.VolumeLevel != nil || projected.PlayState.AudioStreamIndex != nil || projected.PlayState.SubtitleStreamIndex != nil ||
		projected.PlayState.PlaybackOrder != "Default" || projected.PlayState.RepeatMode != "RepeatNone" || projected.LastPausedDate != nil {
		t.Fatalf("omitted-field PlayState = %+v LastPaused=%v", projected.PlayState, projected.LastPausedDate)
	}
	assertQueue(projected)

	stop := `{"ItemId":"` + e.movieID + `","PositionTicks":400000000,"Failed":false,"NowPlayingQueue":[]}`
	if code := p17PostPlayback(e, "/Sessions/Playing/Stopped", e.adminTok, stop); code != http.StatusNoContent {
		t.Fatalf("queue stop = %d", code)
	}
	stopped := p17SessionForToken(t, e, e.adminTok)
	if stopped.NowPlayingItem != nil || len(stopped.NowPlayingQueue) != 0 || stopped.PlayState == nil {
		t.Fatalf("stopped session = %+v", stopped)
	}
	if stopped.PlayState.PositionTicks != nil || stopped.PlayState.MediaSourceId != "" || stopped.PlayState.PlayMethod != "" || stopped.PlayState.CanSeek ||
		stopped.PlayState.RepeatMode != "RepeatNone" || stopped.PlayState.PlaybackOrder != "Default" || stopped.LastPausedDate != nil {
		t.Fatalf("stopped PlayState = %+v LastPaused=%v", stopped.PlayState, stopped.LastPausedDate)
	}
	if len(stopped.NowPlayingQueueFullItems) != 2 || stopped.NowPlayingQueueFullItems[0].Id != e.epID || stopped.NowPlayingQueueFullItems[1].Id != e.movieID {
		t.Fatalf("stop cleared or reordered FullItems: %+v", stopped.NowPlayingQueueFullItems)
	}
}

func TestP17PlaybackUsesAuthenticatedSession(t *testing.T) {
	t.Parallel()
	e := newBatch1Env(t)
	body := `{"ItemId":"` + e.movieID + `","SessionId":"` + e.adminTok + `","PositionTicks":0,"CanSeek":true}`
	if code := p17PostPlayback(e, "/Sessions/Playing", e.viewerTok, body); code != http.StatusNoContent {
		t.Fatalf("foreign SessionId start = %d", code)
	}
	if session := p17SessionForToken(t, e, e.viewerTok); session.NowPlayingItem == nil || session.NowPlayingItem.Id != e.movieID {
		t.Fatalf("caller session did not acquire item: %+v", session)
	}
	if session := p17SessionForToken(t, e, e.adminTok); session.NowPlayingItem != nil {
		t.Fatalf("foreign session was controlled: %+v", session.NowPlayingItem)
	}
}
