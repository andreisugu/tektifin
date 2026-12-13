package jellyfin

import "net/http"

// CultureDto matches Jellyfin 10.10 CultureDto.
type CultureDto struct {
	Name                        string   `json:"Name"`
	DisplayName                 string   `json:"DisplayName"`
	TwoLetterISOLanguageName    string   `json:"TwoLetterISOLanguageName"`
	ThreeLetterISOLanguageName  string   `json:"ThreeLetterISOLanguageName"`
	ThreeLetterISOLanguageNames []string `json:"ThreeLetterISOLanguageNames"`
}

// CountryInfo matches Jellyfin 10.10 CountryInfo.
type CountryInfo struct {
	Name                     string `json:"Name"`
	DisplayName              string `json:"DisplayName"`
	TwoLetterISORegionName   string `json:"TwoLetterISORegionName"`
	ThreeLetterISORegionName string `json:"ThreeLetterISORegionName"`
}

// ParentalRating matches Jellyfin 10.10 ParentalRating.
type ParentalRating struct {
	Name  string `json:"Name"`
	Value int    `json:"Value"`
}

// LocalizationOption matches Jellyfin 10.10 LocalizationOption.
type LocalizationOption struct {
	Name  string `json:"Name"`
	Value string `json:"Value"`
}

// handleLocalization serves the static Jellyfin localization catalogs. They are
// compact on purpose: clients only use them to fill language pickers.
func (h *Handler) handleLocalization(w http.ResponseWriter, r *http.Request, section string) {
	switch section {
	case "cultures":
		writeJSON(w, http.StatusOK, localizationCultures)
	case "countries":
		writeJSON(w, http.StatusOK, localizationCountries)
	case "parentalratings":
		writeJSON(w, http.StatusOK, localizationParentalRatings)
	case "options", "languages":
		writeJSON(w, http.StatusOK, localizationOptions)
	default:
		writeJSON(w, http.StatusOK, []any{})
	}
}

// newCulture builds a CultureDto; bibliographic (/B) and terminology (/T) aliases
// are listed alongside the primary 3-letter code.
func newCulture(display, two, three string, aliases ...string) CultureDto {
	return CultureDto{
		Name:                        display,
		DisplayName:                 display,
		TwoLetterISOLanguageName:    two,
		ThreeLetterISOLanguageName:  three,
		ThreeLetterISOLanguageNames: append([]string{three}, aliases...),
	}
}

var localizationCultures = []CultureDto{
	newCulture("English", "en", "eng"),
	newCulture("Japanese", "ja", "jpn"),
	newCulture("Romanian", "ro", "ron", "rum"),
	newCulture("Spanish", "es", "spa"),
	newCulture("French", "fr", "fra", "fre"),
	newCulture("German", "de", "deu", "ger"),
	newCulture("Italian", "it", "ita"),
	newCulture("Portuguese", "pt", "por"),
	newCulture("Korean", "ko", "kor"),
	newCulture("Chinese", "zh", "zho", "chi"),
	newCulture("Russian", "ru", "rus"),
	newCulture("Polish", "pl", "pol"),
	newCulture("Dutch", "nl", "nld", "dut"),
	newCulture("Swedish", "sv", "swe"),
	newCulture("Norwegian", "no", "nor"),
	newCulture("Danish", "da", "dan"),
	newCulture("Finnish", "fi", "fin"),
	newCulture("Czech", "cs", "ces", "cze"),
	newCulture("Hungarian", "hu", "hun"),
	newCulture("Turkish", "tr", "tur"),
	newCulture("Arabic", "ar", "ara"),
	newCulture("Hindi", "hi", "hin"),
	newCulture("Ukrainian", "uk", "ukr"),
	newCulture("Greek", "el", "ell", "gre"),
	newCulture("Hebrew", "he", "heb"),
	newCulture("Thai", "th", "tha"),
	newCulture("Vietnamese", "vi", "vie"),
	newCulture("Indonesian", "id", "ind"),
}

