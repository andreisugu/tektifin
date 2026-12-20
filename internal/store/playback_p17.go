package store

import (
	"errors"
)

// P1-7 official playback start/progress/stop store slice.
//
// This file ports the user-data mutation half of Jellyfin v10.10.7's playback
// lifecycle (SessionManager.OnPlaybackStart / OnPlaybackProgress /
// OnPlaybackStopped plus UserDataManager.UpdatePlayState) onto the store's
// user_data table. HTTP handlers, active-session tracking, watch history,
// scrobbling and WebSocket events are owned by the parent slice; this file only
// persists and hydrates per-user play state.
//
// Scope: Movie and Episode items, the resumable kinds of the current playback
// pipeline. Jellyfin marks Movie/Episode as supporting both played status and
// position-ticks resume, so the source's SupportsPlayedStatus and
// SupportsPositionTicksResume branches are no-ops here. Other kinds are
// rejected with ErrPlaybackP17UnsupportedKind instead of inventing mappings;
// the parent can fall back to its existing handlers for them.

const (
	// Resume thresholds mirror the ServerConfiguration defaults in Jellyfin
	// v10.10.7: MinResumePct=5, MaxResumePct=90, MinResumeDurationSeconds=300.
	p17MinResumePct           = 5.0
	p17MaxResumePct           = 90.0
	p17MinResumeDurationTicks = 300 * 10_000_000 // 300 seconds in ticks
)

var (
	// ErrPlaybackP17NegativePosition is returned by StopPlaybackP17 when the
	// reported position is negative, before any user-data mutation. It mirrors
	// the ArgumentOutOfRangeException thrown at the top of
	// SessionManager.OnPlaybackStopped in Jellyfin v10.10.7.
	ErrPlaybackP17NegativePosition = errors.New("playback p17: negative position ticks")

	// ErrPlaybackP17UnsupportedKind is returned for item kinds outside the
	// Movie/Episode scope of this slice.
	ErrPlaybackP17UnsupportedKind = errors.New("playback p17: unsupported item kind")
)

// StartPlaybackP17 records playback start for a Movie/Episode item: PlayCount
// is incremented atomically, LastPlayedAt is set to atUnix (or the current
// Unix time when atUnix <= 0), and Played is reset to false because
// Movie/Episode support position-ticks resume.
//
// Port of SessionManager.OnPlaybackStart (Jellyfin v10.10.7): data.PlayCount++,
// data.LastPlayedDate = UtcNow, and Played=false for resumable items. The
// stored resume position, favorite, rating, likes and hide_from_resume fields
// are deliberately left untouched, matching the source. Returns the hydrated
// UserData; a missing item yields ErrNotFound.
func (s *Store) StartPlaybackP17(userID, itemID string, atUnix int64) (*UserData, error) {
	userID = NormalizeID(userID)
	itemID = NormalizeID(itemID)
	it, err := s.playbackItemP17(itemID)
	if err != nil {
		return nil, err
	}
	if atUnix <= 0 {
		atUnix = nowUnix()
	}
	// One atomic upsert: the increment reads the stored count inside the same
	// statement, so concurrent starts cannot lose a play, and every unrelated
	// column keeps its stored value.
	_, err = s.db.Exec(`
		INSERT INTO user_data(user_id, item_id, play_count, last_played_at, played)
		VALUES(?, ?, 1, ?, 0)
		ON CONFLICT(user_id, item_id) DO UPDATE SET
			play_count = user_data.play_count + 1,
			last_played_at = excluded.last_played_at,
			played = 0`,
		userID, itemID, atUnix,
	)
	if err != nil {
		return nil, err
	}
	return s.GetUserData(userID, it)
}

// ProgressPlaybackP17 records playback progress for a Movie/Episode item.
//
// Port of SessionManager.OnPlaybackProgress (Jellyfin v10.10.7): UpdatePlayState
// runs only when a position is reported, and PlayCount/LastPlayedAt are never
// changed on this path. A nil position therefore performs no user-data
// mutation and simply returns the current hydrated state. Like the pinned
// source, a negative reported position is not rejected here (only
// OnPlaybackStopped validates that); UpdatePlayState stores it as-is when the
// runtime is known.
func (s *Store) ProgressPlaybackP17(userID, itemID string, positionTicks *int64) (*UserData, error) {
	userID = NormalizeID(userID)
	itemID = NormalizeID(itemID)
	it, err := s.playbackItemP17(itemID)
	if err != nil {
		return nil, err
	}
	if positionTicks == nil {
		return s.GetUserData(userID, it)
	}
	if err := s.applyPlayStateP17(it, userID, itemID, *positionTicks); err != nil {
		return nil, err
	}
	return s.GetUserData(userID, it)
}

