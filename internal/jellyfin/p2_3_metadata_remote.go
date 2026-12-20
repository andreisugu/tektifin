package jellyfin

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/andreisugu/tektifin/internal/store"
)

const (
	p2RemoteSearchBodyLimit    = 64 * 1024
	p2RemoteImageDownloadLimit = 4 * 1024 * 1024
	p2RemoteAPIResponseLimit   = 1024 * 1024
	p2RemoteImageTimeout       = 10 * time.Second
	p2RemoteImageMaxRedirects  = 5
)

// MetadataEditorInfo matches the Jellyfin 10.10 metadata-editor response.
type MetadataEditorInfo struct {
	ParentalRatingOptions []ParentalRating `json:"ParentalRatingOptions"`
	Countries             []CountryInfo    `json:"Countries"`
	Cultures              []CultureDto     `json:"Cultures"`
	ExternalIdInfos       []ExternalIdInfo `json:"ExternalIdInfos"`
	ContentType           string           `json:"ContentType,omitempty"`
	ContentTypeOptions    []NameValuePair  `json:"ContentTypeOptions"`
}

// NameValuePair is the name/value shape used by collection-type options.
type NameValuePair struct {
	Name  string `json:"Name,omitempty"`
	Value string `json:"Value,omitempty"`
}

// ImageProviderInfo describes one available remote-image provider.
type ImageProviderInfo struct {
	Name            string   `json:"Name"`
	SupportedImages []string `json:"SupportedImages"`
}

// RemoteImageInfo matches Jellyfin's remote-image result entry.
type RemoteImageInfo struct {
	CommunityRating float64 `json:"CommunityRating,omitempty"`
	Height          int     `json:"Height,omitempty"`
	Language        string  `json:"Language,omitempty"`
	ProviderName    string  `json:"ProviderName,omitempty"`
	RatingType      string  `json:"RatingType"`
	ThumbnailUrl    string  `json:"ThumbnailUrl,omitempty"`
	Type            string  `json:"Type"`
	Url             string  `json:"Url,omitempty"`
	VoteCount       int     `json:"VoteCount,omitempty"`
	Width           int     `json:"Width,omitempty"`
}

// RemoteImageResult is always emitted with non-null Images and Providers arrays.
type RemoteImageResult struct {
	Images           []RemoteImageInfo `json:"Images"`
	TotalRecordCount int               `json:"TotalRecordCount"`
	Providers        []string          `json:"Providers"`
}

// RemoteSearchResult matches the fields used by the three remote-search
// endpoints. Optional numeric and object fields are omitted when unset.
type RemoteSearchResult struct {
	AlbumArtist        *RemoteSearchResult  `json:"AlbumArtist,omitempty"`
	Artists            []RemoteSearchResult `json:"Artists,omitempty"`
	ImageUrl           string               `json:"ImageUrl,omitempty"`
	IndexNumber        int                  `json:"IndexNumber,omitempty"`
	IndexNumberEnd     int                  `json:"IndexNumberEnd,omitempty"`
	Name               string               `json:"Name,omitempty"`
	Overview           string               `json:"Overview,omitempty"`
	ParentIndexNumber  int                  `json:"ParentIndexNumber,omitempty"`
	PremiereDate       string               `json:"PremiereDate,omitempty"`
	ProductionYear     int                  `json:"ProductionYear,omitempty"`
	ProviderIds        map[string]string    `json:"ProviderIds,omitempty"`
	SearchProviderName string               `json:"SearchProviderName,omitempty"`
}

// BoxSetInfo is the search portion of BoxSetInfoRemoteSearchQuery.
type BoxSetInfo struct {
	IndexNumber         int               `json:"IndexNumber,omitempty"`
	IsAutomated         bool              `json:"IsAutomated,omitempty"`
	MetadataCountryCode string            `json:"MetadataCountryCode,omitempty"`
	MetadataLanguage    string            `json:"MetadataLanguage,omitempty"`
	Name                string            `json:"Name,omitempty"`
	OriginalTitle       string            `json:"OriginalTitle,omitempty"`
	ParentIndexNumber   int               `json:"ParentIndexNumber,omitempty"`
	Path                string            `json:"Path,omitempty"`
	PremiereDate        string            `json:"PremiereDate,omitempty"`
	ProviderIds         map[string]string `json:"ProviderIds,omitempty"`
	Year                int               `json:"Year,omitempty"`
}

// PersonLookupInfo and TrailerInfo have the same search-info wire shape as
// BoxSetInfo in the 10.10.7 contract.
type PersonLookupInfo = BoxSetInfo
type TrailerInfo = BoxSetInfo

type BoxSetInfoRemoteSearchQuery struct {
	IncludeDisabledProviders bool        `json:"IncludeDisabledProviders"`
	ItemId                   string      `json:"ItemId"`
	SearchInfo               *BoxSetInfo `json:"SearchInfo"`
	SearchProviderName       string      `json:"SearchProviderName"`
}

