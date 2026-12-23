package metadata

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/andreisugu/tektifin/internal/blurhash"
	"github.com/andreisugu/tektifin/internal/store"
)

// RemoteSearchCandidate represents a search match for Jellyfin's in-app "Identify" feature.
type RemoteSearchCandidate struct {
	Name        string            `json:"Name"`
	Year        int               `json:"ProductionYear,omitempty"`
	Overview    string            `json:"Overview,omitempty"`
	ImageURL    string            `json:"ImageUrl,omitempty"`
	Provider    string            `json:"SearchProviderName"`
	ProviderIDs map[string]string `json:"ProviderIds"`
}

// SeriesMeta holds fetched metadata for a TV series or Anime.
type SeriesMeta struct {
	Title          string
	OriginalName   string
	Overview       string
	Year           int
	PremiereDate   string
	Genres         []string
	Studios        []string
	Tags           []string
	OfficialRating string
	People         []store.Person
	Rating         float64
	Status         string // "Continuing" | "Ended"
	ProviderIDs    map[string]string
	PosterURL      string
	BackdropURL    string
	LogoURL        string
	SeasonPosters  map[int]string          // seasonNum -> poster URL
	Episodes       map[string]EpisodeMeta  // key: "S1E1"
	Upcoming       []store.UpcomingEpisode // future scheduled episodes
}

// EpisodeMeta holds per-episode title/overview/airdate/still from TVMaze, TMDB, or a local .nfo sidecar.
type EpisodeMeta struct {
	Title          string
	Overview       string
	PremiereDate   string
	Rating         float64
	SeasonNum      int
	EpisodeNum     int
	RuntimeMin     int
	ThumbURL       string
	OfficialRating string
}

// MovieMeta holds fetched metadata for a Movie.
type MovieMeta struct {
	Title          string
	OriginalName   string
	Overview       string
	Tagline        string
	Year           int
	PremiereDate   string
	Genres         []string
	Studios        []string
	Tags           []string
	OfficialRating string
	People         []store.Person
	Rating         float64
	ProviderIDs    map[string]string
	PosterURL      string
	BackdropURL    string
	LogoURL        string
}

// Fetcher queries keyless AniList, TVMaze, IMDb suggestion, and optional TMDB v3 APIs,
// and caches pre-sized CDN artwork on disk with zero RAM image decoding.
type Fetcher struct {
	httpClient   *http.Client
	imagesDir    string
	tmdbKeyFn    func() string
	anilistMu    sync.Mutex
	lastAniList  time.Time
	anilistURL   string
	tvmazeBase   string
	tmdbBase     string
	imdbSugBase  string
	aniskipBase  string
	metahubBase  string
	cinemetaBase string
	anilistDelay time.Duration
}

// NewFetcher constructs a metadata fetcher with disk artwork cache.
func NewFetcher(imagesDir string, tmdbKeyFn func() string) *Fetcher {
	return &Fetcher{
		httpClient: &http.Client{
			Timeout: 20 * time.Second,
		},
		imagesDir:    imagesDir,
		tmdbKeyFn:    tmdbKeyFn,
		anilistURL:   "https://graphql.anilist.co",
		tvmazeBase:   "https://api.tvmaze.com",
		tmdbBase:     "https://api.themoviedb.org/3",
		imdbSugBase:  "https://v3.sg.media-imdb.com/suggestion",
		aniskipBase:  "https://api.aniskip.com",
		metahubBase:  "https://images.metahub.space",
		cinemetaBase: "https://v3-cinemeta.strem.io",
		anilistDelay: 2150 * time.Millisecond, // Stay comfortably under AniList 30 req/min limit
	}
}

// SetLocalTestServer repoints every upstream metadata API at a single local base
// URL and collapses the AniList pacing delay, so an end-to-end test can run a real
// scan against an httptest server with zero external network calls.
func (f *Fetcher) SetLocalTestServer(base string) {
	base = strings.TrimSuffix(base, "/")
	f.anilistURL = base + "/graphql"
	f.tvmazeBase = base
	f.tmdbBase = base + "/3"
	f.imdbSugBase = base + "/suggestion"
	f.aniskipBase = base
	f.metahubBase = base
	f.cinemetaBase = base
	f.anilistDelay = time.Millisecond
}

// FetchSeries retrieves metadata for an Anime or TV Show using keyless APIs + optional TMDB.
func (f *Fetcher) FetchSeries(ctx context.Context, folderTitle string, isAnime bool) (*SeriesMeta, error) {
	candidates := searchCandidates(folderTitle)
	for _, cleaned := range candidates {
		if meta, ok := f.fetchSeriesOnce(ctx, cleaned, isAnime); ok {
			return meta, nil
		}
	}
	return nil, fmt.Errorf("no metadata match for %q", folderTitle)
}

func (f *Fetcher) fetchSeriesOnce(ctx context.Context, cleaned string, isAnime bool) (*SeriesMeta, bool) {
	meta := &SeriesMeta{
		ProviderIDs:   map[string]string{},
		SeasonPosters: map[int]string{},
		Episodes:      map[string]EpisodeMeta{},
	}
	var gotAny bool

	if isAnime {
		if ani, err := f.fetchAniList(ctx, cleaned); err == nil && ani != nil {
			mergeSeriesMeta(meta, ani)
			gotAny = true
		}
		// Supplement anime with TVMaze for Imdb/Tvdb IDs (Seerr) and episode descriptions
		if tv, err := f.fetchTVMaze(ctx, cleaned); err == nil && tv != nil {
			supplementSeriesMeta(meta, tv)
			gotAny = true
		}
	} else {
		if tv, err := f.fetchTVMaze(ctx, cleaned); err == nil && tv != nil {
			mergeSeriesMeta(meta, tv)
			gotAny = true
		}
	}

	// Optional TMDB enrichment for high-res Backdrops and ProviderIds.Tmdb
	if f.tmdbKeyFn != nil {
		if key := strings.TrimSpace(f.tmdbKeyFn()); key != "" {
			if tm, err := f.fetchTMDBSeries(ctx, cleaned, key); err == nil && tm != nil {
				if !gotAny {
					mergeSeriesMeta(meta, tm)
				} else {
					supplementSeriesMeta(meta, tm)
					if tm.BackdropURL != "" && meta.BackdropURL == "" {
						meta.BackdropURL = tm.BackdropURL
					}
					if tm.PosterURL != "" && meta.PosterURL == "" {
						meta.PosterURL = tm.PosterURL
					}
					if tm.LogoURL != "" && meta.LogoURL == "" {
						meta.LogoURL = tm.LogoURL
					}
				}
				gotAny = true
			}
		}
	}

	if meta.BackdropURL == "" {
		if u := f.metahubBackdropURL(meta.ProviderIDs["Imdb"]); u != "" {
			meta.BackdropURL = u
		}
	}
	if meta.LogoURL == "" {
		if u := f.metahubLogoURL(meta.ProviderIDs["Imdb"]); u != "" {
			meta.LogoURL = u
		}
	}

	return meta, gotAny
}

