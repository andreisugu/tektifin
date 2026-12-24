package probe

import (
	"fmt"
	"path"
	"regexp"
	"strconv"
	"strings"

	"github.com/andreisugu/tektifin/internal/store"
)

var (
	videoExts = map[string]bool{
		".mkv": true, ".mp4": true, ".webm": true, ".m4v": true, ".mov": true, ".avi": true, ".ts": true,
	}
	subExts = map[string]string{
		".srt": "subrip",
		".vtt": "vtt",
		".ass": "ass",
		".ssa": "ass",
	}

	reSeasonDir  = regexp.MustCompile(`(?i)^(?:season|s)\s*0*(\d+)$`)
	reSpecialDir = regexp.MustCompile(`(?i)^(?:specials|ova|extras)$`)
	reSxExRange  = regexp.MustCompile(`(?i)\bS(\d{1,2})\s*E(\d{1,4})(?:\s*[-–]\s*E?(\d{1,4}))?`)
	reNxNN       = regexp.MustCompile(`(?i)\b(\d{1,2})x(\d{1,4})\b`)
	reEpDash     = regexp.MustCompile(`(?i)(?:\s-\s+|\bEp(?:isode)?\.?\s*|\bE)(\d{1,4})(?:\s*v\d)?(?:\s|\[|\(|$)`)
	reYearParen  = regexp.MustCompile(`^(.+?)\s*\((\d{4})\)\s*$`)
	reYearInline = regexp.MustCompile(`(?i)^(.+?)[\s._-]+((?:19|20)\d{2})\b`)
	reQualityTag = regexp.MustCompile(`(?i)\s*(?:(?:\[[^\]]*\]|\([^)]*\))|\b(?:bluray|bdrip|brrip|web[-.]?dl|webrip|hdtv|dvdrip|remux|extended|directors?\.?cut|2160p|1080p|720p|480p|x264|x265|h\.?264|h\.?265|hevc|av1|10bit|aac|dts|flac|opus)\b).*$`)
)

// IsVideoFile returns true if filename has a supported video extension.
func IsVideoFile(name string) bool {
	return videoExts[strings.ToLower(path.Ext(name))]
}

// SubtitleCodec returns the Jellyfin subtitle codec if filename is a sidecar subtitle.
func SubtitleCodec(name string) (string, bool) {
	c, ok := subExts[strings.ToLower(path.Ext(name))]
	return c, ok
}

// ParseSeasonFolder extracts a season number from a folder name ("Season 02" -> 2, "Specials" -> 0).
func ParseSeasonFolder(name string) (int, bool) {
	name = strings.TrimSpace(name)
	if reSpecialDir.MatchString(name) {
		return 0, true
	}
	if m := reSeasonDir.FindStringSubmatch(name); m != nil {
		n, err := strconv.Atoi(m[1])
		if err == nil {
			return n, true
		}
	}
	return 0, false
}

// EpisodeInfo holds parsed season/episode numbers and cleaned episode title.
type EpisodeInfo struct {
	Season     int
	Episode    int
	EpisodeEnd int
	Title      string
}

// ParseEpisodeFilename parses SxxExx (including multi-episode S03E23-E24), 1x05, and anime numbering.
func ParseEpisodeFilename(filename string, fallbackSeason int) EpisodeInfo {
	stem := strings.TrimSuffix(filename, path.Ext(filename))
	info := EpisodeInfo{Season: fallbackSeason}

	if m := reSxExRange.FindStringSubmatchIndex(stem); m != nil {
		s, _ := strconv.Atoi(stem[m[2]:m[3]])
		e, _ := strconv.Atoi(stem[m[4]:m[5]])
		info.Season = s
		info.Episode = e
		if m[6] >= 0 && m[7] >= 0 {
			info.EpisodeEnd, _ = strconv.Atoi(stem[m[6]:m[7]])
		}
		after := strings.TrimSpace(stem[m[1]:])
		info.Title = cleanEpisodeTitle(after)
	} else if m := reNxNN.FindStringSubmatchIndex(stem); m != nil {
		s, _ := strconv.Atoi(stem[m[2]:m[3]])
		e, _ := strconv.Atoi(stem[m[4]:m[5]])
		info.Season = s
		info.Episode = e
		info.Title = cleanEpisodeTitle(stem[m[1]:])
	} else if m := reEpDash.FindStringSubmatchIndex(stem); m != nil {
		e, _ := strconv.Atoi(stem[m[2]:m[3]])
		if info.Season <= 0 {
			info.Season = 1
		}
		info.Episode = e
		info.Title = cleanEpisodeTitle(stem[m[1]:])
	}

	if info.Title == "" {
		if info.Episode > 0 {
			info.Title = fmt.Sprintf("Episode %d", info.Episode)
		} else {
			info.Title = cleanEpisodeTitle(stem)
		}
	}
	return info
}

