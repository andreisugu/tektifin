package jellyfin

import (
	"encoding/json"
	"reflect"
	"testing"
)

func decodeP17WireObject(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode wire object: %v\n%s", err, raw)
	}
	return out
}

func TestP17WireProjectionDefaultMatchesBaseItemDTO(t *testing.T) {
	t.Parallel()
	items := []BaseItemDto{
		{},
		{
			Name:              "Fixture",
			ImageTags:         map[string]string{},
			BackdropImageTags: []string{},
			ImageBlurHashes:   map[string]map[string]string{"Primary": {"tag": "blur"}},
			UserData:          UserItemDataDto{Key: "item", ItemId: "item", PlayCount: 2},
		},
	}
	for i, item := range items {
		want, err := json.Marshal(item)
		if err != nil {
			t.Fatal(err)
		}
		got, err := json.Marshal(newBaseItemDTOWireP17(item, dtoWireOptionsP17{}))
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != string(want) {
			t.Errorf("item %d default projection changed JSON\n got: %s\nwant: %s", i, got, want)
		}
	}
}

func TestP17WireProjectionCapturedOmissions(t *testing.T) {
	t.Parallel()
	item := BaseItemDto{
		Name:              "2024",
		ImageTags:         map[string]string{},
		BackdropImageTags: []string{},
		ImageBlurHashes:   map[string]map[string]string{},
		UserData:          UserItemDataDto{Key: "Year-2024", ItemId: "Year-2024"},
	}
	raw, err := json.Marshal(newBaseItemDTOWireP17(item, dtoWireOptionsP17{
		omitUserData:             true,
		omitImages:               true,
		emitEmptyImageBlurHashes: true,
	}))
	if err != nil {
		t.Fatal(err)
	}
	fields := decodeP17WireObject(t, raw)
	for _, key := range []string{"UserData", "ImageTags", "BackdropImageTags"} {
		if _, present := fields[key]; present {
			t.Errorf("%s was not omitted: %s", key, raw)
		}
	}
	if blur, present := fields["ImageBlurHashes"]; !present || !reflect.DeepEqual(blur, map[string]any{}) {
		t.Errorf("ImageBlurHashes = %#v, present=%v; want empty object in %s", blur, present, raw)
	}
	if fields["Name"] != "2024" {
		t.Errorf("unrelated field changed: %s", raw)
	}
}

func TestP17WireProjectionOmitsFieldsIndependently(t *testing.T) {
	t.Parallel()
	item := BaseItemDto{
		Name:              "Fixture",
		ImageTags:         map[string]string{},
		BackdropImageTags: []string{},
		UserData:          UserItemDataDto{Key: "item", ItemId: "item"},
	}
	t.Run("userdata only", func(t *testing.T) {
		raw, err := json.Marshal(newBaseItemDTOWireP17(item, dtoWireOptionsP17{omitUserData: true}))
		if err != nil {
			t.Fatal(err)
		}
		fields := decodeP17WireObject(t, raw)
		if _, present := fields["UserData"]; present {
			t.Errorf("UserData was not omitted: %s", raw)
		}
		if !reflect.DeepEqual(fields["ImageTags"], map[string]any{}) || !reflect.DeepEqual(fields["BackdropImageTags"], []any{}) {
			t.Errorf("enabled empty image collections changed: %s", raw)
		}
	})
	t.Run("images only", func(t *testing.T) {
		raw, err := json.Marshal(newBaseItemDTOWireP17(item, dtoWireOptionsP17{omitImages: true}))
		if err != nil {
			t.Fatal(err)
		}
		fields := decodeP17WireObject(t, raw)
		for _, key := range []string{"ImageTags", "BackdropImageTags"} {
			if _, present := fields[key]; present {
				t.Errorf("%s was not omitted: %s", key, raw)
			}
		}
		if _, present := fields["UserData"]; !present {
			t.Errorf("UserData was incorrectly omitted: %s", raw)
		}
	})
}

func TestP17QueryResultWirePreservesCountAndEmptyItems(t *testing.T) {
	t.Parallel()
	raw, err := json.Marshal(newQueryResultWireP17(nil, 7, 999, dtoWireOptionsP17{emitEmptyImageBlurHashes: true}))
	if err != nil {
		t.Fatal(err)
	}
	fields := decodeP17WireObject(t, raw)
	if !reflect.DeepEqual(fields["Items"], []any{}) {
		t.Errorf("Items = %#v, want [] in %s", fields["Items"], raw)
	}
	if fields["TotalRecordCount"] != float64(7) || fields["StartIndex"] != float64(999) {
		t.Errorf("paging fields changed: %s", raw)
	}
}