// StopPlaybackP17 records playback stop for a Movie/Episode item.
//
// Port of SessionManager.OnPlaybackStopped (Jellyfin v10.10.7):
//   - a negative reported position fails with ErrPlaybackP17NegativePosition
//     before any mutation (the source throws ArgumentOutOfRangeException);
//   - Failed=true returns without touching user data;
//   - a present position applies UpdatePlayState with no further PlayCount
//     increment;
//   - an absent position assumes completion: PlayCount is incremented,
//     Played=true (Movie/Episode support played status) and the position is
//     cleared. LastPlayedAt is not touched on this path; it was set at start.
func (s *Store) StopPlaybackP17(userID, itemID string, positionTicks *int64, failed bool) (*UserData, error) {
	userID = NormalizeID(userID)
	itemID = NormalizeID(itemID)
	if positionTicks != nil && *positionTicks < 0 {
		return nil, ErrPlaybackP17NegativePosition
	}
	it, err := s.playbackItemP17(itemID)
	if err != nil {
		return nil, err
	}
	if failed {
		return s.GetUserData(userID, it)
	}
	if positionTicks != nil {
		if err := s.applyPlayStateP17(it, userID, itemID, *positionTicks); err != nil {
			return nil, err
		}
		return s.GetUserData(userID, it)
	}
	_, err = s.db.Exec(`
		INSERT INTO user_data(user_id, item_id, play_count, played, position_ticks)
		VALUES(?, ?, 1, 1, 0)
		ON CONFLICT(user_id, item_id) DO UPDATE SET
			play_count = user_data.play_count + 1,
			played = 1,
			position_ticks = 0`,
		userID, itemID,
	)
	if err != nil {
		return nil, err
	}
	return s.GetUserData(userID, it)
}

// playbackItemP17 loads an item by primary key and enforces this slice's
// Movie/Episode scope. A missing item yields ErrNotFound, matching GetItem.
func (s *Store) playbackItemP17(itemID string) (*Item, error) {
	it, err := s.GetItem(itemID, "", false)
	if err != nil {
		return nil, err
	}
	if it.Kind != "Movie" && it.Kind != "Episode" {
		return nil, ErrPlaybackP17UnsupportedKind
	}
	return it, nil
}

// applyPlayStateP17 runs the UpdatePlayState decision for a reported position
// and persists the result with a single atomic upsert. Columns the decision
// does not mention (play_count, last_played_at, is_favorite, hide_from_resume,
// rating, likes) keep their stored values; played is only ever set to true,
// never cleared, matching UpdatePlayState. The decision depends only on the
// item runtime and the reported position, never on the stored row, so a single
// statement is sufficient and race-free.
func (s *Store) applyPlayStateP17(it *Item, userID, itemID string, reportedPositionTicks int64) error {
	positionTicks, played := updatePlayStateP17(it.RuntimeTicks, reportedPositionTicks)
	_, err := s.db.Exec(`
		INSERT INTO user_data(user_id, item_id, position_ticks, played)
		VALUES(?, ?, ?, ?)
		ON CONFLICT(user_id, item_id) DO UPDATE SET
			position_ticks = excluded.position_ticks,
			played = CASE WHEN excluded.played = 1 THEN 1 ELSE user_data.played END`,
		userID, itemID, positionTicks, boolInt(played),
	)
	return err
}

// updatePlayStateP17 is the pure decision core of UserDataManager.UpdatePlayState
// (Jellyfin v10.10.7, Emby.Server.Implementations/Library/UserDataManager.cs),
// restricted to Movie/Episode items. It returns the resulting position ticks
// and whether the item must be marked played; played=false means "leave the
// stored played flag unchanged", because the source only ever sets Played=true
// on this path.
//
// Callers only invoke it with a reported (non-nil) position, matching the
// PositionTicks.HasValue guards in OnPlaybackProgress/OnPlaybackStopped, so the
// source's `reportedPositionTicks ?? runtimeTicks` default is unreachable here
// and is not reproduced.
func updatePlayStateP17(runtimeTicks, reportedPositionTicks int64) (positionTicks int64, played bool) {
	positionTicks = reportedPositionTicks
	hasRuntime := runtimeTicks > 0
	switch {
	case positionTicks > 0 && hasRuntime:
		pctIn := float64(positionTicks) / float64(runtimeTicks) * 100
		switch {
		case pctIn < p17MinResumePct:
			// Ignore progress during the beginning.
			positionTicks = 0
		case pctIn > p17MaxResumePct || positionTicks >= runtimeTicks:
			// Mark as completed close to the end.
			positionTicks = 0
			played = true
		default:
			// Enforce MinResumeDuration.
			if runtimeTicks < p17MinResumeDurationTicks {
				positionTicks = 0
				played = true
			}
		}
	case !hasRuntime:
		// If we don't know the runtime we'll just have to assume it was fully played.
		positionTicks = 0
		played = true
	}
	return positionTicks, played
}
