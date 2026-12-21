package jellyfin

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/andreisugu/tektifin/internal/config"
	"github.com/andreisugu/tektifin/internal/metadata"
	"github.com/andreisugu/tektifin/internal/storage"
	"github.com/andreisugu/tektifin/internal/store"
)

//go:embed testdata/jellyfin-10.10.7/golden/tier1.json
var tier1FixtureBytes []byte

//go:embed testdata/jellyfin-10.10.7/golden/allowlist.json
var tier1AllowlistBytes []byte

type tier1Fixture struct {
	SchemaVersion int                   `json:"schemaVersion"`
	Provenance    tier1Provenance       `json:"provenance"`
	Credentials   map[string]tier1Creds `json:"credentials"`
	Scenarios     []tier1Scenario       `json:"scenarios"`
}

type tier1Creds struct {
	Username  string `json:"username"`
	Password  string `json:"password"`
	Synthetic bool   `json:"synthetic"`
}

type tier1Provenance struct {
	SpecVersion     string `json:"specVersion"`
	SpecSHA256      string `json:"specSha256"`
	Image           string `json:"image"`
	ImageDigest     string `json:"imageDigest"`
	PinnedImageRef  string `json:"pinnedImageRef"`
	Engine          string `json:"engine"`
	Harness         string `json:"harness"`
	ScenarioVersion string `json:"scenarioVersion"`
	CapturedAt      string `json:"capturedAt"`
	Redaction       struct {
		RulesVersion string   `json:"rulesVersion"`
		Rules        []string `json:"rules"`
	} `json:"redaction"`
}

type tier1Scenario struct {
	ID          string      `json:"id"`
	Description string      `json:"description"`
	Steps       []tier1Step `json:"steps"`
}

type tier1Step struct {
	ID           string                `json:"id"`
	Description  string                `json:"description"`
	Method       string                `json:"method"`
	Path         string                `json:"path"`
	Headers      map[string]string     `json:"headers"`
	Body         *tier1RequestBody     `json:"body"`
	Capture      map[string]string     `json:"capture"`
	CaptureItems map[string]string     `json:"captureItems"`
	ShapeDepth   int                   `json:"shapeDepth"`
	ValueChecks  []tier1ValueCheck     `json:"valueChecks"`
	Response     tier1RecordedResponse `json:"response"`
}

type tier1RequestBody struct {
	Type        string `json:"type"`
	Value       any    `json:"value"`
	ContentType string `json:"contentType"`
}

type tier1ValueCheck struct {
	Path   string `json:"path"`
	Equals any    `json:"equals"`
}

type tier1RecordedResponse struct {
	Status      int     `json:"status"`
	ContentType *string `json:"contentType"`
	BodyKind    string  `json:"bodyKind"`
	Body        any     `json:"body"`
}

type tier1Divergence struct {
	Reason           string
	AllowStatus      bool
	AllowContentType bool
	AllowBody        bool
	AllowMissingKeys []string
	AllowExtraKeys   []string
}

func tier1LoadKnownDivergences(t *testing.T) map[string]tier1Divergence {
	t.Helper()
	var file struct {
		SchemaVersion int `json:"schemaVersion"`
		Divergences   []struct {
			Step             string   `json:"step"`
			Reason           string   `json:"reason"`
			AllowStatus      bool     `json:"allowStatus"`
			AllowContentType bool     `json:"allowContentType"`
			AllowBody        bool     `json:"allowBody"`
			AllowMissingKeys []string `json:"allowMissingKeys"`
			AllowExtraKeys   []string `json:"allowExtraKeys"`
		} `json:"divergences"`
	}
	if err := json.Unmarshal(tier1AllowlistBytes, &file); err != nil {
		t.Fatalf("decode Tier 1 divergence allowlist: %v", err)
	}
	if file.SchemaVersion != 1 {
		t.Fatalf("allowlist schemaVersion = %d, want 1", file.SchemaVersion)
	}
	out := make(map[string]tier1Divergence, len(file.Divergences))
	for _, item := range file.Divergences {
		if item.Step == "" || strings.TrimSpace(item.Reason) == "" {
			t.Fatalf("allowlist entry missing step/reason: %+v", item)
		}
		if _, exists := out[item.Step]; exists {
			t.Fatalf("duplicate allowlist entry %q", item.Step)
		}
		out[item.Step] = tier1Divergence{
			Reason:           item.Reason,
			AllowStatus:      item.AllowStatus,
			AllowContentType: item.AllowContentType,
			AllowBody:        item.AllowBody,
			AllowMissingKeys: item.AllowMissingKeys,
			AllowExtraKeys:   item.AllowExtraKeys,
		}
	}
	return out
}

