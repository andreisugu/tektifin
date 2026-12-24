package jellyfin

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/andreisugu/tektifin/internal/metadata"
	"github.com/andreisugu/tektifin/internal/probe"
	"github.com/andreisugu/tektifin/internal/store"
	"github.com/andreisugu/tektifin/internal/subtitles"
)

const maxPlaybackInfoBodyP17Bytes = 16 * 1024

// playbackInfoBodyP17 mirrors the scalar PlaybackInfoDto contract. Fields not
// used by the direct-play server are still decoded so wrong JSON types are
// rejected instead of being silently ignored. Body UserId is a targeting
// fallback only when the query has no userId; the query remains authoritative.
type playbackInfoBodyP17 struct {
	AllowAudioStreamCopy                *bool          `json:"AllowAudioStreamCopy"`
	AllowVideoStreamCopy                *bool          `json:"AllowVideoStreamCopy"`
	AlwaysBurnInSubtitleWhenTranscoding *bool          `json:"AlwaysBurnInSubtitleWhenTranscoding"`
	AudioStreamIndex                    *int           `json:"AudioStreamIndex"`
	AutoOpenLiveStream                  *bool          `json:"AutoOpenLiveStream"`
	DeviceProfile                       map[string]any `json:"DeviceProfile"`
	EnableDirectPlay                    *bool          `json:"EnableDirectPlay"`
	EnableDirectStream                  *bool          `json:"EnableDirectStream"`
	EnableTranscoding                   *bool          `json:"EnableTranscoding"`
	LiveStreamID                        string         `json:"LiveStreamId"`
	MaxAudioChannels                    *int           `json:"MaxAudioChannels"`
	MaxStreamingBitrate                 *int           `json:"MaxStreamingBitrate"`
	MediaSourceID                       string         `json:"MediaSourceId"`
	StartTimeTicks                      *int64         `json:"StartTimeTicks"`
	SubtitleStreamIndex                 *int           `json:"SubtitleStreamIndex"`
	UserID                              string         `json:"UserId"`
}

func decodePlaybackInfoBodyP17(r *http.Request) (playbackInfoBodyP17, error) {
	var body playbackInfoBodyP17
	if r.Method != http.MethodPost {
		return body, nil
	}
	raw, err := readP17BoundedBody(r, maxPlaybackInfoBodyP17Bytes)
	if err != nil {
		return body, err
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return body, nil
	}
	if err := json.Unmarshal(trimmed, &body); err != nil {
		return body, err
	}
	return body, nil
}

func (h *Handler) handlePlaybackInfo(w http.ResponseWriter, r *http.Request, itemID string) {
	body, err := decodePlaybackInfoBodyP17(r)
	if err != nil {
		writeWireRequestValidationProblem(w)
		return
	}
	bodyTargetID := body.UserID
	if queryAny(r.URL.Query(), "userId", "UserId") != "" {
		bodyTargetID = ""
	}
	u, ok := h.resolveUserDataTargetP17(w, r, bodyTargetID)
	if !ok {
		return
	}
	it, err := h.store.GetItem(itemID, u.ID, true)
	if err != nil {
		writeWireNotFoundProblem(w)
		return
	}
	if !h.canAccessItem(u, it) {
		writeWireNotFoundProblem(w)
		return
	}
	var sp *store.SeriesPref
	if it.SeriesID != "" {
		sp, _ = h.store.GetSeriesPref(u.ID, it.SeriesID)
	}
	sources := buildMediaSources(it, u, sp)
	applySourceOverrides(r, sources, body)
	writeJSON(w, http.StatusOK, PlaybackInfoResponse{
		MediaSources:  sources,
		PlaySessionId: store.NewRandomID(),
	})
}

