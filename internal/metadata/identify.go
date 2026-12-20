package metadata

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// ParseSeriesNFO extracts local tvshow.nfo overrides (title, plot, mpaa, genres, tags, studios, ProviderIDs).
func ParseSeriesNFO(raw []byte) *SeriesMeta {
	if len(raw) == 0 {
		return nil
	}
	var doc struct {
		Title         string   `xml:"title"`
		OriginalTitle string   `xml:"originaltitle"`
		Year          int      `xml:"year"`
		Plot          string   `xml:"plot"`
		Rating        float64  `xml:"rating"`
		MPAA          string   `xml:"mpaa"`
		Premiered     string   `xml:"premiered"`
		Status        string   `xml:"status"`
		Genres        []string `xml:"genre"`
		Studios       []string `xml:"studio"`
		Tags          []string `xml:"tag"`
		IMDbID        string   `xml:"imdbid"`
		TVDBID        string   `xml:"tvdbid"`
		TMDBID        string   `xml:"tmdbid"`
	}
	if xml.Unmarshal(raw, &doc) != nil {
		return nil
	}
	if doc.Title == "" && doc.Plot == "" && doc.IMDbID == "" && doc.TVDBID == "" {
		return nil
	}
	pids := map[string]string{}
	if strings.HasPrefix(doc.IMDbID, "tt") {
		pids["Imdb"] = doc.IMDbID
	}
	if doc.TVDBID != "" {
		pids["Tvdb"] = strings.TrimSpace(doc.TVDBID)
	}
	if doc.TMDBID != "" {
		pids["Tmdb"] = strings.TrimSpace(doc.TMDBID)
	}
	return &SeriesMeta{
		Title:          strings.TrimSpace(doc.Title),
		OriginalName:   strings.TrimSpace(doc.OriginalTitle),
		Overview:       strings.TrimSpace(doc.Plot),
		Year:           doc.Year,
		PremiereDate:   strings.TrimSpace(doc.Premiered),
		Genres:         doc.Genres,
		Studios:        doc.Studios,
		Tags:           doc.Tags,
		OfficialRating: strings.TrimSpace(doc.MPAA),
		Rating:         doc.Rating,
		Status:         strings.TrimSpace(doc.Status),
		ProviderIDs:    pids,
		SeasonPosters:  map[int]string{},
		Episodes:       map[string]EpisodeMeta{},
	}
}

// ParseEpisodeNFO extracts a Kodi/Jellyfin <episodedetails> sidecar (title, plot, aired, rating, season, episode, mpaa).
// Official 10.10.7 reads <mpaa> from episode-level NFOs (digest-pinned probe Q2/S2),
// so an mpaa-only sidecar is a valid document too.
func ParseEpisodeNFO(raw []byte) *EpisodeMeta {
	if len(raw) == 0 {
		return nil
	}
	var doc struct {
		Title   string  `xml:"title"`
		Plot    string  `xml:"plot"`
		Aired   string  `xml:"aired"`
		Rating  float64 `xml:"rating"`
		Season  int     `xml:"season"`
		Episode int     `xml:"episode"`
		MPAA    string  `xml:"mpaa"`
	}
	if xml.Unmarshal(raw, &doc) != nil {
		return nil
	}
	if doc.Title == "" && doc.Plot == "" && doc.Aired == "" && strings.TrimSpace(doc.MPAA) == "" {
		return nil
	}
	return &EpisodeMeta{
		Title:          strings.TrimSpace(doc.Title),
		Overview:       strings.TrimSpace(doc.Plot),
		PremiereDate:   strings.TrimSpace(doc.Aired),
		Rating:         doc.Rating,
		SeasonNum:      doc.Season,
		EpisodeNum:     doc.Episode,
		OfficialRating: strings.TrimSpace(doc.MPAA),
	}
}