type PersonLookupInfoRemoteSearchQuery struct {
	IncludeDisabledProviders bool              `json:"IncludeDisabledProviders"`
	ItemId                   string            `json:"ItemId"`
	SearchInfo               *PersonLookupInfo `json:"SearchInfo"`
	SearchProviderName       string            `json:"SearchProviderName"`
}

type TrailerInfoRemoteSearchQuery struct {
	IncludeDisabledProviders bool         `json:"IncludeDisabledProviders"`
	ItemId                   string       `json:"ItemId"`
	SearchInfo               *TrailerInfo `json:"SearchInfo"`
	SearchProviderName       string       `json:"SearchProviderName"`
}

var p2ContentTypeOptions = []NameValuePair{
	{Name: "Movies", Value: "movies"},
	{Name: "TV Shows", Value: "tvshows"},
	{Name: "Music", Value: "music"},
	{Name: "Books", Value: "books"},
	{Name: "Photos", Value: "photos"},
	{Name: "Trailers", Value: "trailers"},
	{Name: "Box Sets", Value: "boxsets"},
	{Name: "Music Videos", Value: "musicvideos"},
}

const p2TMDBProviderName = "TMDB"

var p2TMDBBaseURL = "https://api.themoviedb.org/3"
var p2TMDBImageBaseURL = "https://image.tmdb.org/t/p"

// remoteImageHTTPClient is intentionally package-level so tests can inject a
// transport without changing Handler (whose shared definition is owned by
// another slice). Production callers always use the guarded default client.
var remoteImageHTTPClient = newP2RemoteImageHTTPClient()
var p2RemoteAPIHTTPClient = newP2RemoteImageHTTPClient()

// The test hook is atomic because race tests may exercise requests while it is
// being restored. It is false in production and only bypasses IP policy, never
// URL scheme, body-size, timeout, or magic-byte checks.
var remoteImageAllowPrivateForTesting atomic.Bool

var p2ImageCacheMu sync.Mutex

func newP2RemoteImageTransport() *http.Transport {
	return &http.Transport{
		DialContext:           p2SafeRemoteImageDialContext,
		DisableKeepAlives:     true,
		MaxIdleConns:          0,
		IdleConnTimeout:       0,
		TLSHandshakeTimeout:   p2RemoteImageTimeout,
		ExpectContinueTimeout: time.Second,
	}
}

func newP2RemoteImageHTTPClient() *http.Client {
	client := &http.Client{
		Transport: newP2RemoteImageTransport(),
		Timeout:   p2RemoteImageTimeout,
	}
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= p2RemoteImageMaxRedirects {
			return fmt.Errorf("remote image redirect limit exceeded")
		}
		return p2ValidateRemoteImageURL(req.Context(), req.URL)
	}
	return client
}

func p2MustRemoteImageCIDRs(raw ...string) []*net.IPNet {
	out := make([]*net.IPNet, 0, len(raw))
	for _, value := range raw {
		_, network, err := net.ParseCIDR(value)
		if err == nil {
			out = append(out, network)
		}
	}
	return out
}

var p2RemoteImageBlockedNets = p2MustRemoteImageCIDRs(
	"0.0.0.0/8",
	"100.64.0.0/10", // CGNAT
	"198.18.0.0/15", // benchmark networks
	"240.0.0.0/4",
	"fec0::/10", // deprecated IPv6 site-local
)

func p2RemoteImageIPBlocked(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if ipv4 := ip.To4(); ipv4 != nil {
		ip = ipv4
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsUnspecified() || ip.IsMulticast() {
		return true
	}
	for _, network := range p2RemoteImageBlockedNets {
		if network.Contains(ip) {
			return true
		}
	}
	return false
}

func p2RemoteImageLocalHostname(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	return host == "localhost" || strings.HasSuffix(host, ".localhost")
}

func p2ResolveRemoteImageIPs(ctx context.Context, host string) ([]net.IP, error) {
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if host == "" || p2RemoteImageLocalHostname(host) || strings.Contains(host, "%") {
		return nil, fmt.Errorf("remote image host is not allowed")
	}
	if ip := net.ParseIP(host); ip != nil {
		return []net.IP{ip}, nil
	}
	addresses, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	ips := make([]net.IP, 0, len(addresses))
	for _, address := range addresses {
		if address.IP != nil {
			ips = append(ips, address.IP)
		}
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("remote image host resolved to no addresses")
	}
	return ips, nil
}

func p2CheckRemoteImageURLShape(u *url.URL) error {
	if u == nil || u.Opaque != "" || u.Host == "" || u.User != nil {
		return fmt.Errorf("remote image URL must be an absolute HTTP URL")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return fmt.Errorf("remote image URL scheme is not allowed")
	}
	if u.Hostname() == "" || strings.Contains(u.Hostname(), "%") {
		return fmt.Errorf("remote image URL host is invalid")
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return fmt.Errorf("remote image URL port is invalid")
		}
	}
	return nil
}

func p2ParseRemoteImageURL(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return nil, err
	}
	if err := p2CheckRemoteImageURLShape(u); err != nil {
		return nil, err
	}
	return u, nil
}