// applySourceOverrides honors the MediaSourceId / AudioStreamIndex /
// SubtitleStreamIndex a client sends when it starts or resumes playback.
func applySourceOverrides(r *http.Request, sources []MediaSourceInfo, body playbackInfoBodyP17) {
	q := r.URL.Query()
	mediaSourceID := store.NormalizeID(body.MediaSourceID)
	if mediaSourceID == "" {
		mediaSourceID = store.NormalizeID(queryAny(q, "mediaSourceId", "MediaSourceId"))
	}
	audioIndex := body.AudioStreamIndex
	if audioIndex == nil {
		if n, err := strconv.Atoi(queryAny(q, "audioStreamIndex", "AudioStreamIndex")); err == nil {
			audioIndex = &n
		}
	}
	subtitleIndex := body.SubtitleStreamIndex
	if subtitleIndex == nil {
		if n, err := strconv.Atoi(queryAny(q, "subtitleStreamIndex", "SubtitleStreamIndex")); err == nil {
			subtitleIndex = &n
		}
	}
	if mediaSourceID != "" {
		for i := range sources {
			if sources[i].Id != mediaSourceID || i == 0 {
				continue
			}
			chosen := sources[i]
			copy(sources[1:i+1], sources[0:i])
			sources[0] = chosen
			break
		}
	}
	for i := range sources {
		if mediaSourceID != "" && sources[i].Id != mediaSourceID {
			continue
		}
		if audioIndex != nil {
			sources[i].DefaultAudioStreamIndex = audioIndex
		}
		if subtitleIndex != nil {
			if *subtitleIndex < 0 {
				sources[i].DefaultSubtitleStreamIndex = nil
			} else {
				sources[i].DefaultSubtitleStreamIndex = subtitleIndex
			}
		}
	}
}

// handleMediaSegments returns MKV chapter Intro/Outro/Recap segments or lazily fetches & caches AniSkip once!
func (h *Handler) handleMediaSegments(w http.ResponseWriter, r *http.Request, itemID string) {
	u := currentUser(r)
	it, err := h.store.GetItem(itemID, u.ID, false)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"Items": []any{}, "TotalRecordCount": 0, "StartIndex": 0})
		return
	}
	if !h.canAccessItem(u, it) {
		writeWireException(w, wireExceptionSecurity)
		return
	}
	segs := it.Segments

	// Lazy on-demand AniSkip fallback for Anime episodes lacking embedded MKV chapter Intro/Outro segments
	if len(segs) == 0 && !it.SegmentsFetched && it.Kind == "Episode" && it.SeriesID != "" && h.fetcher != nil {
		if ser, err := h.store.GetItem(it.SeriesID, "", false); err == nil {
			if malID := metadata.ParseMALID(ser.ProviderIDs); malID != "" {
				ctx, cancel := context.WithTimeout(r.Context(), 6*time.Second)
				fetched, ferr := h.fetcher.FetchAniSkip(ctx, malID, it.EpisodeNum, it.RuntimeTicks)
				cancel()
				if ferr == nil {
					segs = fetched
					_ = h.store.UpdateItemSegments(it.ID, segs, true)
				}
			} else {
				_ = h.store.UpdateItemSegments(it.ID, nil, true)
			}
		}
	}

	dtos := make([]MediaSegmentDto, 0, len(segs))
	for i, s := range segs {
		dtos = append(dtos, MediaSegmentDto{
			Id:         store.DeterministicID(fmt.Sprintf("seg:%s:%d:%s", it.ID, i, s.Type)),
			ItemId:     it.ID,
			Type:       s.Type,
			StartTicks: s.StartTicks,
			EndTicks:   s.EndTicks,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"Items":            dtos,
		"TotalRecordCount": len(dtos),
		"StartIndex":       0,
	})
}

func (h *Handler) handleVideoStream(w http.ResponseWriter, r *http.Request, itemID string) {
	u := currentUser(r)
	it, err := h.store.GetItem(itemID, u.ID, false)
	if err != nil || it.RelPath == "" {
		writeWireException(w, wireExceptionResourceNotFound)
		return
	}
	if !h.canAccessItem(u, it) {
		writeWireException(w, wireExceptionSecurity)
		return
	}

	relPath := it.RelPath
	container := it.Container
	// Multi-version support: honor ?mediaSourceId=<versionID>
	if msID := store.NormalizeID(queryAny(r.URL.Query(), "mediaSourceId", "MediaSourceId")); msID != "" && msID != it.ID {
		for _, v := range it.Versions {
			if v.ID == msID && v.RelPath != "" {
				relPath = v.RelPath
				container = v.Container
				break
			}
		}
	}

	mode := h.resolveStreamMode(r, u)
	if mode == "redirect" && h.dav.CanSignStream() {
		baseURL := h.cfg.StreamBaseURL
		if h.shouldUseLANRedirect(r, u) {
			if lan := h.cfg.GetLANStreamBaseURL(); lan != "" {
				baseURL = lan
			}
		}
		signedURL, err := h.dav.SignStreamURLWithBase(baseURL, relPath, time.Now().UTC())
		if err == nil {
			w.Header().Set("Location", signedURL)
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(http.StatusFound)
			return
		}
	}

	// Mode B: Zero-buffer streaming HTTP Range proxy directly from the WebDAV backend
	ct := mimeForContainer(container)
	_ = h.dav.ProxyStream(w, r, relPath, ct)
}