// SearchRemoteSeries returns ranked candidates from TVMaze + AniList for in-app Jellyfin "Identify".
func (f *Fetcher) SearchRemoteSeries(ctx context.Context, query string, isAnime bool) ([]RemoteSearchCandidate, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, nil
	}
	var out []RemoteSearchCandidate

	// 1. Keyless TVMaze multi-result search
	u := fmt.Sprintf("%s/search/shows?q=%s", f.tvmazeBase, url.QueryEscape(query))
	if req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil); err == nil {
		req.Header.Set("User-Agent", "Tektifin/1.2")
		if resp, err := f.httpClient.Do(req); err == nil {
			defer resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				var rows []struct {
					Show struct {
						ID        int    `json:"id"`
						Name      string `json:"name"`
						Premiered string `json:"premiered"`
						Summary   string `json:"summary"`
						Externals struct {
							IMDb    string `json:"imdb"`
							TheTVDB int    `json:"thetvdb"`
						} `json:"externals"`
						Image *struct {
							Medium   string `json:"medium"`
							Original string `json:"original"`
						} `json:"image"`
					} `json:"show"`
				}
				if json.NewDecoder(io.LimitReader(resp.Body, 512*1024)).Decode(&rows) == nil {
					for i, r := range rows {
						if i >= 6 {
							break
						}
						yr := 0
						if len(r.Show.Premiered) >= 4 {
							yr, _ = strconv.Atoi(r.Show.Premiered[:4])
						}
						img := ""
						if r.Show.Image != nil {
							img = r.Show.Image.Medium
							if img == "" {
								img = r.Show.Image.Original
							}
						}
						pids := map[string]string{"TVMaze": strconv.Itoa(r.Show.ID)}
						if r.Show.Externals.IMDb != "" {
							pids["Imdb"] = r.Show.Externals.IMDb
						}
						if r.Show.Externals.TheTVDB > 0 {
							pids["Tvdb"] = strconv.Itoa(r.Show.Externals.TheTVDB)
						}
						out = append(out, RemoteSearchCandidate{
							Name:        r.Show.Name,
							Year:        yr,
							Overview:    stripHTML(r.Show.Summary),
							ImageURL:    img,
							Provider:    "TVMaze",
							ProviderIDs: pids,
						})
					}
				}
			}
		}
	}

	// 2. Keyless AniList multi-result search (always helpful for anime or Japanese shows!)
	if isAnime || len(out) < 3 {
		const gql = `query ($search: String) {
			Page(page: 1, perPage: 5) {
				media(search: $search, type: ANIME, sort: [SEARCH_MATCH, POPULARITY_DESC]) {
					id idMal
					title { english romaji }
					description(asHtml: false)
					seasonYear
					coverImage { large }
				}
			}
		}`
		body, _ := json.Marshal(map[string]any{"query": gql, "variables": map[string]string{"search": query}})
		if req, err := http.NewRequestWithContext(ctx, http.MethodPost, f.anilistURL, bytes.NewReader(body)); err == nil {
			req.Header.Set("Content-Type", "application/json")
			if resp, err := f.httpClient.Do(req); err == nil {
				defer resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					var res struct {
						Data struct {
							Page struct {
								Media []struct {
									ID    int `json:"id"`
									IDMal int `json:"idMal"`
									Title struct {
										English string `json:"english"`
										Romaji  string `json:"romaji"`
									} `json:"title"`
									Description string `json:"description"`
									SeasonYear  int    `json:"seasonYear"`
									CoverImage  struct {
										Large string `json:"large"`
									} `json:"coverImage"`
								} `json:"media"`
							} `json:"Page"`
						} `json:"data"`
					}
					if json.NewDecoder(io.LimitReader(resp.Body, 256*1024)).Decode(&res) == nil {
						for _, m := range res.Data.Page.Media {
							title := m.Title.English
							if title == "" {
								title = m.Title.Romaji
							}
							pids := map[string]string{"AniList": strconv.Itoa(m.ID)}
							if m.IDMal > 0 {
								pids["MyAnimeList"] = strconv.Itoa(m.IDMal)
							}
							out = append(out, RemoteSearchCandidate{
								Name:        title,
								Year:        m.SeasonYear,
								Overview:    stripHTML(m.Description),
								ImageURL:    m.CoverImage.Large,
								Provider:    "AniList",
								ProviderIDs: pids,
							})
						}
					}
				}
			}
		}
	}

	return out, nil
}

