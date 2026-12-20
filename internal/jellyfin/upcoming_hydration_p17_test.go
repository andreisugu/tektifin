package jellyfin

import (
	"testing"

	"github.com/andreisugu/tektifin/internal/store"
)

func TestP17UpcomingHydratesLocalDTOAndPreservesRemoteFallback(t *testing.T) {
	t.Parallel()
	e := newBatch1Env(t)
	favorite := true
	if _, err := e.st.UpdateUserData(e.viewer.ID, e.epID, nil, nil, &favorite, nil, nil); err != nil {
		t.Fatalf("set viewer favorite: %v", err)
	}
	if err := e.st.ReplaceUpcomingForSeries(e.serID, "The Mentalist", []store.UpcomingEpisode{
		{SeasonNum: 1, EpisodeNum: 1, Name: "Schedule name", Overview: "Schedule overview", AirDate: "2099-01-01"},
		{SeasonNum: 2, EpisodeNum: 1, Name: "Remote only", Overview: "Remote overview", AirDate: "2099-02-01"},
	}); err != nil {
		t.Fatalf("ReplaceUpcomingForSeries: %v", err)
	}
	ups, err := e.st.ListUpcomingEpisodesPagedP17(nil, 0, 0, 30)
	if err != nil {
		t.Fatalf("ListUpcomingEpisodesPagedP17: %v", err)
	}
	if len(ups) != 2 || ups[0].ItemID != e.epID || ups[1].ItemID != "" {
		t.Fatalf("hydrated upcoming rows = %+v, want local %q and remote-only empty", ups, e.epID)
	}

	dtos, err := e.h.upcomingDTOsP17(ups, e.viewer)
	if err != nil {
		t.Fatalf("upcomingDTOsP17: %v", err)
	}
	if len(dtos) != 2 {
		t.Fatalf("DTO count = %d, want 2", len(dtos))
	}
	local := dtos[0]
	if local.Id != e.epID || local.Name != "Schedule name" || local.Overview != "Schedule overview" {
		t.Errorf("local identity/schedule = %+v", local)
	}
	if local.Container != "mkv" || local.RunTimeTicks == nil || *local.RunTimeTicks != 2400*10_000_000 {
		t.Errorf("local media fields = container %q runtime %v", local.Container, local.RunTimeTicks)
	}
	if local.SeasonId != e.seaID || local.SeasonName != "Season 1" || local.VideoType != "VideoFile" {
		t.Errorf("local season fields = %+v", local)
	}
	if local.ProductionYear == nil || *local.ProductionYear != 2099 || local.PremiereDate != "2099-01-01T00:00:00.0000000Z" {
		t.Errorf("local schedule date = year %v premiere %q", local.ProductionYear, local.PremiereDate)
	}
	if !local.UserData.IsFavorite {
		t.Errorf("local UserData did not preserve the target user's favorite: %+v", local.UserData)
	}

	remote := dtos[1]
	if remote.Id == e.epID || remote.Name != "Remote only" || remote.LocationType != "Virtual" {
		t.Errorf("remote-only fallback = %+v", remote)
	}
}
