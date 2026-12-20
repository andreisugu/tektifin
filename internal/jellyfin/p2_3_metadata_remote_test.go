package jellyfin

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/andreisugu/tektifin/internal/store"
)

type p23RoundTripFunc func(*http.Request) (*http.Response, error)

func (f p23RoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func p23Route(t *testing.T, env *p15Env, method, target string, body []byte, user *store.User) (*httptest.ResponseRecorder, bool) {
	t.Helper()
	req := httptest.NewRequest(method, target, bytes.NewReader(body))
	req = withAuth(req, user, nil, ClientMeta{})
	trimmed := strings.TrimRight(req.URL.Path, "/")
	if trimmed == "" {
		trimmed = "/"
	}
	low := strings.ToLower(trimmed)
	rec := httptest.NewRecorder()
	handled := env.h.routeP2MetadataRemote(rec, req, splitPath(trimmed), splitPath(low), low)
	return rec, handled
}

func p23MustRoute(t *testing.T, env *p15Env, method, target string, body []byte, user *store.User) *httptest.ResponseRecorder {
	t.Helper()
	rec, handled := p23Route(t, env, method, target, body, user)
	if !handled {
		t.Fatalf("route was not handled: %s %s", method, target)
	}
	return rec
}

func p23SetImageClient(t *testing.T, client *http.Client, allowPrivate bool) {
	t.Helper()
	oldClient := remoteImageHTTPClient
	oldAllow := remoteImageAllowPrivateForTesting.Load()
	remoteImageHTTPClient = client
	remoteImageAllowPrivateForTesting.Store(allowPrivate)
	t.Cleanup(func() {
		remoteImageHTTPClient = oldClient
		remoteImageAllowPrivateForTesting.Store(oldAllow)
	})
}

func p23SetRemoteAPI(t *testing.T, handler http.HandlerFunc) {
	t.Helper()
	oldBase := p2TMDBBaseURL
	oldImageBase := p2TMDBImageBaseURL
	oldClient := p2RemoteAPIHTTPClient
	p2TMDBBaseURL = "https://8.8.8.8/3"
	p2TMDBImageBaseURL = "https://8.8.8.8/images"
	p2RemoteAPIHTTPClient = &http.Client{Transport: p23RoundTripFunc(func(r *http.Request) (*http.Response, error) {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, r)
		return recorder.Result(), nil
	})}
	t.Cleanup(func() {
		p2TMDBBaseURL = oldBase
		p2TMDBImageBaseURL = oldImageBase
		p2RemoteAPIHTTPClient = oldClient
	})
}

func p23ValidPNG(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 2, 3))); err != nil {
		t.Fatalf("encode PNG: %v", err)
	}
	return buf.Bytes()
}

func p23HasProvider(providers []ImageProviderInfo, name string) bool {
	for _, provider := range providers {
		if strings.EqualFold(provider.Name, name) || (strings.EqualFold(name, "TMDB") && strings.EqualFold(provider.Name, "TheMovieDb")) {
			return true
		}
	}
	return false
}

