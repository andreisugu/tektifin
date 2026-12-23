package metadata

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPickBestTMDBLogo(t *testing.T) {
	logos := []tmdbLogo{
		{FilePath: "/fr.png", ISO6391: "fr", VoteAverage: 9.5, Width: 1000},
		{FilePath: "/en.svg", ISO6391: "en", VoteAverage: 9.9, Width: 1000},
		{FilePath: "/neutral.png", ISO6391: "", VoteAverage: 8.0, Width: 800},
		{FilePath: "/en-best.png", ISO6391: "en", VoteAverage: 7.2, Width: 800},
		{FilePath: "/en-low.png", ISO6391: "en", VoteAverage: 4.0, Width: 500},
	}
	got := pickBestTMDBLogo(logos)
	want := "https://image.tmdb.org/t/p/w500/en-best.png"
	if got != want {
		t.Fatalf("pickBestTMDBLogo = %q, want %q", got, want)
	}

	if got := pickBestTMDBLogo([]tmdbLogo{{FilePath: "/fr.png", ISO6391: "fr"}}); got != "" {
		t.Fatalf("expected empty for non-en logo, got %q", got)
	}
}

func TestMetahubLogoURLValidation(t *testing.T) {
	f := NewFetcher(t.TempDir(), nil)
	if got := f.metahubLogoURL("tt0903747"); got != "https://images.metahub.space/logo/medium/tt0903747/img" {
		t.Fatalf("valid imdb = %q", got)
	}
	for _, bad := range []string{"", "tt", "tt1", "nm12345", "tt123/../etc", "123456"} {
		if got := f.metahubLogoURL(bad); got != "" {
			t.Fatalf("bad imdb %q should be rejected, got %q", bad, got)
		}
	}
}