func p2ValidateRemoteImageURL(ctx context.Context, u *url.URL) error {
	if err := p2CheckRemoteImageURLShape(u); err != nil {
		return err
	}
	if remoteImageAllowPrivateForTesting.Load() {
		return nil
	}
	ips, err := p2ResolveRemoteImageIPs(ctx, u.Hostname())
	if err != nil {
		return err
	}
	for _, ip := range ips {
		if p2RemoteImageIPBlocked(ip) {
			return fmt.Errorf("remote image host resolves to a blocked address")
		}
	}
	return nil
}

// p2SafeRemoteImageDialContext resolves again at dial time. The pre-request
// check therefore cannot be bypassed by a DNS answer that changes between the
// two lookups, and every address offered by the resolver is checked.
func p2SafeRemoteImageDialContext(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil || port == "" {
		return nil, fmt.Errorf("invalid remote image dial address")
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		return nil, fmt.Errorf("invalid remote image dial port")
	}
	dialer := &net.Dialer{Timeout: p2RemoteImageTimeout}
	if remoteImageAllowPrivateForTesting.Load() {
		return dialer.DialContext(ctx, network, address)
	}
	ips, err := p2ResolveRemoteImageIPs(ctx, host)
	if err != nil {
		return nil, err
	}
	for _, ip := range ips {
		if p2RemoteImageIPBlocked(ip) {
			return nil, fmt.Errorf("remote image dial target is blocked")
		}
	}
	var lastErr error
	for _, ip := range ips {
		conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		if err == nil {
			return conn, nil
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("remote image dial failed")
	}
	return nil, lastErr
}

type p2ValidatingRoundTripper struct {
	base http.RoundTripper
}

func (rt p2ValidatingRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if err := p2ValidateRemoteImageURL(req.Context(), req.URL); err != nil {
		return nil, err
	}
	return rt.base.RoundTrip(req)
}

// p2PrepareRemoteImageHTTPClient clones the injected client so redirect and
// transport policy is applied per request without mutating a shared client.
func p2PrepareRemoteImageHTTPClient(base *http.Client) *http.Client {
	if base == nil {
		base = newP2RemoteImageHTTPClient()
	}
	clone := *base
	if clone.Timeout <= 0 || clone.Timeout > p2RemoteImageTimeout {
		clone.Timeout = p2RemoteImageTimeout
	}
	previousRedirect := clone.CheckRedirect
	clone.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= p2RemoteImageMaxRedirects {
			return fmt.Errorf("remote image redirect limit exceeded")
		}
		if err := p2ValidateRemoteImageURL(req.Context(), req.URL); err != nil {
			return err
		}
		if previousRedirect != nil {
			return previousRedirect(req, via)
		}
		return nil
	}
	switch transport := clone.Transport.(type) {
	case nil:
		clone.Transport = newP2RemoteImageTransport()
	case *http.Transport:
		copied := transport.Clone()
		copied.DialContext = p2SafeRemoteImageDialContext
		// A custom DialTLSContext could bypass the guarded TCP dialer.
		copied.DialTLSContext = nil
		copied.DisableKeepAlives = true
		copied.MaxIdleConns = 0
		clone.Transport = copied
	default:
		clone.Transport = p2ValidatingRoundTripper{base: transport}
	}
	return &clone
}

// p2RemoteGET performs one bounded GET. Both the client and the request context
// have a ten-second ceiling, and the response is read with a hard byte limit.
func p2RemoteGET(ctx context.Context, rawURL string, baseClient *http.Client, maxBytes int64) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, p2RemoteImageTimeout)
	defer cancel()
	if maxBytes <= 0 {
		maxBytes = p2RemoteImageDownloadLimit
	}
	u, err := p2ParseRemoteImageURL(rawURL)
	if err != nil {
		return nil, err
	}
	if err := p2ValidateRemoteImageURL(ctx, u); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Tektifin/1.8")
	client := p2PrepareRemoteImageHTTPClient(baseClient)
	resp, err := client.Do(req)
	if err != nil {
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		return nil, err
	}
	if resp == nil || resp.Body == nil {
		return nil, fmt.Errorf("empty remote image response")
	}
	defer resp.Body.Close()
	if resp.Request != nil && resp.Request.URL != nil {
		if err := p2ValidateRemoteImageURL(ctx, resp.Request.URL); err != nil {
			return nil, err
		}
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("remote image HTTP status %d", resp.StatusCode)
	}
	if resp.ContentLength > maxBytes {
		return nil, fmt.Errorf("remote image response is too large")
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("remote image response is too large")
	}
	return data, nil
}

func p2RequireAdmin(w http.ResponseWriter, r *http.Request) bool {
	u := currentUser(r)
	if u == nil {
		writeAuthChallenge(w)
		return false
	}
	if !u.IsAdmin {
		writeAuthorizationDenied(w)
		return false
	}
	return true
}