// handleDirectUrl returns a signed read-only stream URL + proxy fallback for the Web UI
// (browser MKV demuxer, direct CORS playback, and 1-click mpv/VLC/IINA/.m3u launchers).
func (h *Handler) handleDirectUrl(w http.ResponseWriter, r *http.Request, itemID string) {
	u := currentUser(r)
	sess := currentSession(r)
	it, err := h.store.GetItem(itemID, u.ID, false)
	if err != nil || it.RelPath == "" {
		writeWireException(w, wireExceptionResourceNotFound)
		return
	}
	if !h.canAccessItem(u, it) {
		writeWireException(w, wireExceptionSecurity)
		return
	}

	relPath := it.RelPath
	container := it.Container
	sizeBytes := it.SizeBytes
	sourceID := it.ID
	if msID := store.NormalizeID(queryAny(r.URL.Query(), "mediaSourceId", "MediaSourceId")); msID != "" && msID != it.ID {
		for _, v := range it.Versions {
			if v.ID == msID && v.RelPath != "" {
				relPath = v.RelPath
				container = v.Container
				sizeBytes = v.SizeBytes
				sourceID = v.ID
				break
			}
		}
	}

	now := time.Now().UTC()
	var directURL, lanURL string
	if h.dav.CanSignStream() {
		base := h.cfg.StreamBaseURL
		if h.shouldUseLANRedirect(r, u) {
			if lan := h.cfg.GetLANStreamBaseURL(); lan != "" {
				base = lan
			}
		}
		directURL, _ = h.dav.SignStreamURLWithBase(base, relPath, now)
		if lan := h.cfg.GetLANStreamBaseURL(); lan != "" {
			lanURL, _ = h.dav.SignStreamURLWithBase(lan, relPath, now)
		}
	}
	proxyURL := fmt.Sprintf("/Videos/%s/stream?Static=true&mode=proxy&mediaSourceId=%s&ApiKey=%s", it.ID, sourceID, sess.Token)
	writeJSON(w, http.StatusOK, map[string]any{
		"direct_url": directURL,
		"lan_url":    lanURL,
		"proxy_url":  proxyURL,
		"filename":   path.Base(relPath),
		"container":  container,
		"size_bytes": sizeBytes,
		"source_id":  sourceID,
	})
}

func (h *Handler) shouldUseLANRedirect(r *http.Request, u *store.User) bool {
	if q := r.URL.Query().Get("lan"); q == "1" || strings.EqualFold(q, "true") {
		return true
	}
	if u != nil && u.LANRedirect {
		return true
	}
	// Auto-detect clients connecting from a configured home subnet (lan_cidrs).
	// Forwarded headers are only believed when the peer is a trusted proxy.
	return h.onLAN(r)
}

// isSubtitleRoute matches every subtitle stream URL shape Jellyfin clients emit:
//
//	/Videos/{itemId}/{mediaSourceId}/Subtitles/{index}/Stream.{ext}          6 segments
//	/Videos/{itemId}/{mediaSourceId}/Subtitles/{index}/{token}/Stream.{ext}  7 segments
//	/Videos/{itemId}/Subtitles/{index}/Stream.{ext}                          5 segments
func isSubtitleRoute(lowSegs []string) bool {
	if len(lowSegs) < 5 || lowSegs[0] != "videos" {
		return false
	}
	if !strings.Contains(lowSegs[len(lowSegs)-1], ".") {
		return false
	}
	return (len(lowSegs) >= 6 && lowSegs[3] == "subtitles") || lowSegs[2] == "subtitles"
}