// SearchRemoteMovies returns ranked movie candidates from TMDB (if key set) or keyless IMDb suggestions.
func (f *Fetcher) SearchRemoteMovies(ctx context.Context, query string, year int) ([]RemoteSearchCandidate, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, nil
	}
	var out []RemoteSearchCandidate

	if f.tmdbKeyFn != nil {
		if key := strings.TrimSpace(f.tmdbKeyFn()); key != "" {
			u := fmt.Sprintf("%s/search/movie?api_key=%s&query=%s", f.tmdbBase, url.QueryEscape(key), url.QueryEscape(query))
			if year > 0 {
				u += fmt.Sprintf("&year=%d", year)
			}
			if req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil); err == nil {
				if resp, err := f.httpClient.Do(req); err == nil {
					defer resp.Body.Close()
					if resp.StatusCode == http.StatusOK {
						var sr struct {
							Results []struct {
								ID          int    `json:"id"`
								Title       string `json:"title"`
								Overview    string `json:"overview"`
								ReleaseDate string `json:"release_date"`
								PosterPath  string `json:"poster_path"`
							} `json:"results"`
						}
						if json.NewDecoder(io.LimitReader(resp.Body, 256*1024)).Decode(&sr) == nil {
							for i, r := range sr.Results {
								if i >= 6 {
									break
								}
								yr := 0
								if len(r.ReleaseDate) >= 4 {
									yr, _ = strconv.Atoi(r.ReleaseDate[:4])
								}
								img := ""
								if r.PosterPath != "" {
									img = "https://image.tmdb.org/t/p/w500" + r.PosterPath
								}
								out = append(out, RemoteSearchCandidate{
									Name:        r.Title,
									Year:        yr,
									Overview:    r.Overview,
									ImageURL:    img,
									Provider:    "TMDB",
									ProviderIDs: map[string]string{"Tmdb": strconv.Itoa(r.ID)},
								})
							}
						}
					}
				}
			}
		}
	}

	// Keyless IMDb Suggestion fallback
	if len(out) == 0 {
		first := "a"
		for _, r := range strings.ToLower(query) {
			if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
				first = string(r)
				break
			}
		}
		u := fmt.Sprintf("%s/%s/%s.json", f.imdbSugBase, first, url.PathEscape(strings.ToLower(query)))
		if req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil); err == nil {
			req.Header.Set("User-Agent", "Mozilla/5.0 Tektifin/1.2")
			if resp, err := f.httpClient.Do(req); err == nil {
				defer resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					var res struct {
						D []struct {
							ID string `json:"id"`
							L  string `json:"l"`
							Y  int    `json:"y"`
							I  *struct {
								ImageURL string `json:"imageUrl"`
							} `json:"i"`
						} `json:"d"`
					}
					if json.NewDecoder(io.LimitReader(resp.Body, 256*1024)).Decode(&res) == nil {
						for _, d := range res.D {
							if !strings.HasPrefix(d.ID, "tt") {
								continue
							}
							img := ""
							if d.I != nil && d.I.ImageURL != "" {
								img = strings.Replace(d.I.ImageURL, "._V1_.jpg", "._V1_UX600_.jpg", 1)
							}
							out = append(out, RemoteSearchCandidate{
								Name:        d.L,
								Year:        d.Y,
								ImageURL:    img,
								Provider:    "IMDb",
								ProviderIDs: map[string]string{"Imdb": d.ID},
							})
							if len(out) >= 6 {
								break
							}
						}
					}
				}
			}
		}
	}
	return out, nil
}
