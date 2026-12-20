package store

import (
	"database/sql"
)

// EnsurePlaystateRatingSchema adds nullable rating and likes columns to the
// user_data table. Idempotent: safe to call on every startup; existing rows
// keep NULL for both columns until a rating is set.
func (s *Store) EnsurePlaystateRatingSchema() error {
	if _, err := s.addColumnIfMissing("user_data", "rating", "REAL"); err != nil {
		return err
	}
	_, err := s.addColumnIfMissing("user_data", "likes", "INTEGER")
	return err
}

// SetPlaystateRating persists per-user rating and/or likes for an item.
// Non-nil likes/rating update only those fields; nil leaves the column unchanged.
// likes=true -> 1, likes=false -> 0, likes=nil -> unchanged.
func (s *Store) SetPlaystateRating(userID, itemID string, likes *bool, rating *float64) error {
	userID = NormalizeID(userID)
	itemID = NormalizeID(itemID)

	// Ensure the user_data row exists before updating rating columns.
	if _, err := s.GetItem(itemID, userID, false); err != nil {
		return err
	}
	if _, err := s.db.Exec(`
		INSERT INTO user_data(user_id, item_id) VALUES(?, ?)
		ON CONFLICT(user_id, item_id) DO NOTHING`, userID, itemID); err != nil {
		return err
	}

	switch {
	case likes != nil && rating != nil:
		_, err := s.db.Exec(`
			UPDATE user_data SET likes = ?, rating = ?
			WHERE user_id = ? AND item_id = ?`,
			boolInt(*likes), *rating, userID, itemID)
		return err
	case likes != nil:
		_, err := s.db.Exec(`
			UPDATE user_data SET likes = ?
			WHERE user_id = ? AND item_id = ?`,
			boolInt(*likes), userID, itemID)
		return err
	case rating != nil:
		_, err := s.db.Exec(`
			UPDATE user_data SET rating = ?
			WHERE user_id = ? AND item_id = ?`,
			*rating, userID, itemID)
		return err
	default:
		return nil
	}
}

// ClearPlaystateRating removes both rating and likes for a user/item,
// leaving all other user_data fields (position, played, favorite, etc.) untouched.
func (s *Store) ClearPlaystateRating(userID, itemID string) error {
	userID = NormalizeID(userID)
	itemID = NormalizeID(itemID)
	_, err := s.db.Exec(`
		UPDATE user_data SET rating = NULL, likes = NULL
		WHERE user_id = ? AND item_id = ?`, userID, itemID)
	return err
}

// GetPlaystateRating returns the current likes and rating for a user/item.
// Both are nil when no rating has been set.
func (s *Store) GetPlaystateRating(userID, itemID string) (likes *bool, rating *float64, err error) {
	userID = NormalizeID(userID)
	itemID = NormalizeID(itemID)
	var likesInt sql.NullInt64
	var ratingVal sql.NullFloat64
	err = s.reader().QueryRow(`
		SELECT likes, rating FROM user_data WHERE user_id = ? AND item_id = ?`,
		userID, itemID,
	).Scan(&likesInt, &ratingVal)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, nil, nil
		}
		return nil, nil, err
	}
	if likesInt.Valid {
		b := likesInt.Int64 != 0
		likes = &b
	}
	if ratingVal.Valid {
		rating = &ratingVal.Float64
	}
	return likes, rating, nil
}
