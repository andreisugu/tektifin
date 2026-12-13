package metadata

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
)

// ScrobbleAniList bumps an authenticated user's AniList episode progress forward (never downgrading).
// Invoked non-blockingly only when an anime episode completes (>=90% or manually marked played).
func (f *Fetcher) ScrobbleAniList(ctx context.Context, oauthToken string, anilistID string, episodeNum int) error {
	oauthToken = strings.TrimSpace(oauthToken)
	mediaID, err := strconv.Atoi(strings.TrimSpace(anilistID))
	if oauthToken == "" || err != nil || mediaID <= 0 || episodeNum <= 0 {
		return nil
	}

	// First check current progress so we never regress a rewatch or out-of-order episode.
	const checkQ = `query ($id: Int) { Media(id: $id) { mediaListEntry { progress status } } }`
	checkBody, _ := json.Marshal(map[string]any{"query": checkQ, "variables": map[string]int{"id": mediaID}})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, f.anilistURL, bytes.NewReader(checkBody))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+oauthToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := f.httpClient.Do(req)
	if err != nil {
		return err
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		var cur struct {
			Data struct {
				Media struct {
					MediaListEntry *struct {
						Progress int    `json:"progress"`
						Status   string `json:"status"`
					} `json:"mediaListEntry"`
				} `json:"Media"`
			} `json:"data"`
		}
		if json.Unmarshal(raw, &cur) == nil && cur.Data.Media.MediaListEntry != nil {
			if cur.Data.Media.MediaListEntry.Progress >= episodeNum {
				return nil // Already at or ahead of this episode
			}
		}
	}

	const mut = `mutation ($mediaId: Int, $progress: Int) {
		SaveMediaListEntry(mediaId: $mediaId, progress: $progress, status: CURRENT) { id progress status }
	}`
	mutBody, _ := json.Marshal(map[string]any{
		"query":     mut,
		"variables": map[string]int{"mediaId": mediaID, "progress": episodeNum},
	})
	mreq, err := http.NewRequestWithContext(ctx, http.MethodPost, f.anilistURL, bytes.NewReader(mutBody))
	if err != nil {
		return err
	}
	mreq.Header.Set("Authorization", "Bearer "+oauthToken)
	mreq.Header.Set("Content-Type", "application/json")
	mresp, err := f.httpClient.Do(mreq)
	if err != nil {
		return err
	}
	defer mresp.Body.Close()
	if mresp.StatusCode != http.StatusOK {
		return fmt.Errorf("anilist scrobble status %d", mresp.StatusCode)
	}
	return nil
}