func (h *Handler) p2AdminItem(w http.ResponseWriter, r *http.Request, itemID string) (*store.Item, bool) {
	if !p2RequireAdmin(w, r) {
		return nil, false
	}
	if h.store == nil {
		writeWireStatus(w, http.StatusInternalServerError)
		return nil, false
	}
	it, err := h.store.GetItem(store.NormalizeID(itemID), "", false)
	if err != nil {
		writeWireNotFoundProblem(w)
		return nil, false
	}
	return it, true
}

func p2CopyContentTypeOptions() []NameValuePair {
	return append([]NameValuePair{}, p2ContentTypeOptions...)
}

func p2MetadataExternalIDInfos(kind string) []ExternalIdInfo {
	tmdbFormat := "https://www.themoviedb.org/movie/{0}"
	if kind == "Series" || kind == "Season" || kind == "Episode" {
		tmdbFormat = "https://www.themoviedb.org/tv/{0}"
	}
	formats := map[string]string{
		"Imdb":        "https://www.imdb.com/title/{0}",
		"Tmdb":        tmdbFormat,
		"Tvdb":        "https://thetvdb.com/dereferrer/series/{0}",
		"AniList":     "https://anilist.co/anime/{0}",
		"MyAnimeList": "https://myanimelist.net/anime/{0}",
	}
	out := make([]ExternalIdInfo, 0, len(formats))
	for _, key := range []string{"Imdb", "Tmdb", "Tvdb", "AniList", "MyAnimeList"} {
		out = append(out, ExternalIdInfo{
			Name:            externalIDProviderNames[key],
			Key:             key,
			Type:            kind,
			UrlFormatString: formats[key],
		})
	}
	return out
}

func (h *Handler) p2ItemCollectionType(it *store.Item) string {
	if h.store != nil {
		if library, err := h.store.GetLibrary(it.LibraryID); err == nil && library.CollectionType != "" {
			return library.CollectionType
		}
	}
	switch it.Kind {
	case "Movie":
		return "movies"
	case "Series", "Season", "Episode":
		return "tvshows"
	case "BoxSet":
		return "boxsets"
	default:
		return ""
	}
}

func (h *Handler) handleGetMetadataEditorInfo(w http.ResponseWriter, r *http.Request, itemID string) {
	it, ok := h.p2AdminItem(w, r, itemID)
	if !ok {
		return
	}
	// Official Jellyfin omits ContentType entirely when no per-item override
	// is set; it does not fall back to the library collection type.
	contentType, err := h.store.GetItemContentType(it.ID)
	if err != nil {
		writeWireException(w, wireExceptionInternal)
		return
	}
	info := MetadataEditorInfo{
		ParentalRatingOptions: append([]ParentalRating{}, localizationParentalRatings...),
		Countries:             append([]CountryInfo{}, localizationCountries...),
		Cultures:              append([]CultureDto{}, localizationCultures...),
		ExternalIdInfos:       p2MetadataExternalIDInfos(it.Kind),
		ContentType:           contentType,
		ContentTypeOptions:    p2CopyContentTypeOptions(),
	}
	writeJSON(w, http.StatusOK, info)
}

func (h *Handler) handleUpdateItemContentType(w http.ResponseWriter, r *http.Request, itemID string) {
	it, ok := h.p2AdminItem(w, r, itemID)
	if !ok {
		return
	}
	value := strings.TrimSpace(queryAny(r.URL.Query(), "value", "Value", "contentType", "ContentType"))
	// Official Jellyfin accepts an empty value to clear the content-type
	// override and returns 204 No Content. SetItemContentType with an empty
	// string already removes the stored override.
	if err := h.store.SetItemContentType(it.ID, value); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeWireNotFoundProblem(w)
		} else {
			writeWireException(w, wireExceptionArgument)
		}
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) p2IsAnimeItem(it *store.Item) bool {
	if it == nil {
		return false
	}
	if it.ProviderIDs["AniList"] != "" {
		return true
	}
	if h.store != nil {
		if library, err := h.store.GetLibrary(it.LibraryID); err == nil {
			return library.IsAnime
		}
	}
	if h.cfg != nil {
		for _, library := range h.cfg.Libraries {
			if !library.IsAnime || library.Prefix == "" {
				continue
			}
			if library.Name == it.LibraryID || library.Prefix == it.LibraryID ||
				store.DeterministicID("library:"+library.Prefix) == it.LibraryID {
				return true
			}
		}
	}
	return false
}

func (h *Handler) p2RemoteImageProviders(it *store.Item) []ImageProviderInfo {
	out := make([]ImageProviderInfo, 0, 2)
	if h.cfg != nil && h.cfg.GetTMDBKey() != "" {
		out = append(out, ImageProviderInfo{
			Name:            p2TMDBProviderName,
			SupportedImages: []string{"Primary", "Backdrop", "Logo", "Thumb"},
		})
	}
	if h.p2IsAnimeItem(it) {
		out = append(out, ImageProviderInfo{
			Name:            "AniList",
			SupportedImages: []string{"Primary", "Backdrop"},
		})
	}
	return out
}

func (h *Handler) p2RemoteImageProviderNames(it *store.Item) []string {
	providers := h.p2RemoteImageProviders(it)
	out := make([]string, 0, len(providers))
	for _, provider := range providers {
		out = append(out, provider.Name)
	}
	return out
}