// FetchMovie retrieves metadata from optional .nfo, optional TMDB key, and keyless IMDb Suggestion fallback.
func (f *Fetcher) FetchMovie(ctx context.Context, title string, year int, nfoBytes []byte) (*MovieMeta, error) {
	meta := &MovieMeta{
		Title:       title,
		Year:        year,
		ProviderIDs: map[string]string{},
	}
	var gotAny bool

	if len(nfoBytes) > 0 {
		if parseNFO(nfoBytes, meta) {
			gotAny = true
		}
	}

	// Optional TMDB API key gives rich overview, genres, backdrop, poster, and TMDB/IMDb IDs.
	if f.tmdbKeyFn != nil {
		if key := strings.TrimSpace(f.tmdbKeyFn()); key != "" {
			if tm, err := f.fetchTMDBMovie(ctx, meta.Title, meta.Year, key); err == nil && tm != nil {
				mergeMovieMeta(meta, tm)
				gotAny = true
			}
		}
	}

	// Keyless IMDb suggestion fallback gives crisp movie poster + tt IMDb ID!
	if meta.PosterURL == "" || meta.ProviderIDs["Imdb"] == "" {
		if im, err := f.fetchIMDbSuggestion(ctx, meta.Title, meta.Year); err == nil && im != nil {
			if meta.PosterURL == "" {
				meta.PosterURL = im.PosterURL
			}
			if meta.ProviderIDs["Imdb"] == "" && im.ProviderIDs["Imdb"] != "" {
				meta.ProviderIDs["Imdb"] = im.ProviderIDs["Imdb"]
			}
			if meta.Year == 0 && im.Year > 0 {
				meta.Year = im.Year
			}
			gotAny = true
		}
	}

	// Keyless Cinemeta enrichment fills overview, backdrop, logo, rating, genres,
	// cast, directors, and release date for movies without requiring a TMDB key.
	if imdbID := meta.ProviderIDs["Imdb"]; imdbID != "" && (meta.Overview == "" || meta.BackdropURL == "" || len(meta.Genres) == 0 || len(meta.People) == 0 || meta.Rating == 0) {
		if cm, err := f.fetchCinemetaMovie(ctx, imdbID); err == nil && cm != nil {
			supplementMovieMeta(meta, cm)
			gotAny = true
		}
	}

	if !gotAny {
		return nil, fmt.Errorf("no movie metadata for %q", title)
	}
	if meta.BackdropURL == "" {
		if u := f.metahubBackdropURL(meta.ProviderIDs["Imdb"]); u != "" {
			meta.BackdropURL = u
		}
	}
	if meta.LogoURL == "" {
		if u := f.metahubLogoURL(meta.ProviderIDs["Imdb"]); u != "" {
			meta.LogoURL = u
		}
	}
	return meta, nil
}

