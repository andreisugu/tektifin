package probe

import (
	"regexp"
	"strings"

	"github.com/andreisugu/tektifin/internal/store"
)

func parseMKVChapters(buf []byte) []store.Chapter {
	var out []store.Chapter
	pos := 0
	for pos < len(buf) {
		id, il := readEBMLID(buf[pos:])
		if il == 0 {
			break
		}
		sz, sl := readEBMLSize(buf[pos+il:])
		if sl == 0 || sz < 0 {
			break
		}
		start := pos + il + sl
		end := start + int(sz)
		if end > len(buf) {
			break
		}
		if id == ebmlIDEditionEntry {
			parseEditionEntry(buf[start:end], &out)
			if len(out) > 0 {
				break // Use first primary edition
			}
		}
		pos = end
	}
	return out
}

func parseEditionEntry(buf []byte, out *[]store.Chapter) {
	pos := 0
	for pos < len(buf) {
		id, il := readEBMLID(buf[pos:])
		if il == 0 {
			break
		}
		sz, sl := readEBMLSize(buf[pos+il:])
		if sl == 0 || sz < 0 {
			break
		}
		start := pos + il + sl
		end := start + int(sz)
		if end > len(buf) {
			break
		}
		if id == ebmlIDChapterAtom {
			if ch, ok := parseChapterAtom(buf[start:end]); ok {
				*out = append(*out, ch)
			}
		}
		pos = end
	}
}

func parseChapterAtom(buf []byte) (store.Chapter, bool) {
	var ch store.Chapter
	var hasStart bool
	pos := 0
	for pos < len(buf) {
		id, il := readEBMLID(buf[pos:])
		if il == 0 {
			break
		}
		sz, sl := readEBMLSize(buf[pos+il:])
		if sl == 0 || sz < 0 {
			break
		}
		start := pos + il + sl
		end := start + int(sz)
		if end > len(buf) {
			break
		}
		val := buf[start:end]
		switch id {
		case ebmlIDChapTimeStart:
			// ChapterTimeStart is in nanoseconds; Jellyfin tick = 100ns
			ch.StartTicks = int64(readUintBE(val) / 100)
			hasStart = true
		case ebmlIDChapTimeEnd:
			ch.EndTicks = int64(readUintBE(val) / 100)
		case ebmlIDChapDisplay:
			if ch.Name == "" {
				ch.Name = parseChapterDisplay(val)
			}
		}
		pos = end
	}
	if !hasStart {
		return store.Chapter{}, false
	}
	return ch, true
}

func parseChapterDisplay(buf []byte) string {
	pos := 0
	for pos < len(buf) {
		id, il := readEBMLID(buf[pos:])
		if il == 0 {
			break
		}
		sz, sl := readEBMLSize(buf[pos+il:])
		if sl == 0 || sz < 0 {
			break
		}
		start := pos + il + sl
		end := start + int(sz)
		if end > len(buf) {
			break
		}
		if id == ebmlIDChapString {
			return strings.TrimSpace(strings.TrimRight(string(buf[start:end]), "\x00"))
		}
		pos = end
	}
	return ""
}

var (
	reSegIntro   = regexp.MustCompile(`(?i)^(?:op|opening(?:\s+credits|\s+theme|\s+song)?|intro|theme\s*song|title\s*sequence|main\s*title)\b`)
	reSegOutro   = regexp.MustCompile(`(?i)^(?:ed|ending(?:\s+credits|\s+theme|\s+song)?|outro|end\s*credits|credits|closing)\b`)
	reSegRecap   = regexp.MustCompile(`(?i)^(?:recap|previously(?:\s+on)?)\b`)
	reSegPreview = regexp.MustCompile(`(?i)^(?:preview|next\s*(?:episode|time)|teaser)\b`)
)

// ClassifyChapterSegments extracts Jellyfin 10.10 Intro/Outro/Recap/Preview MediaSegments from MKV chapters.
func ClassifyChapterSegments(chapters []store.Chapter, runtimeTicks int64) []store.MediaSegment {
	if len(chapters) == 0 {
		return nil
	}
	var segs []store.MediaSegment
	for i, ch := range chapters {
		name := strings.TrimSpace(ch.Name)
		if name == "" {
			continue
		}
		segType := ""
		switch {
		case reSegIntro.MatchString(name):
			segType = "Intro"
		case reSegOutro.MatchString(name):
			segType = "Outro"
		case reSegRecap.MatchString(name):
			segType = "Recap"
		case reSegPreview.MatchString(name):
			segType = "Preview"
		}
		if segType == "" {
			continue
		}
		endTicks := ch.EndTicks
		if endTicks <= ch.StartTicks {
			if i+1 < len(chapters) && chapters[i+1].StartTicks > ch.StartTicks {
				endTicks = chapters[i+1].StartTicks
			} else if runtimeTicks > ch.StartTicks {
				endTicks = runtimeTicks
			}
		}
		durSec := (endTicks - ch.StartTicks) / 10_000_000
		// Sanity guard: skip chapters must be between 10s and 5min (avoids misclassifying whole episodes)
		if durSec < 10 || durSec > 300 {
			continue
		}
		segs = append(segs, store.MediaSegment{
			Type:       segType,
			StartTicks: ch.StartTicks,
			EndTicks:   endTicks,
			Source:     "mkv",
		})
	}
	return segs
}