func (h *Handler) handleGetRemoteImageProviders(w http.ResponseWriter, r *http.Request, itemID string) {
	u := currentUser(r)
	if u == nil {
		writeAuthChallenge(w)
		return
	}
	if h.store == nil {
		writeWireException(w, wireExceptionInternal)
		return
	}
	it, err := h.store.GetItem(store.NormalizeID(itemID), "", false)
	if err != nil {
		writeWireNotFoundProblem(w)
		return
	}
	writeJSON(w, http.StatusOK, h.p2RemoteImageProviders(it))
}

func p2IsTMDBProvider(name string) bool {
	return strings.EqualFold(strings.TrimSpace(name), "TMDB") ||
		strings.EqualFold(strings.TrimSpace(name), "TheMovieDb") ||
		strings.EqualFold(strings.TrimSpace(name), "TMDb")
}

func p2CanonicalRemoteImageType(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", true
	}
	if kind := store.CanonicalImageType(raw); kind != "" {
		return kind, true
	}
	switch strings.ToLower(raw) {
	case "poster":
		return "Primary", true
	case "still":
		return "Thumb", true
	default:
		return "", false
	}
}

type p2TMDBImage struct {
	FilePath    string  `json:"file_path"`
	Width       int     `json:"width"`
	Height      int     `json:"height"`
	VoteAverage float64 `json:"vote_average"`
	VoteCount   int     `json:"vote_count"`
	Language    string  `json:"iso_639_1"`
}

func p2TMDBURL(path string, parameters map[string]string) string {
	base := strings.TrimRight(p2TMDBBaseURL, "/") + path
	query := make(url.Values, len(parameters))
	for key, value := range parameters {
		query.Set(key, value)
	}
	return base + "?" + query.Encode()
}

func p2TMDBImageURL(path, size string) string {
	if path == "" {
		return ""
	}
	return strings.TrimRight(p2TMDBImageBaseURL, "/") + "/" + size + "/" + strings.TrimPrefix(path, "/")
}

func p2TMDBItemID(it *store.Item) string {
	if it == nil {
		return ""
	}
	id := strings.TrimSpace(it.ProviderIDs["Tmdb"])
	if id == "" {
		return ""
	}
	for _, r := range id {
		if r < '0' || r > '9' {
			return ""
		}
	}
	return id
}