func TestP2_3MetadataEditorContentTypeAndSchema(t *testing.T) {
	env := newP15Env(t)
	rec := p23MustRoute(t, env, http.MethodGet, "/Items/"+env.itemID+"/MetadataEditor", nil, env.admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("metadata editor status = %d body=%s", rec.Code, rec.Body.String())
	}
	var info MetadataEditorInfo
	if err := json.Unmarshal(rec.Body.Bytes(), &info); err != nil {
		t.Fatalf("decode metadata editor: %v", err)
	}
	if len(info.ParentalRatingOptions) != len(localizationParentalRatings) || len(info.Countries) != len(localizationCountries) || len(info.Cultures) != len(localizationCultures) {
		t.Fatalf("localization catalogs were not reused: %+v", info)
	}
	if info.ContentTypeOptions == nil || info.ExternalIdInfos == nil {
		t.Fatalf("metadata editor shape = %+v", info)
	}
	// Official Jellyfin omits ContentType when no per-item override is set.
	if info.ContentType != "" {
		t.Fatalf("metadata editor ContentType = %q, want empty (omitted)", info.ContentType)
	}

	rec = p23MustRoute(t, env, http.MethodPost, "/Items/"+env.itemID+"/ContentType?value=tvshows", nil, env.admin)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("content type update = %d body=%s", rec.Code, rec.Body.String())
	}
	if got, err := env.st.GetItemContentType(env.itemID); err != nil || got != "tvshows" {
		t.Fatalf("stored content type = %q, %v", got, err)
	}
	rec = p23MustRoute(t, env, http.MethodGet, "/Items/"+env.itemID+"/MetadataEditor", nil, env.admin)
	if err := json.Unmarshal(rec.Body.Bytes(), &info); err != nil || info.ContentType != "tvshows" {
		t.Fatalf("override not reflected: %+v, %v", info, err)
	}

	// The OpenAPI name is contentType; value remains accepted for native clients.
	rec = p23MustRoute(t, env, http.MethodPost, "/Items/"+env.itemID+"/ContentType?contentType=movies", nil, env.admin)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("contentType update = %d", rec.Code)
	}
	if got, _ := env.st.GetItemContentType(env.itemID); got != "movies" {
		t.Fatalf("contentType override = %q", got)
	}

	// Official Jellyfin accepts an empty value to clear the override (204).
	rec = p23MustRoute(t, env, http.MethodPost, "/Items/"+env.itemID+"/ContentType", nil, env.admin)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("contentType clear = %d, want 204", rec.Code)
	}
	if got, _ := env.st.GetItemContentType(env.itemID); got != "" {
		t.Fatalf("contentType after clear = %q, want empty", got)
	}

	if rec := p23MustRoute(t, env, http.MethodGet, "/Items/missing/MetadataEditor", nil, env.admin); rec.Code != http.StatusNotFound {
		t.Fatalf("missing item = %d, want 404", rec.Code)
	}
	if rec := p23MustRoute(t, env, http.MethodGet, "/Items/"+env.itemID+"/MetadataEditor", nil, env.viewer); rec.Code != http.StatusForbidden {
		t.Fatalf("viewer metadata editor = %d, want 403", rec.Code)
	}
	if _, handled := p23Route(t, env, http.MethodGet, "/Items/"+env.itemID+"/Other", nil, env.admin); handled {
		t.Fatal("unrelated route was claimed by P2-3")
	}
}

func TestP2_3RemoteImageProvidersAndEmptyResult(t *testing.T) {
	env := newP15Env(t)
	rec := p23MustRoute(t, env, http.MethodGet, "/Items/"+env.itemID+"/RemoteImages/Providers", nil, env.admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("providers status = %d body=%s", rec.Code, rec.Body.String())
	}
	var providers []ImageProviderInfo
	if err := json.Unmarshal(rec.Body.Bytes(), &providers); err != nil || providers == nil {
		t.Fatalf("providers = %#v, %v", providers, err)
	}

	rec = p23MustRoute(t, env, http.MethodGet, "/Items/"+env.itemID+"/RemoteImages?type=Primary&startIndex=0&limit=10&providerName=TMDB&includeAllLanguages=true", nil, env.admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("remote images status = %d body=%s", rec.Code, rec.Body.String())
	}
	var result RemoteImageResult
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatalf("decode remote images: %v", err)
	}
	if result.Images == nil || result.Providers == nil || len(result.Images) != 0 || result.TotalRecordCount != 0 {
		t.Fatalf("keyless remote image result = %+v", result)
	}

	libID := store.DeterministicID("library:p23-anime")
	itemID := store.DeterministicID("series:p23-anime")
	if err := env.st.SyncLibraries([]store.Library{
		{ID: env.libID, Name: "Test", CollectionType: "movies", Prefix: "Test"},
		{ID: libID, Name: "Anime", CollectionType: "tvshows", Prefix: "Anime", IsAnime: true},
	}); err != nil {
		t.Fatalf("sync anime library: %v", err)
	}
	if err := env.st.UpsertItem(&store.Item{ID: itemID, LibraryID: libID, ParentID: libID, Kind: "Series", Name: "Anime"}); err != nil {
		t.Fatalf("upsert anime: %v", err)
	}
	rec = p23MustRoute(t, env, http.MethodGet, "/Items/"+itemID+"/RemoteImages/Providers", nil, env.admin)
	if err := json.Unmarshal(rec.Body.Bytes(), &providers); err != nil || !p23HasProvider(providers, "AniList") {
		t.Fatalf("anime providers = %+v, %v", providers, err)
	}
	env.h.cfg.Secrets.TMDBAPIKey = "p23-test-key"
	rec = p23MustRoute(t, env, http.MethodGet, "/Items/"+env.itemID+"/RemoteImages/Providers", nil, env.admin)
	if err := json.Unmarshal(rec.Body.Bytes(), &providers); err != nil || !p23HasProvider(providers, "TMDB") {
		t.Fatalf("TMDB providers = %+v, %v", providers, err)
	}

	if rec := p23MustRoute(t, env, http.MethodGet, "/Items/missing/RemoteImages", nil, env.admin); rec.Code != http.StatusNotFound {
		t.Fatalf("missing remote images item = %d", rec.Code)
	}
	// Official Jellyfin allows any authenticated user to read RemoteImages/Providers.
	rec = p23MustRoute(t, env, http.MethodGet, "/Items/"+env.itemID+"/RemoteImages/Providers", nil, env.viewer)
	if rec.Code != http.StatusOK {
		t.Fatalf("viewer providers = %d, want 200", rec.Code)
	}
}