func TestTier1FixtureProvenanceAndBudget(t *testing.T) {
	t.Parallel()
	var fixture tier1Fixture
	if err := json.Unmarshal(tier1FixtureBytes, &fixture); err != nil {
		t.Fatalf("decode Tier 1 fixture: %v", err)
	}
	if fixture.SchemaVersion != 1 {
		t.Fatalf("schemaVersion = %d, want 1", fixture.SchemaVersion)
	}
	prov := fixture.Provenance
	if prov.SpecVersion != "10.10.7" || prov.SpecSHA256 != tier0SpecSHA256 {
		t.Fatalf("unexpected spec provenance: %+v", prov)
	}
	if prov.Engine != "podman-rootful" || prov.Harness != "scripts/jellyfin-harness.py" {
		t.Fatalf("unexpected capture engine/harness: %+v", prov)
	}
	if prov.ImageDigest == "" || !strings.HasPrefix(prov.ImageDigest, "sha256:") {
		t.Fatalf("missing image digest: %+v", prov)
	}
	if !strings.Contains(prov.PinnedImageRef, "@"+prov.ImageDigest) {
		t.Fatalf("pinnedImageRef %q does not contain digest %q", prov.PinnedImageRef, prov.ImageDigest)
	}
	if prov.Redaction.RulesVersion == "" || len(prov.Redaction.Rules) == 0 {
		t.Fatalf("redaction provenance missing: %+v", prov.Redaction)
	}
	if prov.CapturedAt == "" {
		t.Fatal("capturedAt missing")
	}
	if fixture.Credentials["admin"].Synthetic != true || fixture.Credentials["admin"].Username != "admin" ||
		fixture.Credentials["viewer"].Synthetic != true || fixture.Credentials["viewer"].Username != "viewer" {
		t.Fatalf("fixture credentials must be synthetic and match the harness: %+v", fixture.Credentials)
	}
	if len(tier1FixtureBytes) > 2*1024*1024 {
		t.Fatalf("Tier 1 fixture is %d bytes, exceeds 2 MiB budget", len(tier1FixtureBytes))
	}

	var manifest tier0Manifest
	if err := json.Unmarshal(tier0ManifestBytes, &manifest); err != nil {
		t.Fatalf("decode manifest: %v", err)
	}
	if manifest.FixtureImageDigest == nil || *manifest.FixtureImageDigest != prov.ImageDigest {
		t.Fatalf("manifest fixtureImageDigest = %v, want %q", manifest.FixtureImageDigest, prov.ImageDigest)
	}
	sum := sha256.Sum256(tier1FixtureBytes)
	wantHash := "golden/tier1.json:sha256:" + fmt.Sprintf("%x", sum)
	allowlistSum := sha256.Sum256(tier1AllowlistBytes)
	wantAllowlistHash := "golden/allowlist.json:sha256:" + fmt.Sprintf("%x", allowlistSum)
	foundHash, foundAllowlistHash := false, false
	for _, entry := range manifest.FixtureHashes {
		if entry == wantHash {
			foundHash = true
		}
		if entry == wantAllowlistHash {
			foundAllowlistHash = true
		}
	}
	if !foundHash {
		t.Fatalf("manifest fixtureHashes = %v, want %q", manifest.FixtureHashes, wantHash)
	}
	if !foundAllowlistHash {
		t.Fatalf("manifest fixtureHashes = %v, want %q", manifest.FixtureHashes, wantAllowlistHash)
	}
	scenarioIDs := map[string]bool{}
	for _, scenario := range fixture.Scenarios {
		if scenarioIDs[scenario.ID] {
			t.Fatalf("duplicate scenario %q", scenario.ID)
		}
		scenarioIDs[scenario.ID] = true
		if len(scenario.Steps) == 0 {
			t.Fatalf("scenario %q has no steps", scenario.ID)
		}
	}
	// Snapshot the fixture template count so accidental truncation is obvious.
	// Keep the pre-P2 fixture readable while allowing its v13 recapture.
	wantScenarios, knownVersion := map[string]int{
		"tier1-scenarios-v12": 10,
		"tier1-scenarios-v13": 15,
		"tier1-scenarios-v14": 17,
	}[prov.ScenarioVersion]
	if !knownVersion {
		t.Fatalf("unexpected scenario version %q", prov.ScenarioVersion)
	}
	if len(fixture.Scenarios) != wantScenarios {
		t.Fatalf("scenarios = %d, want %d", len(fixture.Scenarios), wantScenarios)
	}
}

