package jellyfin

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/andreisugu/tektifin/internal/store"
)

func TestP17OfficialImageBlurHashProjection(t *testing.T) {
	t.Parallel()
	falseValue := false
	actual := map[string]map[string]string{"Primary": {"tag": "blur"}}
	tests := []struct {
		name          string
		enableImages  *bool
		hashes        map[string]map[string]string
		wantPresent   bool
		wantActual    bool
		wantUserData  bool
		wantImageTags bool
	}{
		{name: "default empty", wantPresent: true, wantUserData: true, wantImageTags: true},
		{name: "default actual", hashes: actual, wantPresent: true, wantActual: true, wantUserData: true, wantImageTags: true},
		{name: "disabled actual", enableImages: &falseValue, hashes: actual, wantPresent: true, wantUserData: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			item := BaseItemDto{
				Name:              "P1E2",
				ImageTags:         map[string]string{},
				BackdropImageTags: []string{},
				ImageBlurHashes:   test.hashes,
				UserData:          UserItemDataDto{Key: "episode", ItemId: "episode"},
			}
			options := p17ClientDTOOptionsP17(nil, test.enableImages)
			raw, err := json.Marshal(newBaseItemDTOWireP17(item, options))
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]any
			if err := json.Unmarshal(raw, &fields); err != nil {
				t.Fatal(err)
			}
			blur, present := fields["ImageBlurHashes"]
			if present != test.wantPresent {
				t.Fatalf("ImageBlurHashes presence = %v, want %v: %s", present, test.wantPresent, raw)
			}
			if test.wantActual {
				if !reflect.DeepEqual(blur, map[string]any{"Primary": map[string]any{"tag": "blur"}}) {
					t.Fatalf("ImageBlurHashes = %#v, want actual hashes: %s", blur, raw)
				}
			} else if test.wantPresent && !reflect.DeepEqual(blur, map[string]any{}) {
				t.Fatalf("ImageBlurHashes = %#v, want empty object: %s", blur, raw)
			}
			if _, present := fields["UserData"]; present != test.wantUserData {
				t.Errorf("UserData presence = %v, want %v: %s", present, test.wantUserData, raw)
			}
			if _, present := fields["ImageTags"]; present != test.wantImageTags {
				t.Errorf("ImageTags presence = %v, want %v: %s", present, test.wantImageTags, raw)
			}
		})
	}
}

func TestP17OfficialProductionYearProjection(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name         string
		year         int
		premiereDate string
		want         int
	}{
		{name: "premiere date", premiereDate: "2099-01-01", want: 2099},
		{name: "premiere timestamp", premiereDate: "2024-01-08T00:00:00Z", want: 2024},
		{name: "explicit year wins", year: 2024, premiereDate: "2099-01-01", want: 2024},
		{name: "invalid premiere", premiereDate: "unknown"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			dto := toBaseItemDtoForUser(&store.Item{
				Name: "P1E2", Kind: "Episode", Year: test.year, PremiereDate: test.premiereDate,
			}, "server", false, nil, nil)
			if test.want == 0 {
				if dto.ProductionYear != nil {
					t.Fatalf("ProductionYear = %d, want omitted", *dto.ProductionYear)
				}
				return
			}
			if dto.ProductionYear == nil || *dto.ProductionYear != test.want {
				t.Fatalf("ProductionYear = %v, want %d", dto.ProductionYear, test.want)
			}
		})
	}
}

func TestP17OfficialUpcomingProductionYear(t *testing.T) {
	t.Parallel()
	dto := toUpcomingEpisodeDto(store.UpcomingEpisode{
		SeriesID: "series", SeriesName: "Probe Show", SeasonNum: 1, EpisodeNum: 3, AirDate: "2099-01-01",
	}, "server")
	if dto.ProductionYear == nil || *dto.ProductionYear != 2099 {
		t.Fatalf("ProductionYear = %v, want 2099", dto.ProductionYear)
	}
	dto = toUpcomingEpisodeDto(store.UpcomingEpisode{AirDate: "unknown"}, "server")
	if dto.ProductionYear != nil {
		t.Fatalf("ProductionYear = %d for an invalid air date, want omitted", *dto.ProductionYear)
	}
}