// CacheImage downloads an image URL directly to <imagesDir>/<itemID>/<kind>.jpg and returns (tag, blurhash, width, height, err).
func (f *Fetcher) CacheImage(ctx context.Context, itemID, kind, imgURL string) (string, string, int, int, error) {
	imgURL = strings.TrimSpace(imgURL)
	if imgURL == "" || f.imagesDir == "" {
		return "", "", 0, 0, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, imgURL, nil)
	if err != nil {
		return "", "", 0, 0, err
	}
	req.Header.Set("User-Agent", "Tektifin/1.2")
	resp, err := f.httpClient.Do(req)
	if err != nil {
		return "", "", 0, 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", "", 0, 0, fmt.Errorf("image %s: status %d", kind, resp.StatusCode)
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if err != nil || len(data) < 64 {
		return "", "", 0, 0, fmt.Errorf("image %s read failed (len=%d): %w", kind, len(data), err)
	}
	return f.CacheImageBytes(itemID, kind, data)
}

// maxCacheIDLen bounds the item id used as one image-cache directory name.
const maxCacheIDLen = 128

// isSafeCacheID reports whether id may be used as a single path element of the
// image cache. Item ids are hex, so any "." or "/" is an escape attempt rather
// than a legitimate id.
func isSafeCacheID(id string) bool {
	if id == "" || len(id) > maxCacheIDLen {
		return false
	}
	for i := 0; i < len(id); i++ {
		b := id[i]
		switch {
		case b >= 'a' && b <= 'z', b >= 'A' && b <= 'Z', b >= '0' && b <= '9', b == '_', b == '-':
		default:
			return false
		}
	}
	return true
}

// isSafeImageKind reports whether kind is one of the four artwork slots the DTOs
// expose. An arbitrary kind would pick its own filename inside the cache.
func isSafeImageKind(kind string) bool {
	switch kind {
	case "Primary", "Backdrop", "Logo", "Thumb":
		return true
	}
	return false
}

// CacheImageBytes saves raw JPEG/PNG artwork bytes to disk and computes a compact 4x3 BlurHash once.
// It also returns the pixel dimensions read from the same DecodeConfig header parse the
// BlurHash uses (zero when the header cannot be parsed, and always zero for Logo, which
// never decodes pixels). Callers that cannot use the dimensions discard them explicitly.
func (f *Fetcher) CacheImageBytes(itemID, kind string, data []byte) (string, string, int, int, error) {
	if !isSafeCacheID(itemID) {
		return "", "", 0, 0, fmt.Errorf("unsafe image cache id %q", itemID)
	}
	if !isSafeImageKind(kind) {
		return "", "", 0, 0, fmt.Errorf("unsafe image kind %q", kind)
	}
	if f.imagesDir == "" || len(data) < 32 {
		return "", "", 0, 0, fmt.Errorf("empty image data")
	}
	dir := filepath.Join(f.imagesDir, itemID)
	if err := os.MkdirAll(dir, 0750); err != nil {
		return "", "", 0, 0, err
	}
	ext := ".jpg"
	if kind == "Logo" {
		ext = ".png"
	}
	switch {
	case len(data) >= 4 && data[0] == 0x89 && data[1] == 'P' && data[2] == 'N' && data[3] == 'G':
		ext = ".png"
	case len(data) >= 3 && data[0] == 0xFF && data[1] == 0xD8 && data[2] == 0xFF:
		ext = ".jpg"
	}
	dst := filepath.Join(dir, kind+ext)
	tmp := dst + ".tmp"
	if err := os.WriteFile(tmp, data, 0640); err != nil {
		return "", "", 0, 0, err
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		return "", "", 0, 0, err
	}
	alternateExt := ".jpg"
	if ext == alternateExt {
		alternateExt = ".png"
	}
	if err := os.Remove(filepath.Join(dir, kind+alternateExt)); err != nil && !os.IsNotExist(err) {
		_ = os.Remove(dst)
		return "", "", 0, 0, err
	}
	sum := sha256.Sum256(data)
	tag := hex.EncodeToString(sum[:4])
	bh := ""
	width, height := 0, 0
	if kind != "Logo" {
		bh, width, height = blurhash.EncodeBytesWithSize(data)
	}
	return tag, bh, width, height, nil
}

// DeleteImage removes a cached image (e.g. clearing a user avatar).
func (f *Fetcher) DeleteImage(itemID, kind string) {
	if f.imagesDir == "" || !isSafeCacheID(itemID) || !isSafeImageKind(kind) {
		return
	}
	_ = os.Remove(filepath.Join(f.imagesDir, itemID, kind+".jpg"))
	_ = os.Remove(filepath.Join(f.imagesDir, itemID, kind+".png"))
}

// ComputeBlurHashFromDisk reads an already-cached image and computes its 4x3 BlurHash.
func (f *Fetcher) ComputeBlurHashFromDisk(itemID, kind string) string {
	p := f.ImageFilePath(itemID, kind)
	if p == "" {
		return ""
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	return blurhash.EncodeBytes(raw)
}

// ImageFilePath returns the cached file path for an item's artwork if it exists on disk.
func (f *Fetcher) ImageFilePath(itemID, kind string) string {
	if f.imagesDir == "" || !isSafeCacheID(itemID) || !isSafeImageKind(kind) {
		return ""
	}
	if kind == "Logo" {
		if p := filepath.Join(f.imagesDir, itemID, "Logo.png"); fileExists(p) {
			return p
		}
	}
	if p := filepath.Join(f.imagesDir, itemID, kind+".jpg"); fileExists(p) {
		return p
	}
	if p := filepath.Join(f.imagesDir, itemID, kind+".png"); fileExists(p) {
		return p
	}
	return ""
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// --- AniList GraphQL (Keyless) ---

func (f *Fetcher) fetchAniList(ctx context.Context, search string) (*SeriesMeta, error) {
	f.paceAniList(ctx)

	const gql = `query ($search: String) {
		Media(search: $search, type: ANIME, sort: [SEARCH_MATCH, POPULARITY_DESC]) {
			id
			idMal
			title { english romaji native }
			description(asHtml: false)
			genres
			averageScore
			seasonYear
			startDate { year month day }
			status
			studios(isMain: true) { nodes { name } }
			characters(sort: [ROLE, RELEVANCE], perPage: 8) {
				edges {
					node { name { full } }
					voiceActors(language: JAPANESE, sort: RELEVANCE) { name { full } image { medium } }
				}
			}
			coverImage { extraLarge large }
			bannerImage
		}
	}`

	payload, _ := json.Marshal(map[string]any{
		"query":     gql,
		"variables": map[string]string{"search": search},
	})

	for attempt := 0; attempt < 2; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, f.anilistURL, bytes.NewReader(payload))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")

		resp, err := f.httpClient.Do(req)
		if err != nil {
			return nil, err
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
		resp.Body.Close()

		if resp.StatusCode == http.StatusTooManyRequests {
			wait := 5 * time.Second
			if ra := resp.Header.Get("Retry-After"); ra != "" {
				if sec, err := strconv.Atoi(ra); err == nil && sec > 0 && sec <= 60 {
					wait = time.Duration(sec) * time.Second
				}
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(wait):
				continue
			}
		}
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("anilist status %d", resp.StatusCode)
		}

		var out struct {
			Data struct {
				Media *struct {
					ID    int `json:"id"`
					IDMal int `json:"idMal"`
					Title struct {
						English string `json:"english"`
						Romaji  string `json:"romaji"`
						Native  string `json:"native"`
					} `json:"title"`
					Description  string   `json:"description"`
					Genres       []string `json:"genres"`
					AverageScore int      `json:"averageScore"`
					SeasonYear   int      `json:"seasonYear"`
					StartDate    struct {
						Year  int `json:"year"`
						Month int `json:"month"`
						Day   int `json:"day"`
					} `json:"startDate"`
					Status  string `json:"status"`
					Studios struct {
						Nodes []struct {
							Name string `json:"name"`
						} `json:"nodes"`
					} `json:"studios"`
					Characters struct {
						Edges []struct {
							Node struct {
								Name struct {
									Full string `json:"full"`
								} `json:"name"`
							} `json:"node"`
							VoiceActors []struct {
								Name struct {
									Full string `json:"full"`
								} `json:"name"`
								Image struct {
									Medium string `json:"medium"`
								} `json:"image"`
							} `json:"voiceActors"`
						} `json:"edges"`
					} `json:"characters"`
					CoverImage struct {
						ExtraLarge string `json:"extraLarge"`
						Large      string `json:"large"`
					} `json:"coverImage"`
					BannerImage string `json:"bannerImage"`
				} `json:"Media"`
			} `json:"data"`
		}
		if err := json.Unmarshal(body, &out); err != nil {
			return nil, err
		}
		m := out.Data.Media
		if m == nil {
			return nil, fmt.Errorf("anilist not found")
		}

		title := m.Title.English
		if title == "" {
			title = m.Title.Romaji
		}
		year := m.SeasonYear
		if year == 0 {
			year = m.StartDate.Year
		}
		premiere := ""
		if m.StartDate.Year > 0 {
			mo, da := m.StartDate.Month, m.StartDate.Day
			if mo == 0 {
				mo = 1
			}
			if da == 0 {
				da = 1
			}
			premiere = fmt.Sprintf("%04d-%02d-%02d", m.StartDate.Year, mo, da)
		}
		status := "Ended"
		if m.Status == "RELEASING" || m.Status == "NOT_YET_RELEASED" {
			status = "Continuing"
		}
		var studios []string
		for _, sn := range m.Studios.Nodes {
			if sn.Name != "" {
				studios = append(studios, sn.Name)
			}
		}
		var people []store.Person
		seenPeople := map[string]bool{}
		for _, edge := range m.Characters.Edges {
			if len(edge.VoiceActors) == 0 {
				continue
			}
			va := strings.TrimSpace(edge.VoiceActors[0].Name.Full)
			if va == "" || seenPeople[va] {
				continue
			}
			seenPeople[va] = true
			people = append(people, store.Person{
				Name:     va,
				Role:     strings.TrimSpace(edge.Node.Name.Full),
				Type:     "Actor",
				ImageURL: strings.TrimSpace(edge.VoiceActors[0].Image.Medium),
			})
		}
		poster := m.CoverImage.ExtraLarge
		if poster == "" {
			poster = m.CoverImage.Large
		}
		pids := map[string]string{"AniList": strconv.Itoa(m.ID)}
		if m.IDMal > 0 {
			pids["MyAnimeList"] = strconv.Itoa(m.IDMal)
		}
		return &SeriesMeta{
			Title:         title,
			OriginalName:  m.Title.Native,
			Overview:      stripHTML(m.Description),
			Year:          year,
			PremiereDate:  premiere,
			Genres:        m.Genres,
			Studios:       studios,
			People:        people,
			Rating:        float64(m.AverageScore) / 10.0,
			Status:        status,
			ProviderIDs:   pids,
			PosterURL:     poster,
			BackdropURL:   m.BannerImage,
			SeasonPosters: map[int]string{},
			Episodes:      map[string]EpisodeMeta{},
		}, nil
	}
	return nil, fmt.Errorf("anilist rate limited")
}

func (f *Fetcher) paceAniList(ctx context.Context) {
	f.anilistMu.Lock()
	defer f.anilistMu.Unlock()
	if !f.lastAniList.IsZero() {
		wait := f.anilistDelay - time.Since(f.lastAniList)
		if wait > 0 {
			select {
			case <-ctx.Done():
			case <-time.After(wait):
			}
		}
	}
	f.lastAniList = time.Now()
}

// --- TVMaze (Keyless) ---

func (f *Fetcher) fetchTVMaze(ctx context.Context, search string) (*SeriesMeta, error) {
	// Embed episodes, cast, AND seasons in a single keyless request!
	q := strings.ReplaceAll(search, " - ", " ")
	u := fmt.Sprintf("%s/singlesearch/shows?q=%s&embed[]=episodes&embed[]=cast&embed[]=seasons", f.tvmazeBase, url.QueryEscape(q))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Tektifin/1.0")
	resp, err := f.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("tvmaze status %d", resp.StatusCode)
	}

	var tv struct {
		ID        int      `json:"id"`
		Name      string   `json:"name"`
		Summary   string   `json:"summary"`
		Premiered string   `json:"premiered"`
		Status    string   `json:"status"`
		Genres    []string `json:"genres"`
		Rating    struct {
			Average float64 `json:"average"`
		} `json:"rating"`
		Network *struct {
			Name string `json:"name"`
		} `json:"network"`
		WebChannel *struct {
			Name string `json:"name"`
		} `json:"webChannel"`
		Externals struct {
			TheTVDB int    `json:"thetvdb"`
			IMDb    string `json:"imdb"`
		} `json:"externals"`
		Image *struct {
			Medium   string `json:"medium"`
			Original string `json:"original"`
		} `json:"image"`
		Embedded struct {
			Episodes []struct {
				Name    string `json:"name"`
				Season  int    `json:"season"`
				Number  int    `json:"number"`
				Airdate string `json:"airdate"`
				Runtime int    `json:"runtime"`
				Summary string `json:"summary"`
				Rating  struct {
					Average float64 `json:"average"`
				} `json:"rating"`
				Image *struct {
					Medium   string `json:"medium"`
					Original string `json:"original"`
				} `json:"image"`
			} `json:"episodes"`
			Cast []struct {
				Person struct {
					Name  string `json:"name"`
					Image *struct {
						Medium   string `json:"medium"`
						Original string `json:"original"`
					} `json:"image"`
				} `json:"person"`
				Character struct {
					Name string `json:"name"`
				} `json:"character"`
			} `json:"cast"`
			Seasons []struct {
				Number int `json:"number"`
				Image  *struct {
					Medium   string `json:"medium"`
					Original string `json:"original"`
				} `json:"image"`
			} `json:"seasons"`
		} `json:"_embedded"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4*1024*1024)).Decode(&tv); err != nil {
		return nil, err
	}

	year := 0
	if len(tv.Premiered) >= 4 {
		year, _ = strconv.Atoi(tv.Premiered[:4])
	}
	status := "Ended"
	if strings.EqualFold(tv.Status, "Running") || strings.EqualFold(tv.Status, "In Development") {
		status = "Continuing"
	}
	var studios []string
	if tv.Network != nil && tv.Network.Name != "" {
		studios = append(studios, tv.Network.Name)
	} else if tv.WebChannel != nil && tv.WebChannel.Name != "" {
		studios = append(studios, tv.WebChannel.Name)
	}
	pids := map[string]string{}
	if tv.Externals.IMDb != "" {
		pids["Imdb"] = tv.Externals.IMDb
	}
	if tv.Externals.TheTVDB > 0 {
		pids["Tvdb"] = strconv.Itoa(tv.Externals.TheTVDB)
	}
	poster := ""
	if tv.Image != nil {
		poster = tv.Image.Original
		if poster == "" {
			poster = tv.Image.Medium
		}
	}

	today := time.Now().UTC().Format("2006-01-02")
	eps := make(map[string]EpisodeMeta, len(tv.Embedded.Episodes))
	var upcoming []store.UpcomingEpisode
	for _, ep := range tv.Embedded.Episodes {
		if ep.Season <= 0 || ep.Number <= 0 {
			continue
		}
		thumb := ""
		if ep.Image != nil {
			thumb = ep.Image.Medium
			if thumb == "" {
				thumb = ep.Image.Original
			}
		}
		em := EpisodeMeta{
			Title:        strings.TrimSpace(ep.Name),
			Overview:     stripHTML(ep.Summary),
			PremiereDate: ep.Airdate,
			Rating:       ep.Rating.Average,
			RuntimeMin:   ep.Runtime,
			ThumbURL:     thumb,
		}
		eps[fmt.Sprintf("S%dE%d", ep.Season, ep.Number)] = em
		if ep.Airdate >= today {
			upcoming = append(upcoming, store.UpcomingEpisode{
				SeasonNum:  ep.Season,
				EpisodeNum: ep.Number,
				Name:       em.Title,
				Overview:   em.Overview,
				AirDate:    ep.Airdate,
			})
		}
	}

	var people []store.Person
	seenCast := map[string]bool{}
	for _, c := range tv.Embedded.Cast {
		name := strings.TrimSpace(c.Person.Name)
		if name == "" || seenCast[name] {
			continue
		}
		seenCast[name] = true
		var imgURL string
		if c.Person.Image != nil {
			imgURL = strings.TrimSpace(c.Person.Image.Medium)
			if imgURL == "" {
				imgURL = strings.TrimSpace(c.Person.Image.Original)
			}
		}
		people = append(people, store.Person{
			Name:     name,
			Role:     strings.TrimSpace(c.Character.Name),
			Type:     "Actor",
			ImageURL: imgURL,
		})
		if len(people) >= 10 {
			break
		}
	}
	seasonPosters := map[int]string{}
	for _, sn := range tv.Embedded.Seasons {
		if sn.Number > 0 && sn.Image != nil {
			img := sn.Image.Original
			if img == "" {
				img = sn.Image.Medium
			}
			if img != "" {
				seasonPosters[sn.Number] = img
			}
		}
	}

	return &SeriesMeta{
		Title:         tv.Name,
		Overview:      stripHTML(tv.Summary),
		Year:          year,
		PremiereDate:  tv.Premiered,
		Genres:        tv.Genres,
		Studios:       studios,
		People:        people,
		Rating:        tv.Rating.Average,
		Status:        status,
		ProviderIDs:   pids,
		PosterURL:     poster,
		SeasonPosters: seasonPosters,
		Episodes:      eps,
		Upcoming:      upcoming,
	}, nil
}

// --- Optional TMDB v3 ---

func (f *Fetcher) fetchTMDBSeries(ctx context.Context, search, apiKey string) (*SeriesMeta, error) {
	u := fmt.Sprintf("%s/search/tv?api_key=%s&query=%s", f.tmdbBase, url.QueryEscape(apiKey), url.QueryEscape(search))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	resp, err := f.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("tmdb tv search status %d", resp.StatusCode)
	}
	var sr struct {
		Results []struct {
			ID           int     `json:"id"`
			Name         string  `json:"name"`
			Overview     string  `json:"overview"`
			FirstAirDate string  `json:"first_air_date"`
			VoteAverage  float64 `json:"vote_average"`
			PosterPath   string  `json:"poster_path"`
			BackdropPath string  `json:"backdrop_path"`
		} `json:"results"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 512*1024)).Decode(&sr); err != nil {
		return nil, err
	}
	if len(sr.Results) == 0 {
		return nil, fmt.Errorf("tmdb tv no results")
	}
	r := sr.Results[0]
	year := 0
	if len(r.FirstAirDate) >= 4 {
		year, _ = strconv.Atoi(r.FirstAirDate[:4])
	}
	meta := &SeriesMeta{
		Title:        r.Name,
		Overview:     r.Overview,
		Year:         year,
		PremiereDate: r.FirstAirDate,
		Rating:       r.VoteAverage,
		ProviderIDs:  map[string]string{"Tmdb": strconv.Itoa(r.ID)},
		Episodes:     map[string]EpisodeMeta{},
	}
	if r.PosterPath != "" {
		meta.PosterURL = "https://image.tmdb.org/t/p/w500" + r.PosterPath
	}
	if r.BackdropPath != "" {
		meta.BackdropURL = "https://image.tmdb.org/t/p/w1280" + r.BackdropPath
	}

	// Fetch detail for ClearLogo and external IMDb ID in a single request.
	du := fmt.Sprintf("%s/tv/%d?api_key=%s&append_to_response=images,external_ids&include_image_language=en,null", f.tmdbBase, r.ID, url.QueryEscape(apiKey))
	if dreq, err := http.NewRequestWithContext(ctx, http.MethodGet, du, nil); err == nil {
		if dresp, err := f.httpClient.Do(dreq); err == nil {
			defer dresp.Body.Close()
			if dresp.StatusCode == http.StatusOK {
				var det struct {
					ExternalIDs struct {
						IMDbID string `json:"imdb_id"`
					} `json:"external_ids"`
					Images struct {
						Logos []tmdbLogo `json:"logos"`
					} `json:"images"`
				}
				if json.NewDecoder(io.LimitReader(dresp.Body, 512*1024)).Decode(&det) == nil {
					if det.ExternalIDs.IMDbID != "" {
						meta.ProviderIDs["Imdb"] = det.ExternalIDs.IMDbID
					}
					if logo := pickBestTMDBLogo(det.Images.Logos); logo != "" {
						meta.LogoURL = logo
					}
				}
			}
		}
	}
	return meta, nil
}