// subtitleRouteParts splits a matched subtitle route. Without a mediaSourceId
// segment the item id doubles as the source id.
func subtitleRouteParts(segs, lowSegs []string) (itemID, sourceID, index, ext string) {
	itemID, sourceID = segs[1], segs[1]
	indexPos := 3
	if len(lowSegs) >= 6 && lowSegs[3] == "subtitles" {
		sourceID = segs[2]
		indexPos = 4
	}
	index = segs[indexPos]
	last := lowSegs[len(lowSegs)-1]
	if dot := strings.LastIndex(last, "."); dot != -1 {
		ext = last[dot+1:]
	}
	return itemID, sourceID, index, ext
}

func (h *Handler) handleSubtitleStream(w http.ResponseWriter, r *http.Request, itemID, sourceID, idxStr, ext string) {
	u := currentUser(r)
	idx, err := strconv.Atoi(idxStr)
	if err != nil {
		writeWireException(w, wireExceptionArgument)
		return
	}
	userID := ""
	if u != nil {
		userID = u.ID
	}
	it, err := h.store.GetItem(itemID, userID, false)
	if err != nil {
		writeWireException(w, wireExceptionResourceNotFound)
		return
	}
	if u != nil && !h.canAccessItem(u, it) {
		writeWireException(w, wireExceptionSecurity)
		return
	}
	streams, err := h.store.GetMediaStreams(itemID)
	if err != nil {
		writeWireException(w, wireExceptionResourceNotFound)
		return
	}
	// Check grouped multi-version streams if sourceID matches an alternate version
	normSrc := store.NormalizeID(sourceID)
	if normSrc != "" && normSrc != store.NormalizeID(itemID) {
		for _, v := range it.Versions {
			if v.ID == normSrc {
				streams = v.Streams
				break
			}
		}
	}
	for _, s := range streams {
		if s.StreamIndex != idx || !s.IsExternal || s.ExternalRelPath == "" {
			continue
		}
		// Browsers only accept WebVTT: convert SubRip sidecars on the fly.
		if strings.EqualFold(ext, "vtt") && strings.HasSuffix(strings.ToLower(s.ExternalRelPath), ".srt") {
			raw, readErr := h.dav.ReadSmallFile(r.Context(), s.ExternalRelPath, 4*1024*1024)
			if readErr != nil {
				writeWireStatus(w, http.StatusBadGateway)
				return
			}
			w.Header().Set("Content-Type", "text/vtt; charset=utf-8")
			w.Header().Set("Cache-Control", "public, max-age=3600")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(srtToWebVTT(raw))
			return
		}
		ct := subtitleMime(ext, s.ExternalRelPath)
		_ = h.dav.ProxyStream(w, r, s.ExternalRelPath, ct)
		return
	}
	writeWireException(w, wireExceptionResourceNotFound)
}

// srtToWebVTT converts SubRip cues into valid WebVTT: BOM stripped, line endings
// normalized, WEBVTT header prepended and comma decimals switched to dots.
func srtToWebVTT(raw []byte) []byte {
	raw = bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
	body := strings.ReplaceAll(string(raw), "\r\n", "\n")
	body = strings.ReplaceAll(body, "\r", "\n")
	body = strings.TrimRight(body, "\n")
	var b strings.Builder
	b.Grow(len(body) + 16)
	b.WriteString("WEBVTT\n\n")
	for _, line := range strings.Split(body, "\n") {
		if strings.Contains(line, "-->") {
			line = strings.ReplaceAll(line, ",", ".")
		}
		b.WriteString(line)
		b.WriteByte('\n')
	}
	return []byte(b.String())
}