func tier1Substitute(input string, variables map[string]string) (string, error) {
	re := regexp.MustCompile(`\{\{([A-Za-z0-9_]+)\}\}`)
	var missing string
	out := re.ReplaceAllStringFunc(input, func(match string) string {
		name := match[2 : len(match)-2]
		value, ok := variables[name]
		if !ok {
			missing = name
			return match
		}
		return value
	})
	if missing != "" {
		return "", fmt.Errorf("unbound fixture variable {{%s}}", missing)
	}
	return out, nil
}

func tier1SubstituteValue(value any, variables map[string]string) (any, error) {
	switch v := value.(type) {
	case string:
		return tier1Substitute(v, variables)
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			sub, err := tier1SubstituteValue(item, variables)
			if err != nil {
				return nil, err
			}
			out[i] = sub
		}
		return out, nil
	case map[string]any:
		out := make(map[string]any, len(v))
		for key, item := range v {
			sub, err := tier1SubstituteValue(item, variables)
			if err != nil {
				return nil, err
			}
			out[key] = sub
		}
		return out, nil
	default:
		return value, nil
	}
}

func tier1JSONPath(value any, path string) (any, error) {
	if path == "" || path == "$" {
		return value, nil
	}
	current := value
	for _, part := range strings.Split(path, ".") {
		switch typed := current.(type) {
		case map[string]any:
			next, ok := typed[part]
			if !ok {
				return nil, fmt.Errorf("path segment %q missing", part)
			}
			current = next
		case []any:
			index, err := strconv.Atoi(part)
			if err != nil || index < 0 || index >= len(typed) {
				return nil, fmt.Errorf("invalid array index %q", part)
			}
			current = typed[index]
		default:
			return nil, fmt.Errorf("path segment %q on %T", part, current)
		}
	}
	return current, nil
}

func tier1MediaType(header string) string {
	if header == "" {
		return ""
	}
	part := strings.TrimSpace(strings.Split(header, ";")[0])
	return strings.ToLower(part)
}

func tier1Kind(value any) string {
	switch value.(type) {
	case nil:
		return "null"
	case bool:
		return "boolean"
	case float64:
		return "number"
	case string:
		return "string"
	case []any:
		return "array"
	case map[string]any:
		return "object"
	default:
		return fmt.Sprintf("%T", value)
	}
}

type tier1ShapeDiff struct {
	missingKeys  []string
	extraKeys    []string
	kindMismatch []string
	lengthDiff   []string
}