var localizationCountries = []CountryInfo{
	{Name: "United States", DisplayName: "United States", TwoLetterISORegionName: "US", ThreeLetterISORegionName: "USA"},
	{Name: "United Kingdom", DisplayName: "United Kingdom", TwoLetterISORegionName: "GB", ThreeLetterISORegionName: "GBR"},
	{Name: "Canada", DisplayName: "Canada", TwoLetterISORegionName: "CA", ThreeLetterISORegionName: "CAN"},
	{Name: "Australia", DisplayName: "Australia", TwoLetterISORegionName: "AU", ThreeLetterISORegionName: "AUS"},
	{Name: "Germany", DisplayName: "Germany", TwoLetterISORegionName: "DE", ThreeLetterISORegionName: "DEU"},
	{Name: "France", DisplayName: "France", TwoLetterISORegionName: "FR", ThreeLetterISORegionName: "FRA"},
	{Name: "Spain", DisplayName: "Spain", TwoLetterISORegionName: "ES", ThreeLetterISORegionName: "ESP"},
	{Name: "Italy", DisplayName: "Italy", TwoLetterISORegionName: "IT", ThreeLetterISORegionName: "ITA"},
	{Name: "Portugal", DisplayName: "Portugal", TwoLetterISORegionName: "PT", ThreeLetterISORegionName: "PRT"},
	{Name: "Netherlands", DisplayName: "Netherlands", TwoLetterISORegionName: "NL", ThreeLetterISORegionName: "NLD"},
	{Name: "Belgium", DisplayName: "Belgium", TwoLetterISORegionName: "BE", ThreeLetterISORegionName: "BEL"},
	{Name: "Switzerland", DisplayName: "Switzerland", TwoLetterISORegionName: "CH", ThreeLetterISORegionName: "CHE"},
	{Name: "Austria", DisplayName: "Austria", TwoLetterISORegionName: "AT", ThreeLetterISORegionName: "AUT"},
	{Name: "Sweden", DisplayName: "Sweden", TwoLetterISORegionName: "SE", ThreeLetterISORegionName: "SWE"},
	{Name: "Norway", DisplayName: "Norway", TwoLetterISORegionName: "NO", ThreeLetterISORegionName: "NOR"},
	{Name: "Denmark", DisplayName: "Denmark", TwoLetterISORegionName: "DK", ThreeLetterISORegionName: "DNK"},
	{Name: "Finland", DisplayName: "Finland", TwoLetterISORegionName: "FI", ThreeLetterISORegionName: "FIN"},
	{Name: "Poland", DisplayName: "Poland", TwoLetterISORegionName: "PL", ThreeLetterISORegionName: "POL"},
	{Name: "Romania", DisplayName: "Romania", TwoLetterISORegionName: "RO", ThreeLetterISORegionName: "ROU"},
	{Name: "Czechia", DisplayName: "Czechia", TwoLetterISORegionName: "CZ", ThreeLetterISORegionName: "CZE"},
	{Name: "Hungary", DisplayName: "Hungary", TwoLetterISORegionName: "HU", ThreeLetterISORegionName: "HUN"},
	{Name: "Greece", DisplayName: "Greece", TwoLetterISORegionName: "GR", ThreeLetterISORegionName: "GRC"},
	{Name: "Turkey", DisplayName: "Turkey", TwoLetterISORegionName: "TR", ThreeLetterISORegionName: "TUR"},
	{Name: "Japan", DisplayName: "Japan", TwoLetterISORegionName: "JP", ThreeLetterISORegionName: "JPN"},
	{Name: "South Korea", DisplayName: "South Korea", TwoLetterISORegionName: "KR", ThreeLetterISORegionName: "KOR"},
	{Name: "China", DisplayName: "China", TwoLetterISORegionName: "CN", ThreeLetterISORegionName: "CHN"},
	{Name: "Brazil", DisplayName: "Brazil", TwoLetterISORegionName: "BR", ThreeLetterISORegionName: "BRA"},
	{Name: "Mexico", DisplayName: "Mexico", TwoLetterISORegionName: "MX", ThreeLetterISORegionName: "MEX"},
}

var localizationParentalRatings = []ParentalRating{
	{Name: "G", Value: 1},
	{Name: "TV-G", Value: 1},
	{Name: "PG", Value: 5},
	{Name: "TV-PG", Value: 5},
	{Name: "PG-13", Value: 7},
	{Name: "TV-14", Value: 7},
	{Name: "R", Value: 9},
	{Name: "TV-MA", Value: 9},
	{Name: "NC-17", Value: 10},
}

var localizationOptions = []LocalizationOption{
	{Name: "English", Value: "en-US"},
}