// handleRemoteSubtitleSearch implements GET /Items/{id}/RemoteSearch/Subtitles/{language} (keyless OpenSubtitles v3).
func (h *Handler) handleRemoteSubtitleSearch(w http.ResponseWriter, r *http.Request, itemID, lang string) {
	if h.subs == nil {
		writeJSON(w, http.StatusOK, []RemoteSubtitleInfo{})
		return
	}
	it, err := h.store.GetItem(itemID, "", false)
	if err != nil {
		writeWireException(w, wireExceptionResourceNotFound)
		return
	}
	// Remote search spends outbound requests and echoes the item's provider ids
	// and title back, so it is scoped like any other item read.
	if u := currentUser(r); !h.canAccessItem(u, it) {
		writeWireException(w, wireExceptionSecurity)
		return
	}
	imdb := it.ProviderIDs["Imdb"]
	season, ep := 0, 0
	if it.Kind == "Episode" && it.SeriesID != "" {
		season, ep = it.SeasonNum, it.EpisodeNum
		if imdb == "" {
			if ser, err := h.store.GetItem(it.SeriesID, "", false); err == nil {
				imdb = ser.ProviderIDs["Imdb"]
			}
		}
	}
	if imdb == "" {
		writeJSON(w, http.StatusOK, []RemoteSubtitleInfo{})
		return
	}
	results, err := h.subs.Search(r.Context(), imdb, season, ep, lang)
	if err != nil {
		writeJSON(w, http.StatusOK, []RemoteSubtitleInfo{})
		return
	}
	out := make([]RemoteSubtitleInfo, 0, len(results))
	for i, sr := range results {
		name := fmt.Sprintf("OpenSubtitles #%d (%s)", i+1, strings.ToUpper(sr.Lang))
		if sr.Encoding != "" {
			name += " [" + sr.Encoding + "]"
		}
		out = append(out, RemoteSubtitleInfo{
			ThreeLetterISOLanguageName: sr.Lang,
			Id:                         sr.Token,
			ProviderName:               "OpenSubtitles (Keyless)",
			Name:                       name,
			Format:                     "srt",
			IsHashMatch:                false,
		})
	}
	writeJSON(w, http.StatusOK, out)
}

// handleRemoteSubtitleDownload implements POST /Items/{id}/RemoteSearch/Subtitles/{subtitleId}:
// downloads .srt, writes it next to the video on the WebDAV share via PUT, and registers it as an external MediaStream!
func (h *Handler) handleRemoteSubtitleDownload(w http.ResponseWriter, r *http.Request, itemID, subToken string) {
	if h.subs == nil {
		writeWireStatus(w, http.StatusNotImplemented)
		return
	}
	it, err := h.store.GetItem(itemID, "", false)
	if err != nil || it.RelPath == "" {
		writeWireException(w, wireExceptionResourceNotFound)
		return
	}
	// The download writes a file into the item's folder on the media share, so an
	// unrestricted caller must not reach it through a shared item id.
	if u := currentUser(r); !h.canAccessItem(u, it) {
		writeWireException(w, wireExceptionSecurity)
		return
	}
	lang, data, err := h.subs.DownloadToken(r.Context(), subToken)
	if err != nil || len(data) == 0 {
		writeWireStatus(w, http.StatusBadGateway)
		return
	}
	// lang becomes a filename segment: a token carrying "../../evil" would let the
	// PUT land outside the media folder.
	lang = subtitles.SanitizeLang(lang)
	dir := path.Dir(it.RelPath)
	base := path.Base(it.RelPath)
	stem := strings.TrimSuffix(base, path.Ext(base))
	subName := fmt.Sprintf("%s.%s.srt", stem, lang)
	subRelPath := path.Join(dir, subName)
	if path.Dir(subRelPath) != path.Clean(dir) {
		writeWireException(w, wireExceptionArgument)
		return
	}

	if err := h.dav.PutFile(r.Context(), subRelPath, data, "application/x-subrip; charset=utf-8"); err != nil {
		writeWireStatus(w, http.StatusBadGateway)
		return
	}

	ms := store.MediaStream{
		ItemID:          it.ID,
		StreamType:      "Subtitle",
		Codec:           "subrip",
		Language:        lang,
		IsExternal:      true,
		ExternalRelPath: subRelPath,
	}
	ms.DisplayTitle = probe.BuildDisplayTitle(&ms)
	_, _ = h.store.AppendMediaStream(it.ID, ms)
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) resolveStreamMode(r *http.Request, u *store.User) string {
	if q := strings.ToLower(r.URL.Query().Get("mode")); q == "proxy" || q == "redirect" {
		return q
	}
	mode := ""
	if u != nil && u.StreamMode != "" && u.StreamMode != "auto" {
		mode = u.StreamMode
	}
	if mode == "" {
		mode = h.cfg.GetDefaultStreamMode()
	}
	if mode == "proxy" || mode == "redirect" {
		return mode
	}
	if r.Header.Get("Origin") != "" || strings.EqualFold(r.Header.Get("Sec-Fetch-Mode"), "cors") {
		return "proxy"
	}
	if !h.dav.CanSignStream() {
		return "proxy"
	}
	return "redirect"
}