func TestFetchSeriesAndMovieKeylessMetahubLogo(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasPrefix(r.URL.Path, "/singlesearch/shows"):
			_, _ = w.Write([]byte(`{
				"id": 169,
				"name": "Breaking Bad",
				"premiered": "2008-01-20",
				"status": "Ended",
				"externals": {"imdb": "tt0903747", "thetvdb": 81189},
				"image": {"original": "http://example.invalid/poster.jpg"},
				"_embedded": {"episodes": [], "cast": [], "seasons": []}
			}`))
		case strings.HasPrefix(r.URL.Path, "/suggestion/"):
			_, _ = w.Write([]byte(`{
				"d": [{"id": "tt0133093", "l": "The Matrix", "y": 1999, "qid": "movie", "i": {"imageUrl": "http://example.invalid/matrix.jpg"}}]
			}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	f := NewFetcher(t.TempDir(), nil)
	f.SetLocalTestServer(srv.URL)

	ser, err := f.FetchSeries(context.Background(), "Breaking Bad", false)
	if err != nil {
		t.Fatalf("FetchSeries: %v", err)
	}
	wantSerLogo := srv.URL + "/logo/medium/tt0903747/img"
	if ser.LogoURL != wantSerLogo {
		t.Fatalf("series LogoURL = %q, want %q", ser.LogoURL, wantSerLogo)
	}

	mov, err := f.FetchMovie(context.Background(), "The Matrix", 1999, nil)
	if err != nil {
		t.Fatalf("FetchMovie: %v", err)
	}
	wantMovLogo := srv.URL + "/logo/medium/tt0133093/img"
	if mov.LogoURL != wantMovLogo {
		t.Fatalf("movie LogoURL = %q, want %q", mov.LogoURL, wantMovLogo)
	}
}

func TestFetchTMDBSeriesAndMovieLogoPreferredOverMetahub(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/3/search/tv":
			_, _ = w.Write([]byte(`{"results":[{"id":1396,"name":"Breaking Bad","first_air_date":"2008-01-20"}]}`))
		case "/3/tv/1396":
			_, _ = w.Write([]byte(`{"external_ids":{"imdb_id":"tt0903747"},"images":{"logos":[{"file_path":"/bb-en.png","iso_639_1":"en","vote_average":8.5,"width":800}]}}`))
		case "/3/search/movie":
			_, _ = w.Write([]byte(`{"results":[{"id":603,"title":"The Matrix","release_date":"1999-03-30"}]}`))
		case "/3/movie/603":
			_, _ = w.Write([]byte(`{"imdb_id":"tt0133093","images":{"logos":[{"file_path":"/mx-en.png","iso_639_1":"en","vote_average":9.0,"width":900}]}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	f := NewFetcher(t.TempDir(), func() string { return "test-key" })
	f.SetLocalTestServer(srv.URL)

	ser, err := f.FetchSeries(context.Background(), "Breaking Bad", false)
	if err != nil {
		t.Fatalf("FetchSeries: %v", err)
	}
	if ser.LogoURL != "https://image.tmdb.org/t/p/w500/bb-en.png" {
		t.Fatalf("series LogoURL = %q", ser.LogoURL)
	}

	mov, err := f.FetchMovie(context.Background(), "The Matrix", 1999, nil)
	if err != nil {
		t.Fatalf("FetchMovie: %v", err)
	}
	if mov.LogoURL != "https://image.tmdb.org/t/p/w500/mx-en.png" {
		t.Fatalf("movie LogoURL = %q", mov.LogoURL)
	}
}

func TestKeylessCinemetaMovieAndTVMazeRichness(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasPrefix(r.URL.Path, "/suggestion/"):
			_, _ = w.Write([]byte(`{"d":[{"id":"tt0133093","l":"The Matrix","y":1999,"qid":"movie","i":{"imageUrl":"http://example.invalid/poster.jpg"}}]}`))
		case r.URL.Path == "/meta/movie/tt0133093.json":
			_, _ = w.Write([]byte(`{"meta":{
				"name":"The Matrix",
				"description":"A computer hacker learns the truth.",
				"background":"http://example.invalid/bg.jpg",
				"logo":"http://example.invalid/logo.png",
				"imdbRating":"8.7",
				"released":"1999-03-31T00:00:00.000Z",
				"genres":["Action","Sci-Fi"],
				"director":["Lana Wachowski"],
				"writer":["Lilly Wachowski"],
				"cast":["Keanu Reeves","Carrie-Anne Moss"]
			}}`))
		case strings.HasPrefix(r.URL.Path, "/singlesearch/shows"):
			_, _ = w.Write([]byte(`{
				"id": 169,
				"name": "Breaking Bad",
				"premiered": "2008-01-20",
				"status": "Ended",
				"externals": {"imdb": "tt0903747"},
				"_embedded": {
					"episodes": [{"name":"Pilot","season":1,"number":1,"airdate":"2008-01-20","runtime":58,"rating":{"average":8.9}}],
					"cast": [{"person":{"name":"Bryan Cranston","image":{"medium":"http://example.invalid/bryan.jpg"}},"character":{"name":"Walter White"}}],
					"seasons": []
				}
			}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	f := NewFetcher(t.TempDir(), nil)
	f.SetLocalTestServer(srv.URL)

	mov, err := f.FetchMovie(context.Background(), "The Matrix", 1999, nil)
	if err != nil {
		t.Fatalf("FetchMovie: %v", err)
	}
	if mov.Overview == "" || mov.BackdropURL != "http://example.invalid/bg.jpg" || mov.Rating != 8.7 || len(mov.Genres) != 2 || len(mov.People) != 4 || mov.PremiereDate != "1999-03-31" {
		t.Fatalf("unexpected Cinemeta movie meta: %+v", mov)
	}

	ser, err := f.FetchSeries(context.Background(), "Breaking Bad", false)
	if err != nil {
		t.Fatalf("FetchSeries: %v", err)
	}
	if ser.BackdropURL != srv.URL+"/background/medium/tt0903747/img" {
		t.Fatalf("expected Metahub backdrop fallback, got %q", ser.BackdropURL)
	}
	if len(ser.People) != 1 || ser.People[0].ImageURL != "http://example.invalid/bryan.jpg" {
		t.Fatalf("expected cast ImageURL, got %+v", ser.People)
	}
	if ep, ok := ser.Episodes["S1E1"]; !ok || ep.Rating != 8.9 {
		t.Fatalf("expected episode rating 8.9, got %+v", ep)
	}
}
