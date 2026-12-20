package store

import (
	"database/sql"
	"errors"
)

// ErrInvalidRatingP17 is returned when a rating value is outside the valid
// 0..10 inclusive range. The parent handler maps this to the official Jellyfin
// 400 text "Error processing request."
var ErrInvalidRatingP17 = errors.New("rating must be between 0 and 10 inclusive")

// p17LikesThreshold is the rating at or above which likes is true.
// Matches the pinned-source rule: likes = rating >= 6.5.
const p17LikesThreshold = 6.5

// UserDataUpdateP17 carries the fields accepted by POST /UserItems/{id}/UserData.
// All fields are pointers: nil means "leave unchanged", non-nil means "apply".
type UserDataUpdateP17 struct {
	PlaybackPositionTicks *int64
	Played                *bool
	IsFavorite            *bool
	PlayCount             *int
	LastPlayedAt          *int64
	Likes                 *bool
	Rating                *float64
}

// UpdateUserDataP17 merges the provided fields onto the user's stored user_data
// row, matching the official Jellyfin 10.10.7 semantics:
//
//   - Likes is applied first: true -> rating 10, false -> rating 1.
//   - Rating is applied second: it wins when both are present.
//   - Rating must be in [0, 10] inclusive; out-of-range values, NaN, and ±Inf
//     return ErrInvalidRatingP17 before any write, preserving prior state.
//     JSON cannot carry NaN/Inf, so that guard is store-level hardening.
//   - Nil Likes/Rating is a no-op (not a clear).
//   - The final stored likes/rating pair is derived from the final rating on
//     EVERY write, not only when a rating field was touched: likes is nil iff
//     the final rating is nil, otherwise likes = (final rating >= 6.5). This
//     normalizes legacy inconsistent rows (e.g. likes=true with rating=NULL
//     written through SetPlaystateRating) on write, matching the dto read path
//     which derives Likes from Rating.
//   - Non-rating fields merge from the raw stored row: the official
//     UserDataManager.UpdateUserData applies only the provided (HasValue) dto
//     fields onto the stored UserItemData, so an unprovided Played keeps the
//     stored raw value. Folder aggregates are computed at READ time by the
//     official server (proven by the Q3 items-width probe: a zero-episode
//     series reads Played=true vacuously), which local mirrors via the
//     hydration rollup in GetUserData/batchUserData. An explicit Played
//     update still wins.
//   - hide_from_resume and all non-rating fields are preserved unless explicitly
//     provided; the upsert deliberately never updates hide_from_resume.
//   - Like the official unconditional SaveUserData call, an empty update still
//     upserts: on a fresh item it inserts a row, on an existing row it rewrites
//     the merged values. This insert-on-empty is deliberate, not an accident.
//
// The read-merge-write runs inside a single transaction so a rating validation
// failure or a write error never leaves non-rating fields partially updated.
func (s *Store) UpdateUserDataP17(userID, itemID string, upd UserDataUpdateP17) (*UserData, error) {
	userID = NormalizeID(userID)
	itemID = NormalizeID(itemID)

	// Validate rating BEFORE any write so an invalid value preserves prior state.
	// The negated conjunction also rejects NaN and ±Inf, which fail every
	// ordered comparison.
	if upd.Rating != nil && !(*upd.Rating >= 0 && *upd.Rating <= 10) {
		return nil, ErrInvalidRatingP17
	}

	// Missing-item behavior matches UpdateUserData: ErrNotFound.
	it, err := s.GetItem(itemID, userID, false)
	if err != nil {
		return nil, err
	}

	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	// Read the current row inside the transaction for an atomic read-merge-write.
	var pos, last int64
	var cnt, playedInt, favInt, hideInt int
	var ratingNull sql.NullFloat64
	err = tx.QueryRow(`
		SELECT position_ticks, played, play_count, is_favorite, hide_from_resume, last_played_at, rating
		FROM user_data WHERE user_id = ? AND item_id = ?`, userID, itemID,
	).Scan(&pos, &playedInt, &cnt, &favInt, &hideInt, &last, &ratingNull)
	if err != nil && err != sql.ErrNoRows {
		return nil, err
	}

	// Start from the current stored rating (nil when no row or NULL).
	var currentRating *float64
	if ratingNull.Valid {
		r := ratingNull.Float64
		currentRating = &r
	}

	// Apply non-rating field updates (hide_from_resume is always preserved).
	if upd.PlaybackPositionTicks != nil {
		pos = *upd.PlaybackPositionTicks
	}
	if upd.Played != nil {
		playedInt = boolInt(*upd.Played)
	}
	if upd.IsFavorite != nil {
		favInt = boolInt(*upd.IsFavorite)
	}
	if upd.PlayCount != nil {
		cnt = *upd.PlayCount
	}
	if upd.LastPlayedAt != nil {
		last = *upd.LastPlayedAt
	}

	// Apply Likes first, then Rating. Rating wins when both are present.
	if upd.Likes != nil {
		if *upd.Likes {
			r := 10.0
			currentRating = &r
		} else {
			r := 1.0
			currentRating = &r
		}
	}
	if upd.Rating != nil {
		currentRating = upd.Rating
	}

	// Derive the final likes/rating pair from currentRating on every write so
	// legacy inconsistent rows are normalized to the documented rule instead of
	// being preserved verbatim.
	var likesVal sql.NullInt64
	var ratingVal sql.NullFloat64
	if currentRating != nil {
		likesVal = sql.NullInt64{Int64: int64(boolInt(*currentRating >= p17LikesThreshold)), Valid: true}
		ratingVal = sql.NullFloat64{Float64: *currentRating, Valid: true}
	}

	_, err = tx.Exec(`
		INSERT INTO user_data(user_id, item_id, position_ticks, played, play_count, is_favorite, hide_from_resume, last_played_at, likes, rating)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(user_id, item_id) DO UPDATE SET
			position_ticks = excluded.position_ticks,
			played = excluded.played,
			play_count = excluded.play_count,
			is_favorite = excluded.is_favorite,
			last_played_at = excluded.last_played_at,
			likes = excluded.likes,
			rating = excluded.rating`,
		userID, itemID, pos, playedInt, cnt, favInt, hideInt, last, likesVal, ratingVal,
	)
	if err != nil {
		return nil, err
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}

	return s.GetUserData(userID, it)
}