func (f *Fetcher) fetchTMDBMovie(ctx context.Context, title string, year int, apiKey string) (*MovieMeta, error) {
	u := fmt.Sprintf("%s/search/movie?api_key=%s&query=%s", f.tmdbBase, url.QueryEscape(apiKey), url.QueryEscape(title))
	if year > 0 {
		u += fmt.Sprintf("&year=%d", year)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	resp, err := f.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("tmdb movie search status %d", resp.StatusCode)
	}
	var sr struct {
		Results []struct {
			ID           int     `json:"id"`
			Title        string  `json:"title"`
			Overview     string  `json:"overview"`
			ReleaseDate  string  `json:"release_date"`
			VoteAverage  float64 `json:"vote_average"`
			PosterPath   string  `json:"poster_path"`
			BackdropPath string  `json:"backdrop_path"`
		} `json:"results"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 512*1024)).Decode(&sr); err != nil {
		return nil, err
	}
	if len(sr.Results) == 0 {
		return nil, fmt.Errorf("tmdb movie no results")
	}
	r := sr.Results[0]
	myear := year
	if len(r.ReleaseDate) >= 4 {
		myear, _ = strconv.Atoi(r.ReleaseDate[:4])
	}
	meta := &MovieMeta{
		Title:        r.Title,
		Overview:     r.Overview,
		Year:         myear,
		PremiereDate: r.ReleaseDate,
		Rating:       r.VoteAverage,
		ProviderIDs:  map[string]string{"Tmdb": strconv.Itoa(r.ID)},
	}
	if r.PosterPath != "" {
		meta.PosterURL = "https://image.tmdb.org/t/p/w500" + r.PosterPath
	}
	if r.BackdropPath != "" {
		meta.BackdropURL = "https://image.tmdb.org/t/p/w1280" + r.BackdropPath
	}

	// Fetch detail for IMDb ID, tagline, genres, and ClearLogo in one request.
	du := fmt.Sprintf("%s/movie/%d?api_key=%s&append_to_response=images&include_image_language=en,null", f.tmdbBase, r.ID, url.QueryEscape(apiKey))
	if dreq, err := http.NewRequestWithContext(ctx, http.MethodGet, du, nil); err == nil {
		if dresp, err := f.httpClient.Do(dreq); err == nil {
			defer dresp.Body.Close()
			if dresp.StatusCode == http.StatusOK {
				var det struct {
					IMDbID  string `json:"imdb_id"`
					Tagline string `json:"tagline"`
					Genres  []struct {
						Name string `json:"name"`
					} `json:"genres"`
					Images struct {
						Logos []tmdbLogo `json:"logos"`
					} `json:"images"`
				}
				if json.NewDecoder(io.LimitReader(dresp.Body, 512*1024)).Decode(&det) == nil {
					if det.IMDbID != "" {
						meta.ProviderIDs["Imdb"] = det.IMDbID
					}
					meta.Tagline = det.Tagline
					for _, g := range det.Genres {
						if g.Name != "" {
							meta.Genres = append(meta.Genres, g.Name)
						}
					}
					if logo := pickBestTMDBLogo(det.Images.Logos); logo != "" {
						meta.LogoURL = logo
					}
				}
			}
		}
	}
	return meta, nil
}

type tmdbLogo struct {
	FilePath    string  `json:"file_path"`
	ISO6391     string  `json:"iso_639_1"`
	VoteAverage float64 `json:"vote_average"`
	Width       int     `json:"width"`
}

// pickBestTMDBLogo selects the best transparent raster ClearLogo from TMDB's
// images.logos list, preferring English over language-neutral and PNG/JPG over SVG.
func pickBestTMDBLogo(logos []tmdbLogo) string {
	var best *tmdbLogo
	bestScore := -1.0
	for i := range logos {
		l := &logos[i]
		fp := strings.TrimSpace(l.FilePath)
		if fp == "" || !strings.HasPrefix(fp, "/") {
			continue
		}
		lang := strings.ToLower(strings.TrimSpace(l.ISO6391))
		if lang != "" && lang != "en" {
			continue
		}
		score := l.VoteAverage
		if lang == "en" {
			score += 100.0
		}
		if !strings.HasSuffix(strings.ToLower(fp), ".svg") {
			score += 50.0
		}
		if l.Width > 0 {
			score += float64(min(l.Width, 2000)) / 2000.0
		}
		if score > bestScore {
			bestScore = score
			best = l
		}
	}
	if best == nil {
		return ""
	}
	return "https://image.tmdb.org/t/p/w500" + strings.TrimSpace(best.FilePath)
}

// metahubLogoURL returns the keyless Metahub ClearLogo PNG URL for a valid
// IMDb title ID ("tt" followed by digits).
func (f *Fetcher) metahubLogoURL(imdbID string) string {
	id := validIMDbID(imdbID)
	if id == "" || f.metahubBase == "" {
		return ""
	}
	return fmt.Sprintf("%s/logo/medium/%s/img", strings.TrimRight(f.metahubBase, "/"), id)
}

// metahubBackdropURL returns the keyless Metahub 16:9 backdrop URL for a valid
// IMDb title ID ("tt" followed by digits).
func (f *Fetcher) metahubBackdropURL(imdbID string) string {
	id := validIMDbID(imdbID)
	if id == "" || f.metahubBase == "" {
		return ""
	}
	return fmt.Sprintf("%s/background/medium/%s/img", strings.TrimRight(f.metahubBase, "/"), id)
}

func validIMDbID(imdbID string) string {
	id := strings.TrimSpace(imdbID)
	if len(id) < 4 || !strings.HasPrefix(id, "tt") {
		return ""
	}
	for i := 2; i < len(id); i++ {
		if id[i] < '0' || id[i] > '9' {
			return ""
		}
	}
	return id
}

// fetchCinemetaMovie queries the keyless Stremio Cinemeta JSON endpoint for rich
// movie metadata (overview, backdrop, logo, IMDb rating, genres, cast, directors,
// writers, and premiere date) without requiring an API key.
func (f *Fetcher) fetchCinemetaMovie(ctx context.Context, imdbID string) (*MovieMeta, error) {
	id := validIMDbID(imdbID)
	if id == "" || f.cinemetaBase == "" {
		return nil, fmt.Errorf("invalid imdb id")
	}
	u := fmt.Sprintf("%s/meta/movie/%s.json", strings.TrimRight(f.cinemetaBase, "/"), id)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Tektifin/1.10")
	resp, err := f.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("cinemeta status %d", resp.StatusCode)
	}
	var out struct {
		Meta *struct {
			Name        string   `json:"name"`
			Description string   `json:"description"`
			Background  string   `json:"background"`
			Logo        string   `json:"logo"`
			Poster      string   `json:"poster"`
			Genres      []string `json:"genres"`
			Cast        []string `json:"cast"`
			Director    []string `json:"director"`
			Writer      []string `json:"writer"`
			IMDbRating  string   `json:"imdbRating"`
			Released    string   `json:"released"`
			ReleaseInfo string   `json:"releaseInfo"`
		} `json:"meta"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 512*1024)).Decode(&out); err != nil {
		return nil, err
	}
	m := out.Meta
	if m == nil {
		return nil, fmt.Errorf("cinemeta empty meta")
	}
	rating, _ := strconv.ParseFloat(strings.TrimSpace(m.IMDbRating), 64)
	premiere := ""
	if len(m.Released) >= 10 {
		premiere = m.Released[:10]
	}
	year := 0
	if len(premiere) >= 4 {
		year, _ = strconv.Atoi(premiere[:4])
	} else if len(m.ReleaseInfo) >= 4 {
		year, _ = strconv.Atoi(m.ReleaseInfo[:4])
	}
	var people []store.Person
	seen := map[string]bool{}
	addPerson := func(name, ptype string) {
		name = strings.TrimSpace(name)
		key := ptype + "\x00" + strings.ToLower(name)
		if name == "" || seen[key] {
			return
		}
		seen[key] = true
		people = append(people, store.Person{Name: name, Type: ptype})
	}
	for _, d := range m.Director {
		addPerson(d, "Director")
	}
	for _, wr := range m.Writer {
		addPerson(wr, "Writer")
	}
	for _, c := range m.Cast {
		addPerson(c, "Actor")
		if len(people) >= 14 {
			break
		}
	}
	return &MovieMeta{
		Title:        strings.TrimSpace(m.Name),
		Overview:     strings.TrimSpace(m.Description),
		Year:         year,
		PremiereDate: premiere,
		Genres:       m.Genres,
		People:       people,
		Rating:       rating,
		ProviderIDs:  map[string]string{"Imdb": id},
		PosterURL:    strings.TrimSpace(m.Poster),
		BackdropURL:  strings.TrimSpace(m.Background),
		LogoURL:      strings.TrimSpace(m.Logo),
	}, nil
}