func TestP2_3RemoteSearchValidationAndEmptyArrays(t *testing.T) {
	env := newP15Env(t)
	for _, kind := range []string{"BoxSet", "Person", "Trailer"} {
		t.Run(kind, func(t *testing.T) {
			path := "/Items/RemoteSearch/" + kind
			body := []byte(`{"ItemId":"` + env.itemID + `","SearchInfo":{"Name":"Example","Year":2024}}`)
			rec := p23MustRoute(t, env, http.MethodPost, path, body, env.admin)
			if rec.Code != http.StatusOK {
				t.Fatalf("search status = %d body=%s", rec.Code, rec.Body.String())
			}
			var results []RemoteSearchResult
			if err := json.Unmarshal(rec.Body.Bytes(), &results); err != nil || results == nil || len(results) != 0 {
				t.Fatalf("keyless search = %#v, %v", results, err)
			}
			if rec := p23MustRoute(t, env, http.MethodPost, path, []byte(`{"SearchInfo":`), env.admin); rec.Code != http.StatusBadRequest {
				t.Fatalf("malformed search = %d", rec.Code)
			}
			if rec := p23MustRoute(t, env, http.MethodPost, path, []byte(`null`), env.admin); rec.Code != http.StatusBadRequest {
				t.Fatalf("null search = %d", rec.Code)
			}
			large := []byte(`{"SearchInfo":{"Name":"` + strings.Repeat("x", 64*1024) + `"}}`)
			if rec := p23MustRoute(t, env, http.MethodPost, path, large, env.admin); rec.Code != http.StatusBadRequest {
				t.Fatalf("oversized search = %d", rec.Code)
			}
			if rec := p23MustRoute(t, env, http.MethodPost, path, body, env.viewer); rec.Code != http.StatusForbidden {
				t.Fatalf("viewer search = %d", rec.Code)
			}
		})
	}
}