func cleanEpisodeTitle(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.TrimLeft(s, "-–—:. ")
	s = reQualityTag.ReplaceAllString(s, "")
	s = strings.TrimSpace(s)
	s = strings.TrimRight(s, "-–—_. ")
	// Collapse multiple spaces
	s = strings.Join(strings.Fields(s), " ")
	return s
}

// ParseMovieTitleYear parses "Harry Potter and the Philosopher's Stone (2001)" or filename into (title, year).
func ParseMovieTitleYear(name string) (string, int) {
	name = strings.TrimSpace(strings.TrimSuffix(name, path.Ext(name)))
	if m := reYearParen.FindStringSubmatch(name); m != nil {
		y, _ := strconv.Atoi(m[2])
		return strings.TrimSpace(m[1]), y
	}
	if m := reYearInline.FindStringSubmatch(name); m != nil {
		y, _ := strconv.Atoi(m[2])
		title := strings.ReplaceAll(m[1], ".", " ")
		title = strings.ReplaceAll(title, "_", " ")
		return strings.Join(strings.Fields(title), " "), y
	}
	title := reQualityTag.ReplaceAllString(name, "")
	title = strings.ReplaceAll(title, ".", " ")
	title = strings.ReplaceAll(title, "_", " ")
	return strings.Join(strings.Fields(title), " "), 0
}

// ParseSidecarSubtitle matches a subtitle filename against a video stem and returns its MediaStream.
// E.g. videoStem="Show - S01E01", subName="Show - S01E01.eng.forced.srt" -> matched=true, lang="eng", forced=true.
func ParseSidecarSubtitle(videoStem, subName, subRelPath string, streamIndex int) (store.MediaStream, bool) {
	codec, ok := SubtitleCodec(subName)
	if !ok {
		return store.MediaStream{}, false
	}
	subStem := strings.TrimSuffix(subName, path.Ext(subName))
	if !strings.EqualFold(subStem, videoStem) &&
		!(len(subStem) > len(videoStem) && strings.EqualFold(subStem[:len(videoStem)], videoStem) && (subStem[len(videoStem)] == '.' || subStem[len(videoStem)] == '_' || subStem[len(videoStem)] == '-')) {
		return store.MediaStream{}, false
	}

	suffix := ""
	if len(subStem) > len(videoStem) {
		suffix = strings.TrimLeft(subStem[len(videoStem):], "._-")
	}
	ms := store.MediaStream{
		StreamIndex:     streamIndex,
		StreamType:      "Subtitle",
		Codec:           codec,
		Language:        "und",
		IsExternal:      true,
		ExternalRelPath: subRelPath,
	}
	for _, tok := range strings.FieldsFunc(strings.ToLower(suffix), func(r rune) bool { return r == '.' || r == '_' || r == '-' || r == ' ' }) {
		switch tok {
		case "forced":
			ms.IsForced = true
		case "default":
			ms.IsDefault = true
		case "sdh", "hi":
			// Official 10.10.7 maps the .sdh. and .hi. filename tokens to
			// IsHearingImpaired=true (P1-P3 probe capture: ".eng.sdh.srt"
			// -> true, DisplayTitle "English - Hearing Impaired - SUBRIP -
			// External"). Persist the flag; the title token is kept as
			// today so existing DisplayTitle shapes do not change.
			ms.HearingImpaired = true
			ms.Title = strings.ToUpper(tok)
		case "cc":
			// .cc. is deliberately NOT mapped to HearingImpaired: the
			// official captures prove only .sdh./.hi. (P1-P3 probe), so
			// .cc. stays a title token exactly as before.
			ms.Title = strings.ToUpper(tok)
		default:
			if l := normalizeLang(tok); l != "" && len(tok) <= 5 {
				ms.Language = l
			}
		}
	}
	ms.DisplayTitle = BuildDisplayTitle(&ms)
	return ms, true
}

// ParseMovieFolderSubtitle parses a subtitle file located inside a movie folder's
// Subs/ or Subtitles/ directory (e.g. "English.eng.srt", "English [SDH].eng.srt",
// "English [Forced].eng.srt", "Spanish.spa.srt") where filenames do not repeat
// the movie's video stem.
func ParseMovieFolderSubtitle(subName, subRelPath string, streamIndex int) (store.MediaStream, bool) {
	codec, ok := SubtitleCodec(subName)
	if !ok {
		return store.MediaStream{}, false
	}
	subStem := strings.TrimSuffix(subName, path.Ext(subName))
	ms := store.MediaStream{
		StreamIndex:     streamIndex,
		StreamType:      "Subtitle",
		Codec:           codec,
		Language:        "und",
		IsExternal:      true,
		ExternalRelPath: subRelPath,
	}
	for _, tok := range strings.FieldsFunc(strings.ToLower(subStem), func(r rune) bool {
		return r == '.' || r == '_' || r == '-' || r == ' ' || r == '[' || r == ']' || r == '(' || r == ')'
	}) {
		switch tok {
		case "forced":
			ms.IsForced = true
		case "default":
			ms.IsDefault = true
		case "sdh", "hi":
			ms.HearingImpaired = true
			ms.Title = strings.ToUpper(tok)
		case "cc":
			ms.Title = strings.ToUpper(tok)
		default:
			if l := normalizeLang(tok); l != "" && len(tok) <= 5 {
				ms.Language = l
			}
		}
	}
	ms.DisplayTitle = BuildDisplayTitle(&ms)
	return ms, true
}