func (h *Handler) p2FetchTMDBImages(ctx context.Context, it *store.Item, wantedType string) []RemoteImageInfo {
	out := make([]RemoteImageInfo, 0)
	key := ""
	if h.cfg != nil {
		key = h.cfg.GetTMDBKey()
	}
	id := p2TMDBItemID(it)
	if key == "" || id == "" {
		return out
	}
	endpoint := "/tv/" + id + "/images"
	switch it.Kind {
	case "Movie":
		endpoint = "/movie/" + id + "/images"
	case "BoxSet":
		endpoint = "/collection/" + id + "/images"
	}
	raw, err := p2RemoteGET(ctx, p2TMDBURL(endpoint, map[string]string{"api_key": key}), p2RemoteAPIHTTPClient, p2RemoteAPIResponseLimit)
	if err != nil {
		return out
	}
	var payload struct {
		Posters   []p2TMDBImage `json:"posters"`
		Backdrops []p2TMDBImage `json:"backdrops"`
		Logos     []p2TMDBImage `json:"logos"`
		Stills    []p2TMDBImage `json:"stills"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return out
	}
	appendImages := func(images []p2TMDBImage, imageType string) {
		if wantedType != "" && wantedType != imageType {
			return
		}
		for _, image := range images {
			out = append(out, RemoteImageInfo{
				CommunityRating: image.VoteAverage,
				Height:          image.Height,
				Language:        image.Language,
				ProviderName:    p2TMDBProviderName,
				RatingType:      "User",
				ThumbnailUrl:    p2TMDBImageURL(image.FilePath, "w500"),
				Type:            imageType,
				Url:             p2TMDBImageURL(image.FilePath, "original"),
				VoteCount:       image.VoteCount,
				Width:           image.Width,
			})
		}
	}
	appendImages(payload.Posters, "Primary")
	appendImages(payload.Backdrops, "Backdrop")
	appendImages(payload.Logos, "Logo")
	appendImages(payload.Stills, "Thumb")
	return out
}

func (h *Handler) handleGetRemoteImages(w http.ResponseWriter, r *http.Request, itemID string) {
	it, ok := h.p2AdminItem(w, r, itemID)
	if !ok {
		return
	}
	wantedType, valid := p2CanonicalRemoteImageType(queryAny(r.URL.Query(), "type", "Type"))
	if !valid {
		writeWireException(w, wireExceptionArgument)
		return
	}
	providerName := strings.TrimSpace(queryAny(r.URL.Query(), "providerName", "ProviderName"))
	includeAllLanguages := false
	if raw := queryAny(r.URL.Query(), "includeAllLanguages", "IncludeAllLanguages"); raw != "" {
		parsed, err := strconv.ParseBool(raw)
		if err != nil {
			writeWireException(w, wireExceptionArgument)
			return
		}
		includeAllLanguages = parsed
	}
	images := make([]RemoteImageInfo, 0)
	if providerName == "" || p2IsTMDBProvider(providerName) {
		images = h.p2FetchTMDBImages(r.Context(), it, wantedType)
	}
	if !includeAllLanguages {
		filtered := images[:0]
		for _, image := range images {
			if image.Language == "" || strings.EqualFold(image.Language, "en") {
				filtered = append(filtered, image)
			}
		}
		images = filtered
	}
	total := len(images)
	start := queryInt(r.URL.Query(), 0, "startIndex", "StartIndex")
	if start < 0 {
		start = 0
	}
	if start > total {
		start = total
	}
	limit := queryInt(r.URL.Query(), 20, "limit", "Limit")
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	end := start + limit
	if end > total {
		end = total
	}
	paged := append([]RemoteImageInfo{}, images[start:end]...)
	if paged == nil {
		paged = make([]RemoteImageInfo, 0)
	}
	writeJSON(w, http.StatusOK, RemoteImageResult{
		Images:           paged,
		TotalRecordCount: total,
		Providers:        h.p2RemoteImageProviderNames(it),
	})
}

func p2RemoteImageExtension(data []byte) (string, bool) {
	switch {
	case len(data) >= 3 && data[0] == 0xff && data[1] == 0xd8 && data[2] == 0xff:
		return ".jpg", true
	case len(data) >= 8 && bytes.Equal(data[:8], []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}):
		return ".png", true
	case len(data) >= 12 && bytes.Equal(data[:4], []byte("RIFF")) && bytes.Equal(data[8:12], []byte("WEBP")):
		return ".webp", true
	case len(data) >= 6 && (bytes.Equal(data[:6], []byte("GIF87a")) || bytes.Equal(data[:6], []byte("GIF89a"))):
		return ".gif", true
	default:
		return "", false
	}
}

func p2WebPDimensions(data []byte) (int, int) {
	if len(data) < 30 {
		return 0, 0
	}
	chunk := string(data[12:16])
	switch chunk {
	case "VP8X":
		width := 1 + (int(data[24]) | int(data[25])<<8 | int(data[26])<<16)
		height := 1 + (int(data[27]) | int(data[28])<<8 | int(data[29])<<16)
		return width, height
	case "VP8 ":
		if data[23] != 0x9d || data[24] != 0x01 || data[25] != 0x2a {
			return 0, 0
		}
		width := (int(data[26]) | int(data[27])<<8) & 0x3fff
		height := (int(data[28]) | int(data[29])<<8) & 0x3fff
		return width, height
	case "VP8L":
		if data[20] != 0x2f {
			return 0, 0
		}
		bits := uint32(data[21]) | uint32(data[22])<<8 | uint32(data[23])<<16 | uint32(data[24])<<24
		return 1 + int(bits&0x3fff), 1 + int((bits>>14)&0x3fff)
	default:
		return 0, 0
	}
}

func p2GIFDimensions(data []byte) (int, int) {
	if len(data) < 10 {
		return 0, 0
	}
	width := int(data[6]) | int(data[7])<<8
	height := int(data[8]) | int(data[9])<<8
	if width <= 0 || height <= 0 {
		return 0, 0
	}
	return width, height
}

func p2RemoteImageDimensions(data []byte, extension string) (int, int) {
	if extension == ".webp" {
		if width, height := p2WebPDimensions(data); width > 0 && height > 0 {
			return width, height
		}
	}
	if extension == ".gif" {
		if width, height := p2GIFDimensions(data); width > 0 && height > 0 {
			return width, height
		}
	}
	config, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || config.Width <= 0 || config.Height <= 0 {
		return 0, 0
	}
	return config.Width, config.Height
}

func p2SafeP2CacheID(id string) bool {
	if id == "" || len(id) > 128 {
		return false
	}
	for _, r := range id {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') ||
			(r >= '0' && r <= '9') || r == '_' || r == '-' {
			continue
		}
		return false
	}
	return true
}

func p2WriteRemoteImageCache(imagesDir, itemID, kind, extension string, data []byte) (string, error) {
	if !p2SafeP2CacheID(itemID) || imagesDir == "" {
		return "", fmt.Errorf("unsafe image cache path")
	}
	dir := filepath.Join(imagesDir, itemID)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(dir, ".p2-remote-image-*")
	if err != nil {
		return "", err
	}
	tmpName := tmp.Name()
	defer func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}()
	if _, err := tmp.Write(data); err != nil {
		return "", err
	}
	if err := tmp.Chmod(0o640); err != nil {
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	destination := filepath.Join(dir, kind+extension)
	if err := os.Rename(tmpName, destination); err != nil {
		return "", err
	}
	for _, oldExtension := range []string{".jpg", ".png", ".webp", ".gif"} {
		if oldExtension != extension {
			_ = os.Remove(filepath.Join(dir, kind+oldExtension))
		}
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:4]), nil
}

func (h *Handler) p2PersistRemoteImage(it *store.Item, kind, extension string, data []byte, width, height int) error {
	if h.cfg == nil || h.store == nil {
		return fmt.Errorf("image cache is not configured")
	}
	p2ImageCacheMu.Lock()
	defer p2ImageCacheMu.Unlock()
	latest, err := h.store.GetItem(it.ID, "", false)
	if err != nil {
		return err
	}
	tag, err := p2WriteRemoteImageCache(h.cfg.ImagesDir(), latest.ID, kind, extension, data)
	if err != nil {
		return err
	}
	applyItemImageTag(latest, kind, tag, "", width, height)
	return h.store.UpsertItem(latest)
}

func (h *Handler) handleDownloadRemoteImage(w http.ResponseWriter, r *http.Request, itemID string) {
	it, ok := h.p2AdminItem(w, r, itemID)
	if !ok {
		return
	}
	if h.cfg == nil {
		writeWireStatus(w, http.StatusServiceUnavailable)
		return
	}
	kind, valid := p2CanonicalRemoteImageType(queryAny(r.URL.Query(), "type", "Type"))
	if !valid || kind == "" {
		writeWireException(w, wireExceptionArgument)
		return
	}
	rawURL := strings.TrimSpace(queryAny(r.URL.Query(), "imageUrl", "ImageUrl"))
	if rawURL == "" {
		writeWireException(w, wireExceptionArgument)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), p2RemoteImageTimeout)
	defer cancel()
	data, err := p2RemoteGET(ctx, rawURL, remoteImageHTTPClient, p2RemoteImageDownloadLimit)
	if err != nil || len(data) < 32 {
		writeWireException(w, wireExceptionArgument)
		return
	}
	extension, ok := p2RemoteImageExtension(data)
	if !ok {
		writeWireException(w, wireExceptionArgument)
		return
	}
	width, height := p2RemoteImageDimensions(data, extension)
	if err := h.p2PersistRemoteImage(it, kind, extension, data, width, height); err != nil {
		writeWireException(w, wireExceptionInternal)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func p2DecodeRemoteSearchBody(r *http.Request, destination any) bool {
	if r.Body == nil {
		return false
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, p2RemoteSearchBodyLimit+1))
	if err != nil || len(raw) == 0 || len(raw) > p2RemoteSearchBodyLimit {
		return false
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return false
	}
	return json.Unmarshal(trimmed, destination) == nil
}

func p2RemoteSearchYear(date string) int {
	if len(date) < 4 {
		return 0
	}
	year, err := strconv.Atoi(date[:4])
	if err != nil {
		return 0
	}
	return year
}

func (h *Handler) p2RemoteSearch(ctx context.Context, itemID, name, originalName string, year int, kind, providerName string) []RemoteSearchResult {
	out := make([]RemoteSearchResult, 0)
	key := ""
	if h.cfg != nil {
		key = h.cfg.GetTMDBKey()
	}
	if key == "" || (providerName != "" && !p2IsTMDBProvider(providerName)) {
		return out
	}
	name = strings.TrimSpace(name)
	if name == "" {
		name = strings.TrimSpace(originalName)
	}
	if name == "" && itemID != "" && h.store != nil {
		if it, err := h.store.GetItem(store.NormalizeID(itemID), "", false); err == nil {
			name = strings.TrimSpace(it.Name)
			if year == 0 {
				year = it.Year
			}
		}
	}
	if name == "" {
		return out
	}
	endpoint := "/search/movie"
	switch kind {
	case "boxset":
		endpoint = "/search/collection"
	case "person":
		endpoint = "/search/person"
	}
	parameters := map[string]string{"api_key": key, "query": name}
	if year > 0 && kind != "person" && kind != "boxset" {
		parameters["year"] = strconv.Itoa(year)
	}
	raw, err := p2RemoteGET(ctx, p2TMDBURL(endpoint, parameters), p2RemoteAPIHTTPClient, p2RemoteAPIResponseLimit)
	if err != nil {
		return out
	}
	var payload struct {
		Results []struct {
			ID           int    `json:"id"`
			Name         string `json:"name"`
			Title        string `json:"title"`
			Overview     string `json:"overview"`
			ReleaseDate  string `json:"release_date"`
			FirstAirDate string `json:"first_air_date"`
			ProfilePath  string `json:"profile_path"`
			PosterPath   string `json:"poster_path"`
			BackdropPath string `json:"backdrop_path"`
		} `json:"results"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return out
	}
	for i, result := range payload.Results {
		if i >= 20 {
			break
		}
		resultName := result.Name
		if resultName == "" {
			resultName = result.Title
		}
		date := result.ReleaseDate
		if date == "" {
			date = result.FirstAirDate
		}
		productionYear := p2RemoteSearchYear(date)
		if productionYear == 0 {
			productionYear = year
		}
		imagePath := result.ProfilePath
		if imagePath == "" {
			imagePath = result.PosterPath
		}
		if imagePath == "" {
			imagePath = result.BackdropPath
		}
		out = append(out, RemoteSearchResult{
			Name:               resultName,
			Overview:           result.Overview,
			PremiereDate:       date,
			ProductionYear:     productionYear,
			ImageUrl:           p2TMDBImageURL(imagePath, "w500"),
			ProviderIds:        map[string]string{"Tmdb": strconv.Itoa(result.ID)},
			SearchProviderName: p2TMDBProviderName,
		})
	}
	return out
}