// supplementMovieMeta fills only empty fields on dst from src so local .nfo and
// optional TMDB metadata always take precedence over keyless fallbacks.
func supplementMovieMeta(dst, src *MovieMeta) {
	if dst.Overview == "" && src.Overview != "" {
		dst.Overview = src.Overview
	}
	if dst.Tagline == "" && src.Tagline != "" {
		dst.Tagline = src.Tagline
	}
	if dst.Year == 0 && src.Year > 0 {
		dst.Year = src.Year
	}
	if dst.PremiereDate == "" && src.PremiereDate != "" {
		dst.PremiereDate = src.PremiereDate
	}
	if len(dst.Genres) == 0 && len(src.Genres) > 0 {
		dst.Genres = src.Genres
	}
	if len(dst.People) == 0 && len(src.People) > 0 {
		dst.People = src.People
	}
	if dst.Rating == 0 && src.Rating > 0 {
		dst.Rating = src.Rating
	}
	if dst.PosterURL == "" && src.PosterURL != "" {
		dst.PosterURL = src.PosterURL
	}
	if dst.BackdropURL == "" && src.BackdropURL != "" {
		dst.BackdropURL = src.BackdropURL
	}
	if dst.LogoURL == "" && src.LogoURL != "" {
		dst.LogoURL = src.LogoURL
	}
	for k, v := range src.ProviderIDs {
		if v != "" && dst.ProviderIDs[k] == "" {
			dst.ProviderIDs[k] = v
		}
	}
}

