package store

import (
	"errors"
	"testing"
)

func newP2MediaStore(t *testing.T) *Store {
	t.Helper()
	st, err := Open(":memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.SyncLibraries([]Library{{ID: "p2lib", Name: "P2", CollectionType: "movies", Prefix: "P2"}}); err != nil {
		t.Fatalf("sync library: %v", err)
	}
	return st
}

func seedP2MediaItem(t *testing.T, st *Store, id, kind, parent, name, relPath string) *Item {
	t.Helper()
	it := &Item{ID: id, LibraryID: "p2lib", ParentID: parent, Kind: kind, Name: name, RelPath: relPath}
	if err := st.UpsertItem(it); err != nil {
		t.Fatalf("upsert %s: %v", id, err)
	}
	return it
}

func TestP2Media_MergeItemVersions(t *testing.T) {
	st := newP2MediaStore(t)
	primary := seedP2MediaItem(t, st, "p2primary", "Movie", "p2lib", "Primary", "P2/primary.mkv")
	primary.Versions = []MediaVersion{{ID: "existing", Name: "Existing", RelPath: "P2/existing.mkv"}}
	if err := st.UpsertItem(primary); err != nil {
		t.Fatalf("seed primary versions: %v", err)
	}
	secondary := seedP2MediaItem(t, st, "p2secondary", "Movie", "p2lib", "Secondary", "P2/secondary.mkv")
	if err := st.ReplaceMediaStreams(secondary.ID, []MediaStream{{StreamIndex: 0, StreamType: "Video", Codec: "hevc"}}); err != nil {
		t.Fatalf("seed secondary streams: %v", err)
	}

	if err := st.MergeItemVersions(primary.ID, []string{secondary.ID}); err != nil {
		t.Fatalf("merge: %v", err)
	}
	got, err := st.GetItem(primary.ID, "", false)
	if err != nil {
		t.Fatalf("get primary: %v", err)
	}
	if len(got.Versions) != 2 {
		t.Fatalf("versions = %+v, want existing plus secondary", got.Versions)
	}
	if got.Versions[1].ID != secondary.ID || got.Versions[1].RelPath != secondary.RelPath || len(got.Versions[1].Streams) != 1 {
		t.Fatalf("merged version = %+v", got.Versions[1])
	}
	if err := st.MergeItemVersions(primary.ID, []string{"p2missing"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing secondary error = %v, want ErrNotFound", err)
	}
}

func TestP2Media_DeleteAlternateSources(t *testing.T) {
	st := newP2MediaStore(t)
	it := seedP2MediaItem(t, st, "p2delete", "Movie", "p2lib", "Delete", "P2/delete.mkv")
	it.Versions = []MediaVersion{{ID: "alternate", RelPath: "P2/alternate.mkv"}}
	if err := st.UpsertItem(it); err != nil {
		t.Fatalf("seed versions: %v", err)
	}
	if err := st.DeleteAlternateSources(it.ID); err != nil {
		t.Fatalf("delete alternates: %v", err)
	}
	got, err := st.GetItem(it.ID, "", false)
	if err != nil || len(got.Versions) != 0 {
		t.Fatalf("versions after delete = %+v, err=%v", got.Versions, err)
	}
	if err := st.DeleteAlternateSources("p2missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing delete error = %v, want ErrNotFound", err)
	}
}

func TestP2Media_UpdateItemSubtitlesPreservesEmbeddedAndIndexes(t *testing.T) {
	st := newP2MediaStore(t)
	it := seedP2MediaItem(t, st, "p2subs", "Movie", "p2lib", "Subs", "P2/subs.mkv")
	streams := []MediaStream{
		{StreamIndex: 0, StreamType: "Video", Codec: "hevc"},
		{StreamIndex: 1, StreamType: "Subtitle", Codec: "subrip", IsExternal: false},
		{StreamIndex: 2, StreamType: "Subtitle", Codec: "subrip", IsExternal: true, ExternalRelPath: "P2/two.srt"},
		{StreamIndex: 3, StreamType: "Subtitle", Codec: "webvtt", IsExternal: true, ExternalRelPath: "P2/three.vtt"},
	}
	if err := st.ReplaceMediaStreams(it.ID, streams); err != nil {
		t.Fatalf("seed streams: %v", err)
	}
	keep := streams[3]
	keep.StreamIndex = 0 // a new row must not collide with an existing index
	if err := st.UpdateItemSubtitles(it.ID, []MediaStream{streams[3], keep}); err != nil {
		t.Fatalf("update subtitles: %v", err)
	}
	got, err := st.GetMediaStreams(it.ID)
	if err != nil {
		t.Fatalf("get streams: %v", err)
	}
	if len(got) != 4 {
		t.Fatalf("streams = %+v, want video, embedded subtitle, and two external subtitles", got)
	}
	if got[1].IsExternal || got[2].StreamIndex != 3 || got[3].StreamIndex != 4 {
		t.Fatalf("index preservation failed: %+v", got)
	}
	if err := st.UpdateItemSubtitles("p2missing", nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing update error = %v, want ErrNotFound", err)
	}
}

func TestP2Media_ThemeVideosAndEntityResolution(t *testing.T) {
	st := newP2MediaStore(t)
	movie := seedP2MediaItem(t, st, "p2movie", "Movie", "p2lib", "Movie", "P2/movie.mkv")
	movie.Genres = []string{"Drama"}
	movie.Studios = []string{"Studio"}
	movie.People = []Person{{Name: "Person", Type: "Actor"}}
	if err := st.UpsertItem(movie); err != nil {
		t.Fatalf("seed facets: %v", err)
	}
	seedP2MediaItem(t, st, "p2theme", "ThemeVideo", movie.ID, "Theme", "P2/theme.mp4")
	seedP2MediaItem(t, st, "p2song", "ThemeSong", movie.ID, "Song", "P2/theme.mp3")

	videos, err := st.GetThemeVideosForItem(movie.ID)
	if err != nil || len(videos) != 1 || videos[0].ID != "p2theme" {
		t.Fatalf("theme videos = %+v, err=%v", videos, err)
	}
	for _, tc := range []struct{ kind, name string }{{"genre", "drama"}, {"person", "person"}, {"studio", "studio"}} {
		got, err := st.ResolveEntityImageItem(tc.kind, tc.name)
		if err != nil || got.ID != movie.ID {
			t.Fatalf("resolve %s/%s = %+v, err=%v", tc.kind, tc.name, got, err)
		}
	}
	if _, err := st.ResolveEntityImageItem("genre", "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing entity error = %v, want ErrNotFound", err)
	}
}
