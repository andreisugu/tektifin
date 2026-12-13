package subtitles

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Result represents a remote subtitle match returned to Jellyfin clients.
type Result struct {
	Token    string // URL-safe opaque token encoding lang|url (validated against *.strem.io on download)
	ID       string
	Lang     string
	URL      string
	Encoding string
}

// Client queries keyless OpenSubtitles v3 Stremio JSON endpoints on demand (zero idle RAM).
type Client struct {
	httpClient *http.Client
	baseURL    string
}

// maxSubtitleRedirects caps how many hops a subtitle download may follow, so a
// redirect loop cannot hold a request open until the client timeout.
const maxSubtitleRedirects = 5

// NewClient constructs a keyless subtitle client.
func NewClient() *Client {
	c := &Client{
		httpClient: &http.Client{Timeout: 12 * time.Second},
		baseURL:    "https://opensubtitles-v3.strem.io",
	}
	c.httpClient.CheckRedirect = c.checkSubtitleRedirect
	return c
}

// isAllowedSubtitleHost accepts only strem.io and its subdomains. A plain
// HasSuffix(host, "strem.io") would also accept "evilstrem.io".
func isAllowedSubtitleHost(host string) bool {
	host = strings.ToLower(strings.TrimSpace(host))
	if host == "" {
		return false
	}
	return host == "strem.io" || strings.HasSuffix(host, ".strem.io")
}

// checkSubtitleRedirect re-applies the host allowlist on every hop. Validating
// only the token's URL would let a *.strem.io response 302 the download to an
// internal address or an attacker host.
func (c *Client) checkSubtitleRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= maxSubtitleRedirects {
		return fmt.Errorf("subtitle redirect exceeded %d hops", maxSubtitleRedirects)
	}
	u := req.URL
	if u == nil || (u.Scheme != "https" && u.Scheme != "http") || !isAllowedSubtitleHost(u.Hostname()) {
		return fmt.Errorf("subtitle redirect target must be *.strem.io")
	}
	return nil
}

// subLangPattern is the only shape a subtitle language tag may take. The tag
// becomes a filename suffix on the media share, so "/", "\", "." and spaces are
// all rejected rather than escaped.
var subLangPattern = regexp.MustCompile(`^[a-z0-9_-]{2,12}$`)

// SanitizeLang normalizes a client- or provider-supplied language tag into the
// safe shape used as a sidecar filename suffix, falling back to "eng".
func SanitizeLang(raw string) string {
	l := strings.ToLower(strings.TrimSpace(raw))
	if !subLangPattern.MatchString(l) {
		return "eng"
	}
	return l
}

// Search queries OpenSubtitles v3 by IMDb ID and optional season/episode, prioritizing preferredLang.
func (c *Client) Search(ctx context.Context, imdbID string, season, episode int, preferredLang string) ([]Result, error) {
	id := strings.TrimSpace(imdbID)
	if id == "" {
		return nil, fmt.Errorf("imdb_id is required for subtitle search")
	}
	if !strings.HasPrefix(id, "tt") {
		id = "tt" + id
	}
	var endpoint string
	if season > 0 && episode > 0 {
		endpoint = fmt.Sprintf("%s/subtitles/series/%s:%d:%d.json", c.baseURL, url.PathEscape(id), season, episode)
	} else {
		endpoint = fmt.Sprintf("%s/subtitles/movie/%s.json", c.baseURL, url.PathEscape(id))
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Tektifin/1.1")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("opensubtitles HTTP %d", resp.StatusCode)
	}

	var out struct {
		Subtitles []struct {
			ID          string `json:"id"`
			Lang        string `json:"lang"`
			URL         string `json:"url"`
			SubEncoding string `json:"SubEncoding"`
		} `json:"subtitles"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out); err != nil {
		return nil, err
	}

	want := normalizeSubLang(preferredLang)
	var list []Result
	for _, s := range out.Subtitles {
		if s.URL == "" {
			continue
		}
		lang := normalizeSubLang(s.Lang)
		if want != "" && want != "all" && lang != want {
			continue
		}
		tok := encodeToken(lang, s.URL)
		list = append(list, Result{
			Token:    tok,
			ID:       s.ID,
			Lang:     lang,
			URL:      s.URL,
			Encoding: s.SubEncoding,
		})
	}
	// If strict language filter returned nothing, return top English/Romanian/all so user isn't empty-handed.
	if len(list) == 0 && want != "" {
		for _, s := range out.Subtitles {
			if s.URL == "" {
				continue
			}
			lang := normalizeSubLang(s.Lang)
			list = append(list, Result{
				Token:    encodeToken(lang, s.URL),
				ID:       s.ID,
				Lang:     lang,
				URL:      s.URL,
				Encoding: s.SubEncoding,
			})
		}
	}

	sort.SliceStable(list, func(i, j int) bool {
		return rankLang(list[i].Lang, want) < rankLang(list[j].Lang, want)
	})
	if len(list) > 25 {
		list = list[:25]
	}
	return list, nil
}

// DownloadToken decodes a subtitle token, enforces *.strem.io SSRF allowlist, and downloads the .srt payload.
func (c *Client) DownloadToken(ctx context.Context, token string) (lang string, data []byte, err error) {
	lang, rawURL, err := decodeToken(token)
	if err != nil {
		return "", nil, err
	}
	// The decoded language becomes a filename segment on the share, so a token
	// carrying "../../evil" must never reach the caller.
	lang = SanitizeLang(lang)
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || !isAllowedSubtitleHost(u.Hostname()) {
		return "", nil, fmt.Errorf("subtitle URL host must be *.strem.io")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", nil, err
	}
	req.Header.Set("User-Agent", "Tektifin/1.1")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", nil, fmt.Errorf("subtitle download HTTP %d", resp.StatusCode)
	}
	data, err = io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	return lang, data, err
}

func encodeToken(lang, rawURL string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(lang + "|" + rawURL))
}

func decodeToken(tok string) (string, string, error) {
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(tok))
	if err != nil {
		return "", "", fmt.Errorf("invalid subtitle token")
	}
	parts := strings.SplitN(string(raw), "|", 2)
	if len(parts) != 2 || parts[1] == "" {
		return "", "", fmt.Errorf("malformed subtitle token")
	}
	return parts[0], parts[1], nil
}

func normalizeSubLang(l string) string {
	l = strings.ToLower(strings.TrimSpace(l))
	switch l {
	case "en", "eng":
		return "eng"
	case "ro", "ron", "rum":
		return "ron"
	case "ja", "jp", "jpn":
		return "jpn"
	case "es", "spa":
		return "spa"
	case "fr", "fra", "fre":
		return "fra"
	case "de", "deu", "ger":
		return "deu"
	default:
		return l
	}
}

func rankLang(l, want string) int {
	if want != "" && l == want {
		return 0
	}
	switch l {
	case "eng":
		return 1
	case "ron":
		return 2
	default:
		return 3
	}
}
