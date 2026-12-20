package metadata

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func TestFetcherKeylessTVMazeAndAniListAndNFO(t *testing.T) {
	imgBytes := append([]byte{0xFF, 0xD8, 0xFF, 0xE0}, make([]byte, 128)...)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/graphql":
			_, _ = w.Write([]byte(`{"data":{"Media":{
				"id":154587,"idMal":52991,
				"title":{"english":"Frieren: Beyond Journey's End","romaji":"Sousou no Frieren","native":"葬送のフリーレン"},
				"description":"<p>An elf mage journeys after victory.</p>",
				"genres":["Adventure","Drama","Fantasy"],
				"averageScore":91,"seasonYear":2023,
				"startDate":{"year":2023,"month":9,"day":29},
				"status":"FINISHED",
				"studios":{"nodes":[{"name":"MADHOUSE"}]},
				"coverImage":{"extraLarge":"` + "http://" + r.Host + `/poster.jpg"},
				"bannerImage":"` + "http://" + r.Host + `/banner.jpg"
			}}}`))
		case strings.HasPrefix(r.URL.Path, "/singlesearch/shows"):
			_, _ = w.Write([]byte(`{
				"id":123,"name":"Frieren","summary":"<p>TVMaze summary.</p>","premiered":"2023-09-29","status":"Ended",
				"genres":["Anime","Fantasy"],"rating":{"average":8.9},
				"externals":{"thetvdb":424536,"imdb":"tt22248376"},
				"image":{"original":"` + "http://" + r.Host + `/poster.jpg"},
				"_embedded":{"episodes":[{"name":"The Journey's End","season":1,"number":1,"airdate":"2023-09-29","runtime":25,"summary":"<p>First ep.</p>"}]}
			}`))
		case strings.HasPrefix(r.URL.Path, "/suggestion/"):
			_, _ = w.Write([]byte(`{"d":[{"id":"tt0241527","l":"Harry Potter","y":2001,"i":{"imageUrl":"http://` + r.Host + `/poster.jpg"}}]}`))
		case r.URL.Path == "/poster.jpg" || r.URL.Path == "/banner.jpg":
			_, _ = w.Write(imgBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	imgDir := t.TempDir()
	f := NewFetcher(imgDir, nil)
	f.anilistURL = srv.URL + "/graphql"
	f.tvmazeBase = srv.URL
	f.imdbSugBase = srv.URL + "/suggestion"
	f.anilistDelay = time.Millisecond

	meta, err := f.FetchSeries(context.Background(), "Sousou no Frieren", true)
	if err != nil {
		t.Fatal(err)
	}
	if meta.Title != "Frieren: Beyond Journey's End" || meta.ProviderIDs["AniList"] != "154587" || meta.ProviderIDs["Imdb"] != "tt22248376" || meta.ProviderIDs["Tvdb"] != "424536" {
		t.Fatalf("unexpected series meta: %+v", meta)
	}
	if meta.Episodes["S1E1"].Title != "The Journey's End" {
		t.Fatalf("missing TVMaze episode supplement: %+v", meta.Episodes)
	}

	// imgBytes is a header-only fake JPEG, so no dimensions can be read from it.
	tag, bh, width, height, err := f.CacheImage(context.Background(), "item123", "Primary", meta.PosterURL)
	if err != nil || len(tag) != 8 {
		t.Fatalf("CacheImage failed: tag=%q bh=%q err=%v", tag, bh, err)
	}
	if width != 0 || height != 0 {
		t.Fatalf("CacheImage dimensions = %dx%d, want 0x0 for an undecodable fixture", width, height)
	}
	p := f.ImageFilePath("item123", "Primary")
	if p == "" {
		t.Fatalf("expected cached image file on disk")
	}
	if st, err := os.Stat(p); err != nil || st.Size() != int64(len(imgBytes)) {
		t.Fatalf("bad cached image file: %v", err)
	}

	// Test Movie NFO + keyless IMDb suggestion fallback
	nfo := []byte("Release Info\nhttps://www.imdb.com/title/tt0241527/\n")
	mm, err := f.FetchMovie(context.Background(), "Harry Potter", 2001, nfo)
	if err != nil {
		t.Fatal(err)
	}
	if mm.ProviderIDs["Imdb"] != "tt0241527" || mm.PosterURL == "" {
		t.Fatalf("bad movie meta: %+v", mm)
	}
}