func tier1CompareShape(expected, actual any, depth int, path string, diff *tier1ShapeDiff) {
	if depth <= 0 {
		return
	}
	switch exp := expected.(type) {
	case map[string]any:
		act, ok := actual.(map[string]any)
		if !ok {
			diff.kindMismatch = append(diff.kindMismatch, fmt.Sprintf("%s: expected object, got %s", tier1DisplayPath(path), tier1Kind(actual)))
			return
		}
		for key := range exp {
			if _, exists := act[key]; !exists {
				diff.missingKeys = append(diff.missingKeys, tier1JoinKey(path, key))
			}
		}
		for key := range act {
			if _, exists := exp[key]; !exists {
				diff.extraKeys = append(diff.extraKeys, tier1JoinKey(path, key))
			}
		}
		for key, expVal := range exp {
			actVal, exists := act[key]
			if !exists {
				continue
			}
			childPath := tier1JoinKey(path, key)
			if depth > 1 {
				tier1CompareShape(expVal, actVal, depth-1, childPath, diff)
			} else if tier1Kind(expVal) != tier1Kind(actVal) {
				diff.kindMismatch = append(diff.kindMismatch, fmt.Sprintf("%s: expected %s, got %s", tier1DisplayPath(childPath), tier1Kind(expVal), tier1Kind(actVal)))
			}
		}
	case []any:
		act, ok := actual.([]any)
		if !ok {
			diff.kindMismatch = append(diff.kindMismatch, fmt.Sprintf("%s: expected array, got %s", tier1DisplayPath(path), tier1Kind(actual)))
			return
		}
		if len(exp) != len(act) {
			diff.lengthDiff = append(diff.lengthDiff, fmt.Sprintf("%s: expected %d items, got %d", tier1DisplayPath(path), len(exp), len(act)))
		}
		for i := 0; i < len(exp) && i < len(act); i++ {
			tier1CompareShape(exp[i], act[i], depth, fmt.Sprintf("%s[%d]", path, i), diff)
		}
	default:
		if tier1Kind(expected) != tier1Kind(actual) {
			diff.kindMismatch = append(diff.kindMismatch, fmt.Sprintf("%s: expected %s, got %s", tier1DisplayPath(path), tier1Kind(expected), tier1Kind(actual)))
		}
	}
}

func tier1DisplayPath(path string) string {
	if path == "" {
		return "$"
	}
	return "$" + path
}

func tier1JoinKey(path, key string) string {
	if path == "" {
		return key
	}
	return path + "." + key
}

func seedTier1VideoStream(t *testing.T, st *store.Store, itemID string, frameRate float64) {
	t.Helper()
	if err := st.ReplaceMediaStreams(itemID, []store.MediaStream{{
		StreamIndex: 0, StreamType: "Video", Codec: "h264", Language: "und",
		Width: 64, Height: 64, BitDepth: 8, FrameRate: frameRate,
		VideoRange: "SDR", VideoRangeType: "SDR", IsDefault: true,
	}}); err != nil {
		t.Fatalf("seed video stream %s: %v", itemID, err)
	}
}

func seedTier1TVFixture(t *testing.T, st *store.Store, libraryID string) {
	t.Helper()
	for seriesIndex, seriesName := range []string{"Probe Show 1", "Probe Show 2"} {
		seriesNumber := seriesIndex + 1
		// Mirror the capture fixture (scripts/jellyfin-harness.py
		// generate_tv_fixture): the first series carries a direct TV-14 rating
		// from its tvshow.nfo <mpaa>. UpsertItem derives parental_level own-wins
		// with series fallback, so the unrated season and episodes seeded below
		// inherit it exactly like official 10.10.7 (digest-pinned probe Q1/Q2).
		seriesRating := ""
		if seriesName == "Probe Show 1" {
			seriesRating = "TV-14"
		}
		seriesDir := fmt.Sprintf("%s (2024)", seriesName)
		seriesKey := "TV/" + seriesDir
		seriesID := store.DeterministicID("series:" + seriesKey)
		seasonID := store.DeterministicID("season:" + seriesKey + ":S1")
		if err := st.UpsertItem(&store.Item{
			ID: seriesID, LibraryID: libraryID, ParentID: libraryID, Kind: "Series",
			Name: seriesName, SortName: store.SortName(seriesName), Year: 2024,
			Status: "Continuing", Overview: "Disposable parity series.",
			OfficialRating: seriesRating,
			ProviderIDs: map[string]string{
				"Imdb": fmt.Sprintf("tt9999999%d", seriesNumber),
				"Tmdb": fmt.Sprintf("99999900%d", seriesNumber),
				"Tvdb": fmt.Sprintf("99999910%d", seriesNumber),
			},
		}); err != nil {
			t.Fatalf("seed series %s: %v", seriesName, err)
		}
		if err := st.UpsertItem(&store.Item{
			ID: seasonID, LibraryID: libraryID, ParentID: seriesID, SeriesID: seriesID,
			Kind: "Season", Name: "Season 1", SeasonNum: 1,
		}); err != nil {
			t.Fatalf("seed season %s: %v", seriesName, err)
		}
		upcoming := make([]store.UpcomingEpisode, 0, 1)
		for episodeIndex, aired := range []string{"2024-01-01", "2024-01-08", "2099-01-01"} {
			episodeNumber := episodeIndex + 1
			title := fmt.Sprintf("P%dE%d", seriesNumber, episodeNumber)
			relPath := fmt.Sprintf("TV/%s/Season 01/%s - S01E%02d.mp4", seriesDir, seriesName, episodeNumber)
			episodeID := store.DeterministicID("episode:" + relPath)
			if err := st.UpsertItem(&store.Item{
				ID: episodeID, LibraryID: libraryID,
				ParentID: seasonID, SeriesID: seriesID, SeasonID: seasonID,
				Kind: "Episode", Name: title, SortName: store.SortName(title), RelPath: relPath,
				SizeBytes: 1024, Container: "mp4", SeasonNum: 1, EpisodeNum: episodeNumber,
				RuntimeTicks: 310 * 10_000_000, PremiereDate: aired, Overview: "Disposable parity episode.",
			}); err != nil {
				t.Fatalf("seed episode %s: %v", title, err)
			}
			seedTier1VideoStream(t, st, episodeID, 1)
			if aired == "2099-01-01" {
				upcoming = append(upcoming, store.UpcomingEpisode{
					SeasonNum: 1, EpisodeNum: episodeNumber, Name: title,
					Overview: "Disposable parity episode.", AirDate: aired,
				})
			}
		}
		if err := st.ReplaceUpcomingForSeries(seriesID, seriesName, upcoming); err != nil {
			t.Fatalf("seed upcoming %s: %v", seriesName, err)
		}
	}
}

