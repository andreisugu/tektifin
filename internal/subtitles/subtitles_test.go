package subtitles

// A subtitle token is caller-controlled: it names the URL that will be fetched and
// the language tag that becomes a filename on the media share. Both are validated
// here, and every redirect hop re-runs the same host allowlist so a *.strem.io
// response cannot bounce the download to an internal address.

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestIsAllowedSubtitleHost(t *testing.T) {
	allowed := []string{"strem.io", "opensubtitles-v3.strem.io", "V3.STREM.IO", "a.b.strem.io", " strem.io "}
	for _, host := range allowed {
		if !isAllowedSubtitleHost(host) {
			t.Fatalf("rejected legitimate host %q", host)
		}
	}
	// "evilstrem.io" ends with "strem.io" as a substring but is a different domain:
	// a HasSuffix check without the dot boundary would accept it and every sibling.
	rejected := []string{"", "evilstrem.io", "notstrem.io", "strem.io.evil.com", "127.0.0.1", "169.254.169.254", "localhost", "strem.io:443"}
	for _, host := range rejected {
		if isAllowedSubtitleHost(host) {
			t.Fatalf("accepted untrusted host %q", host)
		}
	}
}

func TestSanitizeLang(t *testing.T) {
	cases := map[string]string{
		"../../evil":      "eng",
		"/etc/passwd":     "eng",
		`evil\path`:       "eng",
		"../..":           "eng",
		"en":              "en",
		"ENG":             "eng",
		"  ron  ":         "ron",
		"pt-br":           "pt-br",
		"zh_Hans":         "zh_hans",
		"":                "eng",
		"a":               "eng",
		"waytoolonglang":  "eng",
		"eng srt":         "eng",
		"e.n.g":           "eng",
		"eng;srt":         "eng",
		"sub/../../evil2": "eng",
	}
	for raw, want := range cases {
		if got := SanitizeLang(raw); got != want {
			t.Fatalf("SanitizeLang(%q) = %q, want %q", raw, got, want)
		}
	}
}

// TestDownloadTokenRejectsNonStremHost proves a forged token is refused before any
// request leaves the process, including the "evilstrem.io" suffix bypass.
func TestDownloadTokenRejectsNonStremHost(t *testing.T) {
	c := NewClient()
	for _, target := range []string{
		"https://evilstrem.io/sub.srt",
		"http://169.254.169.254/latest/meta-data/",
		"ftp://opensubtitles-v3.strem.io/sub.srt",
		"file:///etc/passwd",
	} {
		if _, _, err := c.DownloadToken(context.Background(), encodeToken("eng", target)); err == nil {
			t.Fatalf("DownloadToken accepted %q", target)
		}
	}
}

// roundTripFunc lets a test answer the client without any network hop.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// TestDownloadTokenSanitizesLang pins that a token carrying a traversal tag comes
// back with a safe one: the tag becomes "<stem>.<lang>.srt" on the media share.
func TestDownloadTokenSanitizesLang(t *testing.T) {
	c := NewClient()
	const body = "1\n00:00:01,000 --> 00:00:02,000\nHello\n"
	c.httpClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if got := r.URL.Hostname(); got != "opensubtitles-v3.strem.io" {
			return nil, errors.New("unexpected host " + got)
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(body)),
			Header:     http.Header{},
		}, nil
	})

	for _, raw := range []string{"../../evil", "", "en"} {
		lang, data, err := c.DownloadToken(context.Background(), encodeToken(raw, "https://opensubtitles-v3.strem.io/sub.srt"))
		if err != nil {
			t.Fatalf("DownloadToken(%q): %v", raw, err)
		}
		if string(data) != body {
			t.Fatalf("DownloadToken(%q) lost its payload: %q", raw, string(data))
		}
		if !subLangPattern.MatchString(lang) {
			t.Fatalf("DownloadToken(%q) returned unsafe lang %q", raw, lang)
		}
		if strings.ContainsAny(lang, `/\`) || strings.Contains(lang, "..") {
			t.Fatalf("DownloadToken(%q) returned traversal-capable lang %q", raw, lang)
		}
	}

	lang, _, err := c.DownloadToken(context.Background(), encodeToken("../../evil", "https://opensubtitles-v3.strem.io/sub.srt"))
	if err != nil || lang != "eng" {
		t.Fatalf("traversal tag not neutralized: lang=%q err=%v", lang, err)
	}
}

// makeRequest builds the *http.Request a redirect would produce for rawURL.
func makeRequest(t *testing.T, rawURL string) *http.Request {
	t.Helper()
	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatalf("parse %q: %v", rawURL, err)
	}
	return &http.Request{URL: u, Method: http.MethodGet}
}

func TestCheckSubtitleRedirectRejectsForeignHost(t *testing.T) {
	c := NewClient()
	via := []*http.Request{makeRequest(t, "https://opensubtitles-v3.strem.io/sub.srt")}

	bad := []string{
		"https://evilstrem.io/evil.srt",
		"http://169.254.169.254/latest/meta-data/",
		"http://127.0.0.1:8080/internal",
		"ftp://opensubtitles-v3.strem.io/x.srt",
	}
	for _, target := range bad {
		if err := c.httpClient.CheckRedirect(makeRequest(t, target), via); err == nil {
			t.Fatalf("redirect to %q was allowed", target)
		}
	}

	good := []string{
		"https://opensubtitles-v3.strem.io/ok.srt",
		"http://dl.strem.io/ok.srt",
	}
	for _, target := range good {
		if err := c.httpClient.CheckRedirect(makeRequest(t, target), via); err != nil {
			t.Fatalf("redirect to %q was refused: %v", target, err)
		}
	}
}

func TestCheckSubtitleRedirectCapsHops(t *testing.T) {
	c := NewClient()
	hop := makeRequest(t, "https://opensubtitles-v3.strem.io/hop.srt")
	via := make([]*http.Request, maxSubtitleRedirects)
	for i := range via {
		via[i] = hop
	}
	if err := c.httpClient.CheckRedirect(makeRequest(t, "https://opensubtitles-v3.strem.io/final.srt"), via); err == nil {
		t.Fatalf("redirect chain longer than %d hops was allowed", maxSubtitleRedirects)
	}
	if err := c.httpClient.CheckRedirect(makeRequest(t, "https://opensubtitles-v3.strem.io/final.srt"), via[:maxSubtitleRedirects-1]); err != nil {
		t.Fatalf("redirect within the hop budget was refused: %v", err)
	}
}

// TestDownloadTokenRejectsOfflineNetwork pins that the allowlist, not the network,
// is what decides a token is unusable.
func TestDownloadTokenRejectsOfflineNetwork(t *testing.T) {
	c := NewClient()
	_, _, err := c.DownloadToken(context.Background(), "not-base64!!")
	if err == nil {
		t.Fatal("malformed token accepted")
	}
	if !strings.Contains(strings.ToLower(err.Error()), "token") {
		t.Fatalf("unexpected error for a malformed token: %v", err)
	}
	var target *url.Error
	if errors.As(err, &target) {
		t.Fatalf("malformed token reached the network: %v", err)
	}
}
