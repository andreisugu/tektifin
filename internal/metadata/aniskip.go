package metadata

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"

	"github.com/andreisugu/tektifin/internal/store"
)

// FetchAniSkip queries the keyless AniSkip API for anime Intro (op), Outro (ed), and Recap timestamps.
// Called lazily on-demand only when an episode lacks MKV chapter skip segments, then cached in SQLite.
func (f *Fetcher) FetchAniSkip(ctx context.Context, malID string, episodeNum int, runtimeTicks int64) ([]store.MediaSegment, error) {
	if malID == "" || episodeNum <= 0 {
		return nil, nil
	}
	epLen := ""
	if runtimeTicks > 0 {
		epLen = fmt.Sprintf("&episodeLength=%.2f", float64(runtimeTicks)/10_000_000.0)
	}
	base := f.aniskipBase
	if base == "" {
		base = "https://api.aniskip.com"
	}
	u := fmt.Sprintf("%s/v2/skip-times/%s/%d?types[]=op&types[]=ed&types[]=recap%s", base, malID, episodeNum, epLen)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Tektifin/1.1")
	resp, err := f.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, nil
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("aniskip status %d", resp.StatusCode)
	}

	var out struct {
		Found   bool `json:"found"`
		Results []struct {
			Interval struct {
				StartTime float64 `json:"startTime"`
				EndTime   float64 `json:"endTime"`
			} `json:"interval"`
			SkipType string `json:"skipType"`
		} `json:"results"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64*1024)).Decode(&out); err != nil {
		return nil, err
	}
	if !out.Found {
		return nil, nil
	}

	var segs []store.MediaSegment
	for _, r := range out.Results {
		st := int64(r.Interval.StartTime * 10_000_000)
		en := int64(r.Interval.EndTime * 10_000_000)
		if en <= st {
			continue
		}
		kind := ""
		switch r.SkipType {
		case "op", "mixed-op":
			kind = "Intro"
		case "ed", "mixed-ed":
			kind = "Outro"
		case "recap":
			kind = "Recap"
		default:
			continue
		}
		segs = append(segs, store.MediaSegment{
			Type:       kind,
			StartTicks: st,
			EndTicks:   en,
			Source:     "aniskip",
		})
	}
	return segs, nil
}

// ParseMALID extracts an integer MyAnimeList ID from ProviderIDs if present.
func ParseMALID(pids map[string]string) string {
	if pids == nil {
		return ""
	}
	v := pids["MyAnimeList"]
	if v == "" {
		return ""
	}
	if _, err := strconv.Atoi(v); err != nil {
		return ""
	}
	return v
}