func TestTier1GoldenFixtureReplay(t *testing.T) {
	t.Parallel()
	tier1KnownDivergences := tier1LoadKnownDivergences(t)
	var fixture tier1Fixture
	if err := json.Unmarshal(tier1FixtureBytes, &fixture); err != nil {
		t.Fatalf("decode Tier 1 fixture: %v", err)
	}

	root := t.TempDir()
	media := filepath.Join(root, "media")
	data := filepath.Join(root, "data")
	images := filepath.Join(data, "images")
	for _, dir := range []string{media, images} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}
	local, err := storage.NewLocalFS(media)
	if err != nil {
		t.Fatalf("NewLocalFS: %v", err)
	}
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	serverID, err := st.GetOrCreateServerID()
	if err != nil {
		t.Fatalf("server ID: %v", err)
	}
	cfg := config.DefaultConfig()
	cfg.ServerName = "Tektifin"
	cfg.DataDir = data
	cfg.MediaDir = media
	cfg.Libraries = nil
	if fixture.Provenance.ScenarioVersion == "tier1-scenarios-v13" {
		// Mirror the capture server's library config for physical-path capture.
		cfg.Libraries = []config.LibraryConfig{
			{Name: "Movies", CollectionType: "movies", Prefix: "Movies"},
			{Name: "TV", CollectionType: "tvshows", Prefix: "TV"},
		}
	}
	fetcher := metadata.NewFetcher(images, nil)
	h := NewHandler(cfg, st, local, fetcher, nil, serverID)
	t.Cleanup(h.Close)
	if _, err := st.CreateUser(
		fixture.Credentials["admin"].Username,
		fixture.Credentials["admin"].Password,
		true,
		"auto",
	); err != nil {
		t.Fatalf("create admin: %v", err)
	}
	libraryID := store.DeterministicID("library:Movies")
	tvLibraryID := store.DeterministicID("library:TV")
	if err := st.SyncLibraries([]store.Library{
		{ID: libraryID, Name: "Movies", CollectionType: "movies", Prefix: "Movies"},
		{ID: tvLibraryID, Name: "TV", CollectionType: "tvshows", Prefix: "TV"},
	}); err != nil {
		t.Fatalf("seed libraries: %v", err)
	}
	if err := st.UpsertItem(&store.Item{
		ID: store.DeterministicID("movie:Fixture"), LibraryID: libraryID, ParentID: libraryID,
		Kind: "Movie", Name: "Fixture", OriginalTitle: "Fixture", RelPath: "Movies/Fixture (2024)/Fixture (2024).mp4",
		Year: 2024, OfficialRating: "PG-13", Genres: []string{"Action", "Drama"},
		Tags: []string{"fixture"}, Overview: "Synthetic parity fixture.",
		ProviderIDs:  map[string]string{"Imdb": "tt99999990", "Tmdb": "999999900"},
		RuntimeTicks: 10_000_000, Container: "mp4", SizeBytes: 1024,
	}); err != nil {
		t.Fatalf("seed movie: %v", err)
	}
	seedTier1VideoStream(t, st, store.DeterministicID("movie:Fixture"), 5)
	seedTier1TVFixture(t, st, tvLibraryID)
	server := httptest.NewServer(h)
	t.Cleanup(server.Close)
	client := &http.Client{
		Timeout: 20 * time.Second,
		Transport: &http.Transport{
			DisableCompression: true,
		},
	}

	usedDivergences := map[string]bool{}
	for _, scenario := range fixture.Scenarios {
		variables := map[string]string{}
		for _, step := range scenario.Steps {
			key := scenario.ID + "/" + step.ID
			step := step
			t.Run(key, func(t *testing.T) {
				status, headers, rawBody, parsed, err := tier1ExecuteStep(server.URL, client, step, variables)
				if err != nil {
					t.Fatalf("execute: %v", err)
				}
				actualContentType := strings.ToLower(tier1MediaType(headers.Get("Content-Type")))
				_, normalizedValue := tier1NormalizeBody(actualContentType, rawBody, parsed, step.Path)
				checkValue := parsed
				if checkValue == nil {
					checkValue = normalizedValue
				}
				// Value checks apply to the same normalized body captured offline,
				// including binary hash/size objects for image responses.
				for _, check := range step.ValueChecks {
					if checkValue == nil {
						t.Fatalf("value check %q: response has no normalized body (status %d body %q)", check.Path, status, string(rawBody))
					}
					actual, err := tier1JSONPath(checkValue, check.Path)
					if err != nil {
						t.Fatalf("value check %q failed to resolve: %v", check.Path, err)
					}
					if !reflect.DeepEqual(actual, check.Equals) {
						t.Fatalf("value check %q = %#v, want %#v", check.Path, actual, check.Equals)
					}
				}
				rule, hasRule := tier1KnownDivergences[key]
				diverged := false
				if status != step.Response.Status {
					if !hasRule || !rule.AllowStatus {
						t.Fatalf("status = %d, official fixture = %d (body=%q)", status, step.Response.Status, string(rawBody))
					}
					diverged = true
				}
				wantContentType := ""
				if step.Response.ContentType != nil {
					wantContentType = strings.ToLower(*step.Response.ContentType)
				}
				if actualContentType != wantContentType {
					if !hasRule || !rule.AllowContentType {
						t.Fatalf("content-type = %q, official fixture = %q", actualContentType, wantContentType)
					}
					diverged = true
				}
				actualBodyKind, actualBody := tier1NormalizeBody(actualContentType, rawBody, parsed, step.Path)
				if actualBodyKind != step.Response.BodyKind {
					if !hasRule || !rule.AllowBody {
						t.Fatalf("body kind = %q (%q), official fixture = %q", actualBodyKind, string(rawBody), step.Response.BodyKind)
					}
					diverged = true
					if diverged {
						usedDivergences[key] = true
					}
					return
				}
				if hasRule && rule.AllowBody {
					// Known body divergence: still verify value checks above, then
					// accept body differences. Shape parity does not count as a
					// divergence just because volatile values (e.g. traceId) differ.
					switch actualBodyKind {
					case "text":
						if actualBody != step.Response.Body {
							diverged = true
						}
					case "json":
						depth := step.ShapeDepth
						if depth <= 0 {
							depth = 1
						}
						diff := &tier1ShapeDiff{}
						tier1CompareShape(step.Response.Body, actualBody, depth, "", diff)
						if len(diff.missingKeys)+len(diff.extraKeys)+len(diff.kindMismatch)+len(diff.lengthDiff) > 0 {
							diverged = true
						}
					case "binary":
						if !reflect.DeepEqual(actualBody, step.Response.Body) {
							diverged = true
						}
					}
					if diverged {
						usedDivergences[key] = true
					}
					return
				}
				switch actualBodyKind {
				case "empty":
					// Both empty; nothing else to compare.
				case "text":
					want, _ := step.Response.Body.(string)
					got, _ := actualBody.(string)
					if got != want {
						t.Fatalf("text body = %q, official fixture = %q", got, want)
					}
				case "binary":
					if !reflect.DeepEqual(actualBody, step.Response.Body) {
						t.Fatalf("binary body = %#v, official fixture = %#v", actualBody, step.Response.Body)
					}
				case "json":
					depth := step.ShapeDepth
					if depth <= 0 {
						depth = 1
					}
					diff := &tier1ShapeDiff{}
					tier1CompareShape(step.Response.Body, actualBody, depth, "", diff)
					allowedMissing := map[string]bool{}
					allowedExtra := map[string]bool{}
					if hasRule {
						for _, item := range rule.AllowMissingKeys {
							allowedMissing[item] = true
						}
						for _, item := range rule.AllowExtraKeys {
							allowedExtra[item] = true
						}
					}
					for _, item := range diff.missingKeys {
						if !allowedMissing[item] {
							t.Errorf("missing response key %s (official fixture has it)", item)
						} else {
							diverged = true
						}
					}
					for _, item := range diff.extraKeys {
						if !allowedExtra[item] {
							t.Errorf("extra response key %s (not in official fixture)", item)
						} else {
							diverged = true
						}
					}
					for _, item := range diff.kindMismatch {
						t.Errorf("response type mismatch: %s", item)
					}
					for _, item := range diff.lengthDiff {
						t.Errorf("response length mismatch: %s", item)
					}
					if len(diff.kindMismatch) == 0 && len(diff.lengthDiff) == 0 {
						for _, item := range diff.missingKeys {
							if !allowedMissing[item] {
								return
							}
						}
						for _, item := range diff.extraKeys {
							if !allowedExtra[item] {
								return
							}
						}
					} else {
						return
					}
				}
				if diverged {
					usedDivergences[key] = true
				}
			})
		}
	}
	for key := range tier1KnownDivergences {
		if !usedDivergences[key] {
			t.Errorf("stale Tier 1 divergence allowlist entry %q was not observed; update golden/allowlist.json", key)
		}
	}
}