func mimeForContainer(container string) string {
	switch strings.ToLower(strings.TrimPrefix(container, ".")) {
	case "mkv":
		return "video/x-matroska"
	case "mp4", "m4v":
		return "video/mp4"
	case "webm":
		return "video/webm"
	case "mov":
		return "video/quicktime"
	case "avi":
		return "video/x-msvideo"
	case "ts":
		return "video/mp2t"
	case "mp3":
		return "audio/mpeg"
	case "flac":
		return "audio/flac"
	case "m4a", "aac":
		return "audio/mp4"
	case "ogg":
		return "audio/ogg"
	case "opus":
		return "audio/opus"
	case "wav":
		return "audio/wav"
	default:
		return "application/octet-stream"
	}
}

func subtitleMime(ext, relPath string) string {
	e := strings.ToLower(strings.TrimPrefix(ext, "."))
	if e == "" {
		e = strings.ToLower(strings.TrimPrefix(path.Ext(relPath), "."))
	}
	switch e {
	case "vtt":
		return "text/vtt; charset=utf-8"
	case "ass", "ssa":
		return "text/x-ssa; charset=utf-8"
	case "srt":
		return "application/x-subrip; charset=utf-8"
	default:
		return "text/plain; charset=utf-8"
	}
}

// --- Pre-Generated Trickplay (serving only: tektifin never runs ffmpeg) ---

// trickplayIntervalMs is Jellyfin's default thumbnail interval. A pre-generated
// tile folder cannot record its own interval without a metadata sidecar, so the
// default is assumed rather than guessed per tile.
const trickplayIntervalMs = 10000

// trickplayRootFor returns the "<dir>/<stem>.trickplay" folder Jellyfin 10.10
// writes next to a media file, or "" when the item carries no file path.
func trickplayRootFor(it *store.Item) string {
	if it == nil || it.RelPath == "" {
		return ""
	}
	stem := strings.TrimSuffix(path.Base(it.RelPath), path.Ext(it.RelPath))
	if stem == "" || stem == "." || stem == "/" {
		return ""
	}
	dir := path.Dir(it.RelPath)
	if dir == "." || dir == "/" {
		return stem + ".trickplay"
	}
	return dir + "/" + stem + ".trickplay"
}

// parseTrickplayDir decodes a tile-set folder name: either "<width> - <cols>x<rows>"
// (the Jellyfin ffmpeg layout) or a bare "<width>".
func parseTrickplayDir(name string) (int, TrickplayInfo, bool) {
	var info TrickplayInfo
	width := strings.TrimSpace(name)
	if i := strings.Index(width, " - "); i > 0 {
		spec := strings.TrimSpace(width[i+3:])
		width = strings.TrimSpace(width[:i])
		if j := strings.Index(strings.ToLower(spec), "x"); j > 0 {
			info.TileWidth, _ = strconv.Atoi(strings.TrimSpace(spec[:j]))
			info.TileHeight, _ = strconv.Atoi(strings.TrimSpace(spec[j+1:]))
		}
	}
	w, err := strconv.Atoi(width)
	if err != nil || w <= 0 {
		return 0, TrickplayInfo{}, false
	}
	info.Width = w
	info.Interval = trickplayIntervalMs
	return w, info, true
}

// isTrickplayTileName accepts only "<digits>.jpg", which also rules out every
// traversal attempt ("../secret.jpg", "0.jpg/../x").
func isTrickplayTileName(name string) bool {
	const ext = ".jpg"
	if len(name) <= len(ext) || !strings.HasSuffix(name, ext) {
		return false
	}
	for i := 0; i < len(name)-len(ext); i++ {
		if name[i] < '0' || name[i] > '9' {
			return false
		}
	}
	return true
}