func (h *Handler) handleGetBoxSetRemoteSearchResults(w http.ResponseWriter, r *http.Request) {
	if !p2RequireAdmin(w, r) {
		return
	}
	var body BoxSetInfoRemoteSearchQuery
	if !p2DecodeRemoteSearchBody(r, &body) {
		writeWireRequestValidationProblem(w)
		return
	}
	name, original, year := "", "", 0
	if body.SearchInfo != nil {
		name, original, year = body.SearchInfo.Name, body.SearchInfo.OriginalTitle, body.SearchInfo.Year
	}
	writeJSON(w, http.StatusOK, h.p2RemoteSearch(r.Context(), body.ItemId, name, original, year, "boxset", body.SearchProviderName))
}

func (h *Handler) handleGetPersonRemoteSearchResults(w http.ResponseWriter, r *http.Request) {
	if !p2RequireAdmin(w, r) {
		return
	}
	var body PersonLookupInfoRemoteSearchQuery
	if !p2DecodeRemoteSearchBody(r, &body) {
		writeWireRequestValidationProblem(w)
		return
	}
	name, original, year := "", "", 0
	if body.SearchInfo != nil {
		name, original, year = body.SearchInfo.Name, body.SearchInfo.OriginalTitle, body.SearchInfo.Year
	}
	writeJSON(w, http.StatusOK, h.p2RemoteSearch(r.Context(), body.ItemId, name, original, year, "person", body.SearchProviderName))
}