// BuildDisplayTitle constructs a clean Jellyfin-style stream DisplayTitle (e.g. "1080p HEVC", "Japanese - AAC - 2.0", "English - ASS").
func BuildDisplayTitle(ms *store.MediaStream) string {
	codec := strings.ToUpper(ms.Codec)
	switch ms.StreamType {
	case "Video":
		res := resolutionLabel(ms.Height, ms.Width)
		parts := []string{}
		if res != "" {
			parts = append(parts, res)
		}
		if codec != "" {
			parts = append(parts, codec)
		}
		if ms.VideoRangeType != "" && ms.VideoRangeType != "SDR" {
			parts = append(parts, ms.VideoRangeType)
		}
		if ms.BitDepth >= 10 {
			parts = append(parts, fmt.Sprintf("%d-bit", ms.BitDepth))
		}
		if len(parts) == 0 {
			return "Video"
		}
		return strings.Join(parts, " ")
	case "Audio":
		parts := []string{}
		if ms.Title != "" {
			parts = append(parts, ms.Title)
		} else if ln := langDisplayName(ms.Language); ln != "" {
			parts = append(parts, ln)
		}
		if codec != "" {
			parts = append(parts, codec)
		}
		if ch := channelLabel(ms.Channels); ch != "" {
			parts = append(parts, ch)
		}
		if len(parts) == 0 {
			return "Audio"
		}
		return strings.Join(parts, " - ")
	case "Subtitle":
		parts := []string{}
		if ln := langDisplayName(ms.Language); ln != "" {
			parts = append(parts, ln)
		}
		if ms.Title != "" && !strings.EqualFold(ms.Title, langDisplayName(ms.Language)) {
			parts = append(parts, ms.Title)
		}
		if codec != "" {
			parts = append(parts, codec)
		}
		if ms.IsForced {
			parts = append(parts, "Forced")
		}
		if ms.IsExternal {
			parts = append(parts, "External")
		}
		if len(parts) == 0 {
			return "Subtitle"
		}
		return strings.Join(parts, " - ")
	}
	return codec
}

func resolutionLabel(h, w int) string {
	switch {
	case h >= 2000 || w >= 3800:
		return "4K"
	case h >= 1000 || w >= 1800:
		return "1080p"
	case h >= 680 || w >= 1200:
		return "720p"
	case h >= 440:
		return "480p"
	case h > 0:
		return fmt.Sprintf("%dp", h)
	default:
		return ""
	}
}

func channelLabel(ch int) string {
	switch ch {
	case 1:
		return "Mono"
	case 2:
		return "Stereo"
	case 6:
		return "5.1"
	case 8:
		return "7.1"
	default:
		if ch > 0 {
			return fmt.Sprintf("%dch", ch)
		}
		return ""
	}
}

func normalizeLang(code string) string {
	code = strings.ToLower(strings.TrimSpace(code))
	if idx := strings.IndexAny(code, "-_"); idx > 0 {
		code = code[:idx]
	}
	switch code {
	case "en", "eng":
		return "eng"
	case "ja", "jp", "jpn":
		return "jpn"
	case "ro", "ron", "rum":
		return "ron"
	case "es", "spa":
		return "spa"
	case "fr", "fra", "fre":
		return "fra"
	case "de", "deu", "ger":
		return "deu"
	case "it", "ita":
		return "ita"
	case "pt", "por":
		return "por"
	case "zh", "zho", "chi":
		return "zho"
	case "ko", "kor":
		return "kor"
	case "ru", "rus":
		return "rus"
	case "und", "":
		return "und"
	default:
		return code
	}
}

func langDisplayName(code string) string {
	switch normalizeLang(code) {
	case "eng":
		return "English"
	case "jpn":
		return "Japanese"
	case "ron":
		return "Romanian"
	case "spa":
		return "Spanish"
	case "fra":
		return "French"
	case "deu":
		return "German"
	case "ita":
		return "Italian"
	case "por":
		return "Portuguese"
	case "zho":
		return "Chinese"
	case "kor":
		return "Korean"
	case "rus":
		return "Russian"
	case "und", "":
		return "Unknown"
	default:
		return strings.ToUpper(code)
	}
}