// trickplayTarget resolves an item and a requested width to the storage folder
// holding its tile sheets, writing the error response itself when it cannot.
func (h *Handler) trickplayTarget(w http.ResponseWriter, r *http.Request, itemID, width string) (string, TrickplayInfo, bool) {
	u := currentUser(r)
	if h.dav == nil {
		writeWireException(w, wireExceptionResourceNotFound)
		return "", TrickplayInfo{}, false
	}
	it, err := h.store.GetItem(itemID, u.ID, false)
	if err != nil || it.RelPath == "" {
		writeWireException(w, wireExceptionResourceNotFound)
		return "", TrickplayInfo{}, false
	}
	if !h.canAccessItem(u, it) {
		writeWireException(w, wireExceptionSecurity)
		return "", TrickplayInfo{}, false
	}
	wantWidth, err := strconv.Atoi(width)
	if err != nil || wantWidth <= 0 {
		writeWireException(w, wireExceptionArgument)
		return "", TrickplayInfo{}, false
	}
	root := trickplayRootFor(it)
	entries, err := h.dav.ListDir(r.Context(), root)
	if err != nil {
		writeWireException(w, wireExceptionInternal)
		return "", TrickplayInfo{}, false
	}
	for _, e := range entries {
		if !e.IsDir {
			continue
		}
		parsed, info, ok := parseTrickplayDir(e.Name)
		if !ok || parsed != wantWidth {
			continue
		}
		dir := e.RelPath
		if dir == "" {
			dir = root + "/" + e.Name
		}
		return dir, info, true
	}
	writeWireException(w, wireExceptionResourceNotFound)
	return "", TrickplayInfo{}, false
}

// handleTrickplayTile streams one pre-generated JPEG tile sheet. Tiles never pass
// through an encoder: the exact bytes come from storage.
func (h *Handler) handleTrickplayTile(w http.ResponseWriter, r *http.Request, itemID, width, name string) {
	dir, _, ok := h.trickplayTarget(w, r, itemID, width)
	if !ok {
		return
	}
	if !isTrickplayTileName(name) {
		writeWireException(w, wireExceptionArgument)
		return
	}
	// Tile sheets are immutable once generated, so clients may cache them for a day.
	w.Header().Set("Cache-Control", "public, max-age=86400")
	// The backend writes its own status for a missing or unreadable tile.
	_ = h.dav.ProxyStream(w, r, dir+"/"+name, "image/jpeg")
}

// handleTrickplayPlaylist emits the tiny HLS-style playlist Jellyfin Web, Findroid
// and Streamyfin use to seek with trickplay thumbnails.
func (h *Handler) handleTrickplayPlaylist(w http.ResponseWriter, r *http.Request, itemID, width string) {
	dir, info, ok := h.trickplayTarget(w, r, itemID, width)
	if !ok {
		return
	}
	entries, err := h.dav.ListDir(r.Context(), dir)
	if err != nil {
		writeWireException(w, wireExceptionInternal)
		return
	}
	tiles := make([]int, 0, len(entries))
	for _, e := range entries {
		if e.IsDir || !isTrickplayTileName(e.Name) {
			continue
		}
		if n, convErr := strconv.Atoi(strings.TrimSuffix(e.Name, ".jpg")); convErr == nil {
			tiles = append(tiles, n)
		}
	}
	if len(tiles) == 0 {
		writeWireException(w, wireExceptionResourceNotFound)
		return
	}
	sort.Ints(tiles)

	// One tile sheet covers cols*rows thumbnails, each Interval apart.
	perSheet := float64(info.Interval) / 1000.0
	if info.TileWidth > 0 && info.TileHeight > 0 {
		perSheet *= float64(info.TileWidth * info.TileHeight)
	}
	if perSheet < 1 {
		perSheet = 1
	}
	var b strings.Builder
	b.WriteString("#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-PLAYLIST-TYPE:VOD\n")
	b.WriteString(fmt.Sprintf("#EXT-X-TARGETDURATION:%d\n", int(perSheet+0.5)))
	for _, n := range tiles {
		b.WriteString(fmt.Sprintf("#EXTINF:%.1f,\n%d.jpg\n", perSheet, n))
	}
	b.WriteString("#EXT-X-ENDLIST\n")

	w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, b.String())
}