func tier1ExecuteStep(
	baseURL string,
	client *http.Client,
	step tier1Step,
	variables map[string]string,
) (int, http.Header, []byte, any, error) {
	path, err := tier1Substitute(step.Path, variables)
	if err != nil {
		return 0, nil, nil, nil, err
	}
	headers := make(map[string]string, len(step.Headers))
	for key, value := range step.Headers {
		sub, err := tier1Substitute(value, variables)
		if err != nil {
			return 0, nil, nil, nil, err
		}
		headers[key] = sub
	}
	var body io.Reader
	if step.Body != nil {
		switch step.Body.Type {
		case "json":
			sub, err := tier1SubstituteValue(step.Body.Value, variables)
			if err != nil {
				return 0, nil, nil, nil, err
			}
			encoded, err := json.Marshal(sub)
			if err != nil {
				return 0, nil, nil, nil, err
			}
			body = bytes.NewReader(encoded)
			if _, ok := headers["Content-Type"]; !ok {
				headers["Content-Type"] = "application/json"
			}
		case "raw":
			sub, err := tier1Substitute(fmt.Sprint(step.Body.Value), variables)
			if err != nil {
				return 0, nil, nil, nil, err
			}
			body = strings.NewReader(sub)
			if _, ok := headers["Content-Type"]; !ok {
				contentType := step.Body.ContentType
				if contentType == "" {
					contentType = "application/json"
				}
				headers["Content-Type"] = contentType
			}
		default:
			return 0, nil, nil, nil, fmt.Errorf("unsupported body type %q", step.Body.Type)
		}
	}
	req, err := http.NewRequest(step.Method, baseURL+path, body)
	if err != nil {
		return 0, nil, nil, nil, err
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, nil, nil, err
	}
	defer resp.Body.Close()
	rawBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0, resp.Header, nil, nil, err
	}
	parsed, _ := tier1ParseJSON(strings.ToLower(tier1MediaType(resp.Header.Get("Content-Type"))), rawBody)
	for variable, capturePath := range step.Capture {
		if parsed == nil {
			return resp.StatusCode, resp.Header, rawBody, nil, fmt.Errorf("capture %s: response is not JSON", variable)
		}
		value, err := tier1JSONPath(parsed, capturePath)
		if err != nil {
			return resp.StatusCode, resp.Header, rawBody, nil, fmt.Errorf("capture %s: %v", variable, err)
		}
		variables[variable] = fmt.Sprint(value)
		// Mirror scripts/jellyfin-harness.py execute_fixture_request: when the
		// P2-1 movies path is captured, derive the disposable P2Extra sibling
		// path variables used by later p21 steps.
		if variable == "p21_movies_path" {
			parent := filepath.Dir(fmt.Sprint(value))
			if parent == "" || parent == "." {
				variables["p21_extra_one"] = "P2Extra"
				variables["p21_extra_two"] = "P2ExtraTwo"
			} else {
				variables["p21_extra_one"] = strings.TrimRight(parent, "/") + "/P2Extra"
				variables["p21_extra_two"] = strings.TrimRight(parent, "/") + "/P2ExtraTwo"
			}
		}
	}
	for variable, itemName := range step.CaptureItems {
		var items []any
		switch typed := parsed.(type) {
		case []any:
			items = typed
		case map[string]any:
			var ok bool
			items, ok = typed["Items"].([]any)
			if !ok {
				return resp.StatusCode, resp.Header, rawBody, nil, fmt.Errorf("capture item %s: Items is not an array", variable)
			}
		default:
			return resp.StatusCode, resp.Header, rawBody, nil, fmt.Errorf("capture item %s: response is not an object or array", variable)
		}
		matches := make([]map[string]any, 0, 1)
		for _, raw := range items {
			item, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			name, _ := item["Name"].(string)
			if name == itemName {
				matches = append(matches, item)
			}
		}
		if len(matches) != 1 {
			return resp.StatusCode, resp.Header, rawBody, nil, fmt.Errorf("capture item %s: found %d items named %q", variable, len(matches), itemName)
		}
		id, exists := matches[0]["Id"]
		if !exists || id == nil {
			id, exists = matches[0]["ItemId"]
		}
		if !exists || id == nil {
			return resp.StatusCode, resp.Header, rawBody, nil, fmt.Errorf("capture item %s: item %q has no Id or ItemId", variable, itemName)
		}
		variables[variable] = fmt.Sprint(id)
	}
	return resp.StatusCode, resp.Header, rawBody, parsed, nil
}

