package jellyfin

import "encoding/json"

// dtoWireOptionsP17 controls optional BaseItemDto fields without changing the
// shared DTO type. The zero value preserves the existing response exactly.
type dtoWireOptionsP17 struct {
	omitUserData             bool
	omitImages               bool
	emitEmptyImageBlurHashes bool
}

// baseItemDTOWireP17 is a request-scoped wire projection. It is deliberately
// not used for unmarshaling or persisted state.
type baseItemDTOWireP17 struct {
	dto     BaseItemDto
	options dtoWireOptionsP17
}

func newBaseItemDTOWireP17(dto BaseItemDto, options dtoWireOptionsP17) baseItemDTOWireP17 {
	return baseItemDTOWireP17{dto: dto, options: options}
}

func newBaseItemDTOWiresP17(items []BaseItemDto, options dtoWireOptionsP17) []baseItemDTOWireP17 {
	out := make([]baseItemDTOWireP17, len(items))
	for i, item := range items {
		out[i] = newBaseItemDTOWireP17(item, options)
	}
	return out
}

type baseItemDTOAliasP17 BaseItemDto

// MarshalJSON keeps the default encoding untouched. When projection is needed,
// shallow outer fields replace their promoted alias counterparts, allowing
// nil pointers to omit a field while non-nil pointers preserve empty objects,
// arrays, and nulls exactly as the original value encodes them.
func (w baseItemDTOWireP17) MarshalJSON() ([]byte, error) {
	if w.options == (dtoWireOptionsP17{}) {
		return json.Marshal(w.dto)
	}

	type projection struct {
		*baseItemDTOAliasP17
		UserData          *UserItemDataDto              `json:"UserData,omitempty"`
		ImageTags         *map[string]string            `json:"ImageTags,omitempty"`
		BackdropImageTags *[]string                     `json:"BackdropImageTags,omitempty"`
		ImageBlurHashes   *map[string]map[string]string `json:"ImageBlurHashes,omitempty"`
	}
	out := projection{baseItemDTOAliasP17: (*baseItemDTOAliasP17)(&w.dto)}
	if !w.options.omitUserData {
		out.UserData = &w.dto.UserData
	}
	if !w.options.omitImages {
		out.ImageTags = &w.dto.ImageTags
		out.BackdropImageTags = &w.dto.BackdropImageTags
	}
	if w.options.omitImages {
		if w.options.emitEmptyImageBlurHashes {
			empty := map[string]map[string]string{}
			out.ImageBlurHashes = &empty
		}
	} else if len(w.dto.ImageBlurHashes) > 0 || w.options.emitEmptyImageBlurHashes {
		if w.dto.ImageBlurHashes == nil {
			empty := map[string]map[string]string{}
			out.ImageBlurHashes = &empty
		} else {
			out.ImageBlurHashes = &w.dto.ImageBlurHashes
		}
	}
	return json.Marshal(out)
}

// queryResultWireP17 applies one projection to every item while leaving the
// endpoint-specific TotalRecordCount decision with the caller.
type queryResultWireP17 struct {
	Items            []baseItemDTOWireP17 `json:"Items"`
	TotalRecordCount int                  `json:"TotalRecordCount"`
	StartIndex       int                  `json:"StartIndex"`
}

func newQueryResultWireP17(items []BaseItemDto, totalRecordCount, startIndex int, options dtoWireOptionsP17) queryResultWireP17 {
	return queryResultWireP17{
		Items:            newBaseItemDTOWiresP17(items, options),
		TotalRecordCount: totalRecordCount,
		StartIndex:       startIndex,
	}
}