// The .trickplay listing behind item detail is memoized: without the cache every
// single detail click costs a WebDAV PROPFIND, which on block-storage VMs is the
// most expensive thing a browse does.
const (
	// trickplayCacheMax bounds the memo; a bigger library simply evicts the
	// least recently written entries.
	trickplayCacheMax = 512
	// trickplayCacheTTL is how long one listing is reused before it is re-read.
	trickplayCacheTTL = 10 * time.Minute
)

// trickplayCacheEntry is one memoized listing. A nil val is a cached negative
// hit: the item has no tile sets, and that answer is reused just like a real one
// so a library without trickplay never pays a listing per click.
type trickplayCacheEntry struct {
	val     map[string]map[string]TrickplayInfo
	expires time.Time
	written time.Time
}

// trickplayCacheGet returns a live listing for itemID, or reports a miss.
func (h *Handler) trickplayCacheGet(itemID string) (map[string]map[string]TrickplayInfo, bool) {
	h.trickMu.Lock()
	defer h.trickMu.Unlock()
	e, ok := h.trickCache[itemID]
	if !ok || time.Now().After(e.expires) {
		return nil, false
	}
	return e.val, true
}

// trickplayCacheSet stores one listing, dropping expired entries first and then
// the oldest entry when the cache is still full.
func (h *Handler) trickplayCacheSet(itemID string, val map[string]map[string]TrickplayInfo) {
	now := time.Now()
	h.trickMu.Lock()
	defer h.trickMu.Unlock()
	if h.trickCache == nil {
		h.trickCache = make(map[string]trickplayCacheEntry, trickplayCacheMax)
	}
	if len(h.trickCache) >= trickplayCacheMax {
		for k, e := range h.trickCache {
			if now.After(e.expires) {
				delete(h.trickCache, k)
			}
		}
		for len(h.trickCache) >= trickplayCacheMax {
			oldestKey, oldest := "", now
			for k, e := range h.trickCache {
				if oldestKey == "" || e.written.Before(oldest) {
					oldestKey, oldest = k, e.written
				}
			}
			if oldestKey == "" {
				break
			}
			delete(h.trickCache, oldestKey)
		}
	}
	h.trickCache[itemID] = trickplayCacheEntry{val: val, expires: now.Add(trickplayCacheTTL), written: now}
}

// trickplayCacheInvalidate forgets one item so the next detail request re-reads
// its tile sets, which is what a metadata refresh changes.
func (h *Handler) trickplayCacheInvalidate(itemID string) {
	h.trickMu.Lock()
	defer h.trickMu.Unlock()
	delete(h.trickCache, itemID)
}

// trickplayInfo advertises the tile sets that already exist beside an item's file.
// It runs only from single-item detail, and the listing is memoized for
// trickplayCacheTTL, so repeated detail loads cost no storage calls at all.
func (h *Handler) trickplayInfo(ctx context.Context, it *store.Item) map[string]map[string]TrickplayInfo {
	if h.dav == nil || (it.Kind != "Movie" && it.Kind != "Episode") {
		return nil
	}
	if cached, ok := h.trickplayCacheGet(it.ID); ok {
		return cached
	}
	root := trickplayRootFor(it)
	if root == "" {
		return nil
	}
	entries, err := h.dav.ListDir(ctx, root)
	if err != nil {
		return nil
	}
	out := make(map[string]map[string]TrickplayInfo)
	for _, e := range entries {
		if !e.IsDir {
			continue
		}
		_, info, ok := parseTrickplayDir(e.Name)
		if !ok {
			continue
		}
		if out[it.ID] == nil {
			out[it.ID] = make(map[string]TrickplayInfo, len(entries))
		}
		out[it.ID][strconv.Itoa(info.Width)] = info
	}
	if len(out) == 0 {
		out = nil
	}
	h.trickplayCacheSet(it.ID, out)
	return out
}