func (h *Handler) handleGetTrailerRemoteSearchResults(w http.ResponseWriter, r *http.Request) {
	if !p2RequireAdmin(w, r) {
		return
	}
	var body TrailerInfoRemoteSearchQuery
	if !p2DecodeRemoteSearchBody(r, &body) {
		writeWireRequestValidationProblem(w)
		return
	}
	name, original, year := "", "", 0
	if body.SearchInfo != nil {
		name, original, year = body.SearchInfo.Name, body.SearchInfo.OriginalTitle, body.SearchInfo.Year
	}
	writeJSON(w, http.StatusOK, h.p2RemoteSearch(r.Context(), body.ItemId, name, original, year, "trailer", body.SearchProviderName))
}

// routeP2MetadataRemote is the P2-3 dispatch hook. The shared handlers.go
// dispatcher is intentionally not edited by this slice; the integrator calls
// this hook from its authenticated route switch.
func (h *Handler) routeP2MetadataRemote(w http.ResponseWriter, r *http.Request, segs, lowSegs []string, lowerTrim string) bool {
	if len(lowSegs) == 0 || lowSegs[0] != "items" {
		return false
	}
	itemID := ""
	if len(segs) > 1 {
		itemID = segs[1]
	} else if len(lowSegs) > 1 {
		itemID = lowSegs[1]
	}
	methodNotAllowed := func() bool {
		writeWireException(w, wireExceptionMethodNotAllowed)
		return true
	}

	if len(lowSegs) == 3 && lowSegs[2] == "metadataeditor" {
		if r.Method != http.MethodGet {
			return methodNotAllowed()
		}
		h.handleGetMetadataEditorInfo(w, r, itemID)
		return true
	}
	if len(lowSegs) == 3 && lowSegs[2] == "contenttype" {
		if r.Method != http.MethodPost {
			return methodNotAllowed()
		}
		h.handleUpdateItemContentType(w, r, itemID)
		return true
	}
	if len(lowSegs) == 4 && lowSegs[2] == "remoteimages" && lowSegs[3] == "providers" {
		if r.Method != http.MethodGet {
			return methodNotAllowed()
		}
		h.handleGetRemoteImageProviders(w, r, itemID)
		return true
	}
	if len(lowSegs) == 3 && lowSegs[2] == "remoteimages" {
		if r.Method != http.MethodGet {
			return methodNotAllowed()
		}
		h.handleGetRemoteImages(w, r, itemID)
		return true
	}
	if len(lowSegs) == 4 && lowSegs[2] == "remoteimages" && lowSegs[3] == "download" {
		if r.Method != http.MethodPost {
			return methodNotAllowed()
		}
		h.handleDownloadRemoteImage(w, r, itemID)
		return true
	}
	if len(lowSegs) == 3 && lowSegs[1] == "remotesearch" {
		if r.Method != http.MethodPost {
			return methodNotAllowed()
		}
		switch lowSegs[2] {
		case "boxset":
			h.handleGetBoxSetRemoteSearchResults(w, r)
		case "person":
			h.handleGetPersonRemoteSearchResults(w, r)
		case "trailer":
			h.handleGetTrailerRemoteSearchResults(w, r)
		default:
			return false
		}
		return true
	}
	_ = lowerTrim
	return false
}