func TestP2_3RemoteImagesTMDBPagination(t *testing.T) {
	env := newP15Env(t)
	env.h.cfg.Secrets.TMDBAPIKey = "p23-test-key"
	it, err := env.st.GetItem(env.itemID, "", false)
	if err != nil {
		t.Fatalf("get item: %v", err)
	}
	it.ProviderIDs = map[string]string{"Tmdb": "123"}
	if err := env.st.UpsertItem(it); err != nil {
		t.Fatalf("set provider id: %v", err)
	}
	p23SetRemoteAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/3/movie/123/images" {
			t.Errorf("TMDB path = %q", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"posters":[{"file_path":"/one.jpg","width":100,"height":200,"iso_639_1":"en"},{"file_path":"/two.jpg","width":300,"height":400},{"file_path":"/french.jpg","iso_639_1":"fr"}],"backdrops":[]}`)
	})
	rec := p23MustRoute(t, env, http.MethodGet, "/Items/"+env.itemID+"/RemoteImages?type=Primary&startIndex=1&limit=1&includeAllLanguages=true", nil, env.admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("TMDB images status = %d body=%s", rec.Code, rec.Body.String())
	}
	var result RemoteImageResult
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatalf("decode TMDB images: %v", err)
	}
	if result.TotalRecordCount != 3 || len(result.Images) != 1 || result.Images[0].Url != "https://8.8.8.8/images/original/two.jpg" || result.Images[0].Width != 300 {
		t.Fatalf("TMDB pagination = %+v", result)
	}
	rec = p23MustRoute(t, env, http.MethodGet, "/Items/"+env.itemID+"/RemoteImages?type=Primary", nil, env.admin)
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil || result.TotalRecordCount != 2 || len(result.Images) != 2 {
		t.Fatalf("default-language images = %+v, %v", result, err)
	}
}

func TestP2_3RemoteSearchTMDBMappings(t *testing.T) {
	env := newP15Env(t)
	env.h.cfg.Secrets.TMDBAPIKey = "p23-test-key"
	p23SetRemoteAPI(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/3/search/collection":
			_, _ = io.WriteString(w, `{"results":[{"id":11,"name":"Collection","overview":"collection overview","poster_path":"/collection.jpg"}]}`)
		case "/3/search/person":
			_, _ = io.WriteString(w, `{"results":[{"id":12,"name":"Person","profile_path":"/person.jpg"}]}`)
		case "/3/search/movie":
			_, _ = io.WriteString(w, `{"results":[{"id":13,"title":"Trailer","release_date":"2024-02-03","backdrop_path":"/trailer.jpg"}]}`)
		default:
			http.NotFound(w, r)
		}
	})
	for _, tc := range []struct {
		kind string
		name string
		id   string
	}{
		{"BoxSet", "Collection", "11"},
		{"Person", "Person", "12"},
		{"Trailer", "Trailer", "13"},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			body := []byte(`{"SearchInfo":{"Name":"` + tc.name + `"}}`)
			rec := p23MustRoute(t, env, http.MethodPost, "/Items/RemoteSearch/"+tc.kind, body, env.admin)
			if rec.Code != http.StatusOK {
				t.Fatalf("search status = %d body=%s", rec.Code, rec.Body.String())
			}
			var results []RemoteSearchResult
			if err := json.Unmarshal(rec.Body.Bytes(), &results); err != nil || len(results) != 1 {
				t.Fatalf("search results = %+v, %v", results, err)
			}
			if results[0].Name != tc.name || results[0].ProviderIds["Tmdb"] != tc.id || results[0].SearchProviderName != "TMDB" || results[0].ImageUrl == "" {
				t.Fatalf("search mapping = %+v", results[0])
			}
		})
	}
}

func TestP2_3DownloadRejectsSSRFAndInvalidURLs(t *testing.T) {
	env := newP15Env(t)
	badURLs := []string{
		"http://127.0.0.1/image",
		"http://localhost/image",
		"http://10.0.0.1/image",
		"http://172.16.0.1/image",
		"http://192.168.1.1/image",
		"http://169.254.169.254/image",
		"http://100.64.0.1/image",
		"http://[::1]/image",
		"http://[fc00::1]/image",
		"http://[fe80::1]/image",
		"ftp://example.com/image",
		"file:///etc/passwd",
		"://bad",
	}
	for _, raw := range badURLs {
		target := "/Items/" + env.itemID + "/RemoteImages/Download?type=Primary&imageUrl=" + url.QueryEscape(raw)
		if rec := p23MustRoute(t, env, http.MethodPost, target, nil, env.admin); rec.Code != http.StatusBadRequest {
			t.Errorf("URL %q status = %d body=%s, want 400", raw, rec.Code, rec.Body.String())
		}
	}
	if rec := p23MustRoute(t, env, http.MethodPost, "/Items/missing/RemoteImages/Download?type=Primary&imageUrl=https%3A%2F%2F8.8.8.8%2Fimage", nil, env.admin); rec.Code != http.StatusNotFound {
		t.Fatalf("missing download item = %d", rec.Code)
	}
	if rec := p23MustRoute(t, env, http.MethodPost, "/Items/"+env.itemID+"/RemoteImages/Download?type=Primary&imageUrl=https%3A%2F%2F8.8.8.8%2Fimage", nil, env.viewer); rec.Code != http.StatusForbidden {
		t.Fatalf("viewer download = %d", rec.Code)
	}
}

func TestP2_3DownloadRejectsOversizeAndBadMagic(t *testing.T) {
	env := newP15Env(t)
	p23SetImageClient(t, &http.Client{Transport: p23RoundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(bytes.Repeat([]byte{0x41}, 4*1024*1024+1))), Request: r}, nil
	})}, false)
	target := "/Items/" + env.itemID + "/RemoteImages/Download?type=Primary&imageUrl=" + url.QueryEscape("https://8.8.8.8/image")
	if rec := p23MustRoute(t, env, http.MethodPost, target, nil, env.admin); rec.Code != http.StatusBadRequest {
		t.Fatalf("oversized download = %d body=%s", rec.Code, rec.Body.String())
	}

	p23SetImageClient(t, &http.Client{Transport: p23RoundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(bytes.Repeat([]byte{0x41}, 64))), Request: r}, nil
	})}, false)
	if rec := p23MustRoute(t, env, http.MethodPost, target, nil, env.admin); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad magic download = %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestP2_3DownloadLocalImagePersistsCacheAndDimensions(t *testing.T) {
	env := newP15Env(t)
	payload := p23ValidPNG(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(payload)
	}))
	defer server.Close()
	p23SetImageClient(t, server.Client(), true)
	target := "/Items/" + env.itemID + "/RemoteImages/Download?type=Primary&imageUrl=" + url.QueryEscape(server.URL+"/image.png")
	rec := p23MustRoute(t, env, http.MethodPost, target, nil, env.admin)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("local download = %d body=%s", rec.Code, rec.Body.String())
	}
	it, err := env.st.GetItem(env.itemID, "", false)
	if err != nil || it.PrimaryImageTag == "" || it.PrimaryImageWidth != 2 || it.PrimaryImageHeight != 3 {
		t.Fatalf("persisted image metadata = %+v, %v", it, err)
	}
	cached, err := os.ReadFile(filepath.Join(env.imagesDir, env.itemID, "Primary.png"))
	if err != nil || !bytes.Equal(cached, payload) {
		t.Fatalf("cached image = %d bytes, %v", len(cached), err)
	}
}

func TestP2_3DownloadAcceptsSupportedMagicFormats(t *testing.T) {
	env := newP15Env(t)
	pngBytes := p23ValidPNG(t)
	webp := append([]byte("RIFF\x24\x00\x00\x00WEBPVP8X"), make([]byte, 32)...)
	gif := append([]byte("GIF89a"), make([]byte, 32)...)
	for _, tc := range []struct {
		name string
		kind string
		data []byte
	}{
		{"jpeg", "Primary", p15JPEG()},
		{"png", "Backdrop", pngBytes},
		{"webp", "Thumb", webp},
		{"gif", "Logo", gif},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p23SetImageClient(t, &http.Client{Transport: p23RoundTripFunc(func(r *http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(tc.data)), Request: r}, nil
			})}, false)
			target := "/Items/" + env.itemID + "/RemoteImages/Download?type=" + tc.kind + "&imageUrl=" + url.QueryEscape("https://8.8.8.8/"+tc.name)
			if rec := p23MustRoute(t, env, http.MethodPost, target, nil, env.admin); rec.Code != http.StatusNoContent {
				t.Fatalf("format download = %d body=%s", rec.Code, rec.Body.String())
			}
		})
	}
}

func TestP2_3WebPDimensions(t *testing.T) {
	data := append([]byte("RIFF\x24\x00\x00\x00WEBPVP8X"), make([]byte, 32)...)
	data[24] = 1 // width minus one: 2
	data[27] = 2 // height minus one: 3
	width, height := p2WebPDimensions(data)
	if width != 2 || height != 3 {
		t.Fatalf("WebP dimensions = %dx%d, want 2x3", width, height)
	}
}

func TestP2_3GIFDimensions(t *testing.T) {
	data := append([]byte("GIF89a"), make([]byte, 32)...)
	data[6], data[8] = 2, 3
	width, height := p2GIFDimensions(data)
	if width != 2 || height != 3 {
		t.Fatalf("GIF dimensions = %dx%d, want 2x3", width, height)
	}
}

func TestP2_3SSRFRedirectAndDialGuards(t *testing.T) {
	if remoteImageHTTPClient.CheckRedirect == nil {
		t.Fatal("remote image client has no redirect guard")
	}
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/private", nil)
	if err := remoteImageHTTPClient.CheckRedirect(req, []*http.Request{req}); err == nil {
		t.Fatal("redirect to loopback was allowed")
	}
	transport, ok := remoteImageHTTPClient.Transport.(*http.Transport)
	if !ok || transport.DialContext == nil {
		t.Fatal("remote image client has no guarded DialContext")
	}
	if conn, err := transport.DialContext(context.Background(), "tcp", "127.0.0.1:80"); err == nil {
		if conn != nil {
			_ = conn.Close()
		}
		t.Fatal("dial to loopback was allowed")
	}
}

func TestP2_3DownloadRejectsPrivateRedirect(t *testing.T) {
	env := newP15Env(t)
	p23SetImageClient(t, &http.Client{Transport: p23RoundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusFound,
			Header:     http.Header{"Location": []string{"http://127.0.0.1/private"}},
			Body:       io.NopCloser(strings.NewReader("")),
			Request:    r,
		}, nil
	})}, false)
	target := "/Items/" + env.itemID + "/RemoteImages/Download?type=Primary&imageUrl=" + url.QueryEscape("https://8.8.8.8/start")
	if rec := p23MustRoute(t, env, http.MethodPost, target, nil, env.admin); rec.Code != http.StatusBadRequest {
		t.Fatalf("private redirect status = %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestP2_3ConcurrentDownloadsPreserveSlots(t *testing.T) {
	env := newP15Env(t)
	jpeg := p15JPEG()
	pngBytes := p23ValidPNG(t)
	arrived := make(chan struct{}, 2)
	release := make(chan struct{})
	p23SetImageClient(t, &http.Client{Transport: p23RoundTripFunc(func(r *http.Request) (*http.Response, error) {
		arrived <- struct{}{}
		<-release
		data := jpeg
		if r.URL.Path == "/png" {
			data = pngBytes
		}
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(data)), Request: r}, nil
	})}, false)

	type download struct {
		kind string
		path string
	}
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for _, tc := range []download{{"Primary", "/jpeg"}, {"Backdrop", "/png"}} {
		wg.Add(1)
		go func(tc download) {
			defer wg.Done()
			target := "/Items/" + env.itemID + "/RemoteImages/Download?type=" + tc.kind + "&imageUrl=" + url.QueryEscape("https://8.8.8.8"+tc.path)
			rec, handled := p23Route(t, env, http.MethodPost, target, nil, env.admin)
			if !handled || rec.Code != http.StatusNoContent {
				errs <- fmt.Errorf("download %s: handled=%v status=%d body=%s", tc.kind, handled, rec.Code, rec.Body.String())
			}
		}(tc)
	}
	<-arrived
	<-arrived
	close(release)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	it, err := env.st.GetItem(env.itemID, "", false)
	if err != nil {
		t.Fatalf("get item after concurrent downloads: %v", err)
	}
	if it.PrimaryImageTag == "" || it.BackdropImageTag == "" {
		t.Fatalf("concurrent downloads lost a slot: primary=%q backdrop=%q", it.PrimaryImageTag, it.BackdropImageTag)
	}
}

func TestP2_3ConcurrentRequestsRaceSafety(t *testing.T) {
	env := newP15Env(t)
	const workers = 12
	var wg sync.WaitGroup
	errs := make(chan error, workers*2)
	for i := 0; i < workers; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			rec, handled := p23Route(t, env, http.MethodGet, "/Items/"+env.itemID+"/MetadataEditor", nil, env.admin)
			if !handled || rec.Code != http.StatusOK {
				errs <- fmt.Errorf("metadata editor: handled=%v status=%d", handled, rec.Code)
			}
		}()
		go func() {
			defer wg.Done()
			rec, handled := p23Route(t, env, http.MethodGet, "/Items/"+env.itemID+"/RemoteImages", nil, env.admin)
			if !handled || rec.Code != http.StatusOK {
				errs <- fmt.Errorf("remote images: handled=%v status=%d", handled, rec.Code)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}
