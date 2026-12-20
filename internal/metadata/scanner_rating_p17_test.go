package metadata

import (
	"bytes"
	"testing"

	"github.com/andreisugu/tektifin/internal/store"
)

// TestParseEpisodeNFOmpaa pins the episode-level <mpaa> parsing added for
// official 10.10.7 parity (digest-pinned probe Q2/S2: official reads mpaa from
// episodedetails NFOs). An mpaa-only sidecar is a valid document.
func TestParseEpisodeNFOmpaa(t *testing.T) {
	if nfo := ParseEpisodeNFO([]byte(`<episodedetails><mpaa>TV-PG</mpaa></episodedetails>`)); nfo == nil {
		t.Fatal("mpaa-only episodedetails NFO did not parse")
	} else if nfo.OfficialRating != "TV-PG" {
		t.Fatalf("mpaa-only NFO rating = %q, want TV-PG", nfo.OfficialRating)
	}
	nfo := ParseEpisodeNFO([]byte(`<episodedetails><title>Pilot</title><plot>Opening.</plot><aired>2024-01-01</aired><mpaa> TV-14 </mpaa></episodedetails>`))
	if nfo == nil {
		t.Fatal("full episodedetails NFO did not parse")
	}
	if nfo.OfficialRating != "TV-14" {
		t.Fatalf("rating = %q, want trimmed TV-14", nfo.OfficialRating)
	}
	if nfo.Title != "Pilot" || nfo.Overview != "Opening." || nfo.PremiereDate != "2024-01-01" {
		t.Fatalf("other fields regressed: %+v", nfo)
	}
	if nfo := ParseEpisodeNFO([]byte(`<episodedetails><title>Pilot</title></episodedetails>`)); nfo == nil || nfo.OfficialRating != "" {
		t.Fatalf("NFO without mpaa = %+v, want non-nil with empty rating", nfo)
	}
	if nfo := ParseEpisodeNFO([]byte(`<episodedetails></episodedetails>`)); nfo != nil {
		t.Fatalf("empty episodedetails parsed as %+v, want nil", nfo)
	}
}

// TestScannerEpisodeNFOmpaaDirectOnly pins the scanner-side rating model from
// the official 10.10.7 probes (Q1/Q2): the series tvshow.nfo mpaa raises the
// parental LEVEL of unrated children but is never copied onto their
// official_rating, while an episode's OWN episodetails mpaa becomes its direct
// rating and wins over the series level (own-wins). Levels are asserted
// behaviorally through the capped queries the API runs.
func TestScannerEpisodeNFOmpaaDirectOnly(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, "Shows/Probe Show/tvshow.nfo", []byte(`<tvshow>
		<title>Probe Show</title>
		<plot>Rated series.</plot>
		<mpaa>TV-14</mpaa>
	</tvshow>`))
	writeTree(t, root, "Shows/Probe Show/Season 01/Probe Show S01E01.mkv", bytes.Repeat([]byte("V"), 64))
	// Own episode rating, LOWER than the series (the probe Q2 shape).
	writeTree(t, root, "Shows/Probe Show/Season 01/Probe Show S01E01.nfo", []byte(`<episodedetails>
		<title>Own Rated</title>
		<mpaa>TV-PG</mpaa>
	</episodedetails>`))
	writeTree(t, root, "Shows/Probe Show/Season 01/Probe Show S01E02.mkv", bytes.Repeat([]byte("V"), 64))
	// Unrated episode: NFO present but no mpaa.
	writeTree(t, root, "Shows/Probe Show/Season 01/Probe Show S01E02.nfo", []byte(`<episodedetails>
		<title>Unrated</title>
	</episodedetails>`))

	st, libs := newParityStore(t, store.Library{Name: "Shows", CollectionType: "tvshows", Prefix: "Shows"})
	be := newParityBackend(t, root)
	sc := NewScanner(st, be, newParityFetcher(t, offlineHandler()))

	scanOnce(t, sc, false)

	libID := libs["Shows"].ID
	ser := requireItem(t, st, libID, "Series", func(*store.Item) bool { return true })
	if ser.OfficialRating != "TV-14" {
		t.Fatalf("series rating = %q, want TV-14", ser.OfficialRating)
	}
	ownEp := requireItem(t, st, libID, "Episode", func(it *store.Item) bool { return it.EpisodeNum == 1 })
	unratedEp := requireItem(t, st, libID, "Episode", func(it *store.Item) bool { return it.EpisodeNum == 2 })
	season := requireItem(t, st, libID, "Season", func(*store.Item) bool { return true })

	// The episode's OWN mpaa is applied as its direct rating.
	if ownEp.OfficialRating != "TV-PG" {
		t.Fatalf("own-rated episode rating = %q, want TV-PG from its episode NFO", ownEp.OfficialRating)
	}
	// The unrated episode and the season inherit only the numeric level; the
	// series rating string is never copied down (direct-only, probe Q1).
	for _, it := range []*store.Item{unratedEp, season} {
		if it.OfficialRating != "" {
			t.Fatalf("%s %q official_rating = %q, want empty (series mpaa must not propagate)", it.Kind, it.Name, it.OfficialRating)
		}
	}

	episodeIDs := func(maxRating int) map[string]bool {
		t.Helper()
		items, _, err := st.QueryItems(store.ItemFilter{
			IncludeKinds:      []string{"Episode"},
			SeriesID:          ser.ID,
			MaxParentalRating: maxRating,
			Limit:             50,
		})
		if err != nil {
			t.Fatalf("capped episode query: %v", err)
		}
		out := map[string]bool{}
		for _, it := range items {
			out[it.ID] = true
		}
		return out
	}

	// Own-wins (probe Q2 list ACL): under a TV-PG cap the own-TV-PG episode
	// stays visible while its unrated sibling (inheriting TV-14) is hidden.
	capped := episodeIDs(store.RatingLevel("TV-PG"))
	if !capped[ownEp.ID] {
		t.Fatal("TV-PG-capped query hid the own-TV-PG episode (own-wins violated)")
	}
	if capped[unratedEp.ID] {
		t.Fatal("TV-PG-capped query returned the unrated episode inheriting TV-14")
	}
	// Under a TV-14 cap both are visible.
	wide := episodeIDs(store.RatingLevel("TV-14"))
	if !wide[ownEp.ID] || !wide[unratedEp.ID] {
		t.Fatalf("TV-14-capped query = %v, want both episodes", wide)
	}

	// The unrated season inherits the series level the same way.
	seasonVisible := func(maxRating int) bool {
		t.Helper()
		items, _, err := st.QueryItems(store.ItemFilter{
			IncludeKinds:      []string{"Season"},
			SeriesID:          ser.ID,
			MaxParentalRating: maxRating,
			Limit:             50,
		})
		if err != nil {
			t.Fatalf("capped season query: %v", err)
		}
		for _, it := range items {
			if it.ID == season.ID {
				return true
			}
		}
		return false
	}
	if seasonVisible(store.RatingLevel("TV-PG")) {
		t.Fatal("TV-PG-capped query returned the season inheriting TV-14")
	}
	if !seasonVisible(store.RatingLevel("TV-14")) {
		t.Fatal("TV-14-capped query hid the season inheriting TV-14")
	}
}