// --- Keyless IMDb Suggestion API (Movie poster + IMDb ID without API key) ---

func (f *Fetcher) fetchIMDbSuggestion(ctx context.Context, title string, year int) (*MovieMeta, error) {
	slug := strings.ToLower(strings.TrimSpace(title))
	if slug == "" {
		return nil, fmt.Errorf("empty title")
	}
	first := "a"
	for _, r := range slug {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			first = string(r)
			break
		}
	}
	q := title
	if year > 0 {
		q = fmt.Sprintf("%s %d", title, year)
	}
	u := fmt.Sprintf("%s/%s/%s.json", f.imdbSugBase, first, url.PathEscape(strings.ToLower(q)))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 Tektifin/1.0")
	resp, err := f.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("imdb suggestion status %d", resp.StatusCode)
	}
	var out struct {
		D []struct {
			ID string `json:"id"`
			L  string `json:"l"`
			Q  string `json:"qid"`
			Y  int    `json:"y"`
			I  *struct {
				ImageURL string `json:"imageUrl"`
			} `json:"i"`
		} `json:"d"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 256*1024)).Decode(&out); err != nil {
		return nil, err
	}
	for _, cand := range out.D {
		if !strings.HasPrefix(cand.ID, "tt") {
			continue
		}
		if year > 0 && cand.Y > 0 && absInt(cand.Y-year) > 1 {
			continue
		}
		meta := &MovieMeta{
			Title:       cand.L,
			Year:        cand.Y,
			ProviderIDs: map[string]string{"Imdb": cand.ID},
		}
		if cand.I != nil && cand.I.ImageURL != "" {
			// Request pre-sized 600px width poster directly from IMDb CDN (tiny download, crisp look!)
			meta.PosterURL = strings.Replace(cand.I.ImageURL, "._V1_.jpg", "._V1_UX600_.jpg", 1)
		}
		return meta, nil
	}
	return nil, fmt.Errorf("imdb suggestion no match")
}

// --- Local Kodi/Scene .nfo Parser ---

var reIMDbID = regexp.MustCompile(`\b(tt\d{7,9})\b`)

func parseNFO(raw []byte, meta *MovieMeta) bool {
	var parsed bool
	// Try Kodi/Jellyfin XML <movie> first
	var doc struct {
		Title         string   `xml:"title"`
		OriginalTitle string   `xml:"originaltitle"`
		Year          int      `xml:"year"`
		Plot          string   `xml:"plot"`
		Tagline       string   `xml:"tagline"`
		Rating        float64  `xml:"rating"`
		MPAA          string   `xml:"mpaa"`
		Premiered     string   `xml:"premiered"`
		Genres        []string `xml:"genre"`
		Studios       []string `xml:"studio"`
		Tags          []string `xml:"tag"`
		Directors     []string `xml:"director"`
		Actors        []struct {
			Name string `xml:"name"`
			Role string `xml:"role"`
		} `xml:"actor"`
		IMDbID string `xml:"imdbid"`
		ID     string `xml:"id"`
		TMDBID string `xml:"tmdbid"`
	}
	if xml.Unmarshal(raw, &doc) == nil && (doc.Title != "" || doc.Plot != "" || doc.IMDbID != "" || doc.MPAA != "" || len(doc.Actors) > 0) {
		if doc.Title != "" {
			meta.Title = strings.TrimSpace(doc.Title)
		}
		if doc.OriginalTitle != "" {
			meta.OriginalName = strings.TrimSpace(doc.OriginalTitle)
		}
		if doc.Year > 0 {
			meta.Year = doc.Year
		}
		if doc.Plot != "" {
			meta.Overview = strings.TrimSpace(doc.Plot)
		}
		if doc.Tagline != "" {
			meta.Tagline = strings.TrimSpace(doc.Tagline)
		}
		if doc.Rating > 0 {
			meta.Rating = doc.Rating
		}
		if doc.MPAA != "" {
			meta.OfficialRating = strings.TrimSpace(doc.MPAA)
		}
		if doc.Premiered != "" {
			meta.PremiereDate = strings.TrimSpace(doc.Premiered)
		}
		if len(doc.Genres) > 0 {
			meta.Genres = doc.Genres
		}
		if len(doc.Studios) > 0 {
			meta.Studios = doc.Studios
		}
		if len(doc.Tags) > 0 {
			meta.Tags = doc.Tags
		}
		people := make([]store.Person, 0, len(doc.Directors)+len(doc.Actors))
		seen := map[string]bool{}
		addPerson := func(p store.Person) {
			key := p.Type + "\x00" + p.Name
			if p.Name == "" || seen[key] {
				return
			}
			seen[key] = true
			people = append(people, p)
		}
		for _, d := range doc.Directors {
			addPerson(store.Person{Name: strings.TrimSpace(d), Type: "Director"})
		}
		for _, a := range doc.Actors {
			addPerson(store.Person{Name: strings.TrimSpace(a.Name), Role: strings.TrimSpace(a.Role), Type: "Actor"})
		}
		if len(people) > 0 {
			meta.People = people
		}
		if strings.HasPrefix(doc.IMDbID, "tt") {
			meta.ProviderIDs["Imdb"] = doc.IMDbID
		} else if strings.HasPrefix(doc.ID, "tt") {
			meta.ProviderIDs["Imdb"] = doc.ID
		}
		if doc.TMDBID != "" {
			meta.ProviderIDs["Tmdb"] = strings.TrimSpace(doc.TMDBID)
		}
		parsed = true
	}

	// Scene .nfo fallback: extract ttNNNNNNN IMDb link if present anywhere in text!
	if meta.ProviderIDs["Imdb"] == "" {
		if m := reIMDbID.FindSubmatch(raw); m != nil {
			meta.ProviderIDs["Imdb"] = string(m[1])
			parsed = true
		}
	}
	return parsed
}

// --- Helpers ---

var (
	reHTMLTags = regexp.MustCompile(`<[^>]*>`)
	reParenEnd = regexp.MustCompile(`\s*\((?:(?:19|20)\d{2}|US|UK|JP)\)\s*$`)
	reParenAlt = regexp.MustCompile(`^(.+?)\s*\(([^()]{3,})\)\s*$`)
)

func searchCandidates(s string) []string {
	primary := cleanSearchTitle(s)
	out := []string{primary}
	if m := reParenAlt.FindStringSubmatch(primary); m != nil {
		alt := strings.TrimSpace(m[2])
		main := strings.TrimSpace(m[1])
		if alt != "" && alt != primary {
			out = append(out, alt)
		}
		if main != "" && main != primary {
			out = append(out, main)
		}
	}
	return out
}

func cleanSearchTitle(s string) string {
	s = strings.TrimSpace(s)
	s = reParenEnd.ReplaceAllString(s, "")
	return strings.TrimSpace(s)
}

func stripHTML(s string) string {
	s = strings.ReplaceAll(s, "<br>", "\n")
	s = strings.ReplaceAll(s, "<br/>", "\n")
	s = strings.ReplaceAll(s, "<br />", "\n")
	s = reHTMLTags.ReplaceAllString(s, "")
	s = html.UnescapeString(s)
	return strings.TrimSpace(s)
}

func mergeSeriesMeta(dst, src *SeriesMeta) {
	if src.Title != "" {
		dst.Title = src.Title
	}
	if src.OriginalName != "" {
		dst.OriginalName = src.OriginalName
	}
	if src.Overview != "" {
		dst.Overview = src.Overview
	}
	if src.Year > 0 {
		dst.Year = src.Year
	}
	if src.PremiereDate != "" {
		dst.PremiereDate = src.PremiereDate
	}
	if len(src.Genres) > 0 {
		dst.Genres = src.Genres
	}
	if len(src.Studios) > 0 {
		dst.Studios = src.Studios
	}
	if len(src.People) > 0 {
		dst.People = src.People
	}
	for sn, pu := range src.SeasonPosters {
		if pu != "" {
			dst.SeasonPosters[sn] = pu
		}
	}
	if src.Rating > 0 {
		dst.Rating = src.Rating
	}
	if src.Status != "" {
		dst.Status = src.Status
	}
	if src.PosterURL != "" {
		dst.PosterURL = src.PosterURL
	}
	if src.BackdropURL != "" {
		dst.BackdropURL = src.BackdropURL
	}
	if src.LogoURL != "" {
		dst.LogoURL = src.LogoURL
	}
	for k, v := range src.ProviderIDs {
		if v != "" {
			dst.ProviderIDs[k] = v
		}
	}
	for k, v := range src.Episodes {
		dst.Episodes[k] = v
	}
	if len(src.Upcoming) > 0 {
		dst.Upcoming = src.Upcoming
	}
	if src.OfficialRating != "" {
		dst.OfficialRating = src.OfficialRating
	}
	if len(src.Tags) > 0 {
		dst.Tags = src.Tags
	}
}

func supplementSeriesMeta(dst, src *SeriesMeta) {
	for k, v := range src.ProviderIDs {
		if v != "" && dst.ProviderIDs[k] == "" {
			dst.ProviderIDs[k] = v
		}
	}
	if dst.Overview == "" && src.Overview != "" {
		dst.Overview = src.Overview
	}
	if dst.Year == 0 && src.Year > 0 {
		dst.Year = src.Year
	}
	if dst.PremiereDate == "" && src.PremiereDate != "" {
		dst.PremiereDate = src.PremiereDate
	}
	if len(dst.Genres) == 0 && len(src.Genres) > 0 {
		dst.Genres = src.Genres
	}
	if len(dst.People) == 0 && len(src.People) > 0 {
		dst.People = src.People
	}
	for sn, pu := range src.SeasonPosters {
		if pu != "" && dst.SeasonPosters[sn] == "" {
			dst.SeasonPosters[sn] = pu
		}
	}
	if dst.PosterURL == "" && src.PosterURL != "" {
		dst.PosterURL = src.PosterURL
	}
	if dst.BackdropURL == "" && src.BackdropURL != "" {
		dst.BackdropURL = src.BackdropURL
	}
	if dst.LogoURL == "" && src.LogoURL != "" {
		dst.LogoURL = src.LogoURL
	}
	for k, v := range src.Episodes {
		if _, exists := dst.Episodes[k]; !exists {
			dst.Episodes[k] = v
		}
	}
	if len(dst.Upcoming) == 0 && len(src.Upcoming) > 0 {
		dst.Upcoming = src.Upcoming
	}
}

func mergeMovieMeta(dst, src *MovieMeta) {
	if src.Title != "" {
		dst.Title = src.Title
	}
	if src.Overview != "" {
		dst.Overview = src.Overview
	}
	if src.Tagline != "" {
		dst.Tagline = src.Tagline
	}
	if src.Year > 0 {
		dst.Year = src.Year
	}
	if src.PremiereDate != "" {
		dst.PremiereDate = src.PremiereDate
	}
	if len(src.Genres) > 0 {
		dst.Genres = src.Genres
	}
	// .nfo values win over remote data; remote only fills the gaps.
	if len(dst.Studios) == 0 && len(src.Studios) > 0 {
		dst.Studios = src.Studios
	}
	if len(dst.Tags) == 0 && len(src.Tags) > 0 {
		dst.Tags = src.Tags
	}
	if dst.OfficialRating == "" && src.OfficialRating != "" {
		dst.OfficialRating = src.OfficialRating
	}
	if len(src.People) > 0 {
		seen := make(map[string]bool, len(dst.People))
		for _, p := range dst.People {
			seen[p.Type+"\x00"+p.Name] = true
		}
		for _, p := range src.People {
			key := p.Type + "\x00" + p.Name
			if p.Name == "" || seen[key] {
				continue
			}
			seen[key] = true
			dst.People = append(dst.People, p)
		}
	}
	if src.Rating > 0 {
		dst.Rating = src.Rating
	}
	if src.PosterURL != "" {
		dst.PosterURL = src.PosterURL
	}
	if src.BackdropURL != "" {
		dst.BackdropURL = src.BackdropURL
	}
	if src.LogoURL != "" {
		dst.LogoURL = src.LogoURL
	}
	for k, v := range src.ProviderIDs {
		if v != "" {
			dst.ProviderIDs[k] = v
		}
	}
}

func absInt(x int) int {
	if x < 0 {
		return -x
	}
	return x
}