func tier1ParseJSON(contentType string, raw []byte) (any, bool) {
	if len(raw) == 0 {
		return nil, false
	}
	if contentType != "application/json" && contentType != "application/problem+json" && !strings.HasSuffix(contentType, "+json") {
		return nil, false
	}
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return nil, false
	}
	return value, true
}

func tier1NormalizeBody(contentType string, raw []byte, parsed any, paths ...string) (string, any) {
	if len(raw) == 0 {
		return "empty", nil
	}
	if parsed != nil {
		return "json", parsed
	}
	path := ""
	if len(paths) > 0 {
		path = strings.Split(paths[0], "?")[0]
	}
	// BitrateTest responses contain random bytes; retain their binary shape and
	// exact size without making random content part of the golden fixture.
	if path == "/Playback/BitrateTest" && contentType == "application/octet-stream" {
		return "binary", map[string]any{
			"sha256": "<bitrate-test>",
			"size":   float64(len(raw)),
		}
	}
	if strings.HasPrefix(contentType, "image/") {
		sum := sha256.Sum256(raw)
		return "binary", map[string]any{
			"sha256": fmt.Sprintf("%x", sum),
			"size":   float64(len(raw)),
		}
	}
	return "text", string(raw)
}

func tier1BodyEqual(kind string, actual, expected any) bool {
	switch kind {
	case "empty":
		return true
	case "text":
		return actual == expected
	case "json", "binary":
		return reflect.DeepEqual(actual, expected)
	default:
		return true
	}
}
