package jellyfin

import (
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/andreisugu/tektifin/internal/metadata"
)

const tier0SpecSHA256 = "ac915696049d5c5466444b1c00c1906f7d02a54f90e6a7ba117fa7bc99332664"

//go:embed testdata/jellyfin-10.10.7/contract.json
var tier0ContractBytes []byte

//go:embed testdata/jellyfin-10.10.7/manifest.json
var tier0ManifestBytes []byte

//go:embed testdata/jellyfin-10.10.7/coverage.json
var tier0CoverageBytes []byte

//go:embed testdata/jellyfin-10.10.7/dto_gaps.json
var tier0DTOGapsBytes []byte

var updateTier0DTOGaps = flag.Bool("update-tier0-dto-gaps", false, "rewrite testdata/jellyfin-10.10.7/dto_gaps.json from current DTO structs")

type tier0Spec struct {
	OpenAPI         string `json:"openapi"`
	Version         string `json:"version"`
	JellyfinVersion string `json:"jellyfinVersion"`
	SourceFile      string `json:"sourceFile"`
	SHA256          string `json:"sha256"`
}

type tier0Body struct {
	MediaTypes []string `json:"mediaTypes"`
	Schema     string   `json:"schema"`
}

type tier0Operation struct {
	Method          string            `json:"method"`
	Path            string            `json:"path"`
	OperationID     string            `json:"operationId"`
	Tag             string            `json:"tag"`
	Query           []string          `json:"query"`
	RequiredQuery   []string          `json:"requiredQuery"`
	Body            *tier0Body        `json:"body"`
	ResponseSchemas map[string]string `json:"responseSchemas"`
}

type tier0HeadOperation struct {
	Method      string `json:"method"`
	Path        string `json:"path"`
	OperationID string `json:"operationId"`
	Tag         string `json:"tag"`
}

type tier0Schema struct {
	Required   []string          `json:"required"`
	Properties map[string]string `json:"properties"`
}

type tier0Contract struct {
	Spec           tier0Spec              `json:"spec"`
	Operations     []tier0Operation       `json:"operations"`
	HeadOperations []tier0HeadOperation   `json:"headOperations"`
	Schemas        map[string]tier0Schema `json:"schemas"`
}

type tier0Counts struct {
	Paths                 int            `json:"paths"`
	Operations            int            `json:"operations"`
	Methods               map[string]int `json:"methods"`
	HeadOperations        int            `json:"headOperations"`
	Tags                  int            `json:"tags"`
	Schemas               int            `json:"schemas"`
	QueryOperations       int            `json:"queryOperations"`
	QueryParameters       int            `json:"queryParameters"`
	RequestBodyOperations int            `json:"requestBodyOperations"`
}

type tier0Manifest struct {
	Spec               tier0Spec   `json:"spec"`
	Generator          string      `json:"generator"`
	ContractFile       string      `json:"contractFile"`
	ContractSHA256     string      `json:"contractSha256"`
	Counts             tier0Counts `json:"counts"`
	FixtureImageDigest *string     `json:"fixtureImageDigest"`
	FixtureHashes      []string    `json:"fixtureHashes"`
}

type tier0CoverageOperation struct {
	Method      string `json:"method"`
	Path        string `json:"path"`
	OperationID string `json:"operationId"`
	Tag         string `json:"tag"`
	Status      string `json:"status"`
	Note        string `json:"note"`
}

type tier0Coverage struct {
	Spec struct {
		Version string `json:"version"`
		SHA256  string `json:"sha256"`
	} `json:"spec"`
	Statuses   []string                 `json:"statuses"`
	Operations []tier0CoverageOperation `json:"operations"`
}

type tier0DTOGap struct {
	GoType          string   `json:"goType"`
	Schema          string   `json:"schema"`
	OursFields      int      `json:"oursFields"`
	OfficialFields  int      `json:"officialFields"`
	Missing         []string `json:"missing"`
	Extra           []string `json:"extra"`
	RequiredMissing []string `json:"requiredMissing"`
}

type tier0DTOGapsFile struct {
	SpecSHA256  string        `json:"specSha256"`
	Comparisons []tier0DTOGap `json:"comparisons"`
}

func mustLoadTier0Contract(t *testing.T) tier0Contract {
	t.Helper()
	var contract tier0Contract
	if err := json.Unmarshal(tier0ContractBytes, &contract); err != nil {
		t.Fatalf("decode contract.json: %v", err)
	}
	return contract
}

func TestTier0ContractInventory(t *testing.T) {
	contract := mustLoadTier0Contract(t)
	if contract.Spec.OpenAPI != "3.0.1" || contract.Spec.Version != "10.10.7" ||
		contract.Spec.JellyfinVersion != "10.10.7" || contract.Spec.SHA256 != tier0SpecSHA256 {
		t.Fatalf("unexpected spec provenance: %+v", contract.Spec)
	}
	if len(contract.Operations) != 362 {
		t.Fatalf("operations = %d, want 362", len(contract.Operations))
	}
	if len(contract.HeadOperations) != 20 {
		t.Fatalf("HEAD operations = %d, want 20", len(contract.HeadOperations))
	}
	if len(contract.Schemas) != 340 {
		t.Fatalf("schemas = %d, want 340", len(contract.Schemas))
	}

	paths := map[string]bool{}
	tags := map[string]bool{}
	methods := map[string]int{}
	queryOps, queryParams, bodyOps := 0, 0, 0
	ops := map[string]bool{}
	for _, op := range contract.Operations {
		key := op.Method + " " + op.Path
		if ops[key] {
			t.Fatalf("duplicate operation %s", key)
		}
		ops[key] = true
		paths[op.Path] = true
		tags[op.Tag] = true
		methods[op.Method]++
		if op.OperationID == "" || op.Tag == "" {
			t.Fatalf("operation %s missing operationId/tag", key)
		}
		if len(op.Query) > 0 {
			queryOps++
			queryParams += len(op.Query)
		}
		querySet := map[string]bool{}
		for _, q := range op.Query {
			querySet[q] = true
		}
		for _, q := range op.RequiredQuery {
			if !querySet[q] {
				t.Fatalf("operation %s required query %q not in query list", key, q)
			}
		}
		if op.Body != nil {
			bodyOps++
			if len(op.Body.MediaTypes) == 0 || op.Body.Schema == "" {
				t.Fatalf("operation %s has malformed request body", key)
			}
		}
	}
	if len(paths) != 309 {
		t.Fatalf("paths = %d, want 309", len(paths))
	}
	if len(tags) != 60 {
		t.Fatalf("tags = %d, want 60", len(tags))
	}
	wantMethods := map[string]int{"GET": 201, "POST": 129, "DELETE": 32}
	if !reflect.DeepEqual(methods, wantMethods) {
		t.Fatalf("methods = %v, want %v", methods, wantMethods)
	}
	if queryOps != 187 || queryParams != 1665 || bodyOps != 78 {
		t.Fatalf("query/body totals = %d ops / %d params / %d body ops, want 187 / 1665 / 78", queryOps, queryParams, bodyOps)
	}
	for _, head := range contract.HeadOperations {
		if head.Method != "HEAD" || head.Path == "" || head.OperationID == "" {
			t.Fatalf("malformed HEAD operation: %+v", head)
		}
	}

	var manifest tier0Manifest
	if err := json.Unmarshal(tier0ManifestBytes, &manifest); err != nil {
		t.Fatalf("decode manifest.json: %v", err)
	}
	if manifest.Spec != contract.Spec {
		t.Fatalf("manifest spec mismatch: %+v vs %+v", manifest.Spec, contract.Spec)
	}
	if manifest.Generator != "scripts/gen-jellyfin-contract.py" || manifest.ContractFile != "contract.json" {
		t.Fatalf("unexpected manifest generator/file: %+v", manifest)
	}
	sum := sha256.Sum256(tier0ContractBytes)
	if manifest.ContractSHA256 != fmt.Sprintf("%x", sum) {
		t.Fatalf("manifest contractSha256 = %q, want %x", manifest.ContractSHA256, sum)
	}
	wantCounts := tier0Counts{
		Paths:                 309,
		Operations:            362,
		Methods:               wantMethods,
		HeadOperations:        20,
		Tags:                  60,
		Schemas:               340,
		QueryOperations:       187,
		QueryParameters:       1665,
		RequestBodyOperations: 78,
	}
	if !reflect.DeepEqual(manifest.Counts, wantCounts) {
		t.Fatalf("manifest counts = %+v, want %+v", manifest.Counts, wantCounts)
	}
	if manifest.FixtureImageDigest == nil || !strings.HasPrefix(*manifest.FixtureImageDigest, "sha256:") {
		t.Fatalf("manifest missing Tier 1 fixture image digest: %+v", manifest)
	}
	if len(manifest.FixtureHashes) == 0 {
		t.Fatalf("manifest missing Tier 1 fixture hashes: %+v", manifest)
	}
}

func tier0ContractLabel(op tier0Operation) string {
	parts := []string{}
	if len(op.Query) > 0 {
		parts = append(parts, fmt.Sprintf("Q%d", len(op.Query)))
	}
	if op.Body != nil {
		hasJSON := false
		for _, mt := range op.Body.MediaTypes {
			if mt == "application/json" {
				hasJSON = true
				break
			}
		}
		if hasJSON {
			parts = append(parts, "B:"+op.Body.Schema)
		} else {
			parts = append(parts, "B:"+strings.Join(op.Body.MediaTypes, "/"))
		}
	}
	if len(parts) == 0 {
		return "—"
	}
	return strings.Join(parts, " · ")
}

func TestTier0CoverageMatchesInventoryAndDocs(t *testing.T) {
	contract := mustLoadTier0Contract(t)
	contractOps := make(map[string]tier0Operation, len(contract.Operations))
	for _, op := range contract.Operations {
		contractOps[op.Method+" "+op.Path] = op
	}

	var coverage tier0Coverage
	if err := json.Unmarshal(tier0CoverageBytes, &coverage); err != nil {
		t.Fatalf("decode coverage.json: %v", err)
	}
	if coverage.Spec.Version != "10.10.7" || coverage.Spec.SHA256 != tier0SpecSHA256 {
		t.Fatalf("unexpected coverage provenance: %+v", coverage.Spec)
	}
	if !reflect.DeepEqual(coverage.Statuses, []string{"implemented", "partial", "stub", "missing"}) {
		t.Fatalf("unexpected status vocabulary: %v", coverage.Statuses)
	}
	if len(coverage.Operations) != len(contract.Operations) {
		t.Fatalf("coverage operations = %d, want %d", len(coverage.Operations), len(contract.Operations))
	}

	coverageByKey := make(map[string]tier0CoverageOperation, len(coverage.Operations))
	statusCounts := map[string]int{}
	methodStatus := map[string]map[string]int{}
	for _, op := range coverage.Operations {
		key := op.Method + " " + op.Path
		if _, exists := coverageByKey[key]; exists {
			t.Fatalf("duplicate coverage operation %s", key)
		}
		coverageByKey[key] = op
		contractOp, exists := contractOps[key]
		if !exists {
			t.Fatalf("coverage operation not in contract: %s", key)
		}
		if op.OperationID != contractOp.OperationID || op.Tag != contractOp.Tag {
			t.Fatalf("coverage metadata mismatch for %s: got (%q,%q), want (%q,%q)",
				key, op.OperationID, op.Tag, contractOp.OperationID, contractOp.Tag)
		}
		switch op.Status {
		case "implemented", "partial", "stub", "missing":
		default:
			t.Fatalf("invalid status %q for %s", op.Status, key)
		}
		if (op.Status == "partial" || op.Status == "stub") && strings.TrimSpace(op.Note) == "" {
			t.Fatalf("%s operation %s has no gap note", op.Status, key)
		}
		statusCounts[op.Status]++
		if methodStatus[op.Method] == nil {
			methodStatus[op.Method] = map[string]int{}
		}
		methodStatus[op.Method][op.Status]++
	}
	if len(coverageByKey) != len(contractOps) {
		t.Fatalf("coverage covers %d operations, contract has %d", len(coverageByKey), len(contractOps))
	}
	wantCounts := map[string]int{"implemented": 96, "partial": 19, "stub": 11, "missing": 236}
	if !reflect.DeepEqual(statusCounts, wantCounts) {
		t.Fatalf("coverage status counts = %v, want %v", statusCounts, wantCounts)
	}
	wantMethodStatus := map[string]map[string]int{
		"GET":    {"implemented": 62, "partial": 9, "stub": 8, "missing": 122},
		"POST":   {"implemented": 27, "partial": 8, "stub": 2, "missing": 92},
		"DELETE": {"implemented": 7, "partial": 2, "stub": 1, "missing": 22},
	}
	if !reflect.DeepEqual(methodStatus, wantMethodStatus) {
		t.Fatalf("coverage method/status counts = %v, want %v", methodStatus, wantMethodStatus)
	}
	shadowed := []string{
		"DELETE /Items",
		"POST /Library/VirtualFolders",
		"DELETE /Library/VirtualFolders",
		"GET /Playlists/{playlistId}",
		"GET /UserImage",
		"POST /UserImage",
		"DELETE /UserImage",
		"GET /UserViews/GroupingOptions",
		"POST /Users",
		"POST /Items/{itemId}/Images/{imageType}/{imageIndex}/Index",
		"GET /Videos/{itemId}/{mediaSourceId}/Subtitles/{index}/subtitles.m3u8",
	}
	for _, key := range shadowed {
		op, ok := coverageByKey[key]
		if !ok || op.Status != "missing" || strings.TrimSpace(op.Note) == "" {
			t.Fatalf("shadowed operation %s must be missing with a note, got %+v", key, op)
		}
	}

	docPath := filepath.Join("..", "..", "docs", "jellyfin-api-versus.md")
	docBytes, err := os.ReadFile(docPath)
	if err != nil {
		t.Fatalf("read %s: %v", docPath, err)
	}
	doc := string(docBytes)
	for _, fragment := range []string{
		"| **implemented** | 96 | 26.5% |",
		"| **partial** | 19 | 5.2% |",
		"| **stub** | 11 | 3.0% |",
		"| **missing** | 236 | 65.2% |",
		"| **Touched (implemented + partial + stub)** | **126** | **34.8%** |",
	} {
		if !strings.Contains(doc, fragment) {
			t.Fatalf("versus doc missing summary fragment %q", fragment)
		}
	}
	appendixStart := strings.Index(doc, "## Appendix A:")
	appendixEnd := strings.Index(doc, "## Appendix B:")
	if appendixStart < 0 || appendixEnd < 0 || appendixEnd <= appendixStart {
		t.Fatalf("cannot locate Appendices A/B in %s", docPath)
	}
	rowPattern := regexp.MustCompile("^\\| (GET|POST|DELETE) \\| `([^`]+)` \\| (implemented|partial|stub|missing) \\| ([^|]+) \\| (.*) \\|$")
	docRows := map[string]struct {
		status   string
		contract string
		note     string
	}{}
	for _, line := range strings.Split(doc[appendixStart:appendixEnd], "\n") {
		m := rowPattern.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		key := m[1] + " " + m[2]
		if _, exists := docRows[key]; exists {
			t.Fatalf("duplicate appendix row for %s", key)
		}
		docRows[key] = struct {
			status   string
			contract string
			note     string
		}{status: m[3], contract: strings.TrimSpace(m[4]), note: strings.TrimSpace(m[5])}
	}
	if len(docRows) != len(coverage.Operations) {
		t.Fatalf("appendix rows = %d, want %d", len(docRows), len(coverage.Operations))
	}
	for key, op := range coverageByKey {
		contractOp := contractOps[key]
		row, ok := docRows[key]
		if !ok {
			t.Fatalf("appendix missing operation %s", key)
		}
		wantNote := op.Note
		if strings.TrimSpace(wantNote) == "" {
			wantNote = "—"
		}
		if row.status != op.Status || row.contract != tier0ContractLabel(contractOp) || row.note != wantNote {
			t.Fatalf("appendix row mismatch for %s:\n got status=%q contract=%q note=%q\nwant status=%q contract=%q note=%q",
				key, row.status, row.contract, row.note, op.Status, tier0ContractLabel(contractOp), wantNote)
		}
	}
	statusLine := "**96 implemented / 19 partial / 11 stub / 236 missing**"
	for _, rel := range []string{
		filepath.Join("..", "..", "docs", "jellyfin-api-roadmap.md"),
		filepath.Join("..", "..", "docs", "jellyfin-parity.md"),
		filepath.Join("..", "..", "README.md"),
	} {
		body, err := os.ReadFile(rel)
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		if !strings.Contains(string(body), statusLine) {
			t.Fatalf("%s missing current score string %q", rel, statusLine)
		}
	}
}

func tier0CaseTypes() []struct {
	goType string
	schema string
	typ    reflect.Type
} {
	return []struct {
		goType string
		schema string
		typ    reflect.Type
	}{
		{"BaseItemDto", "BaseItemDto", reflect.TypeOf(BaseItemDto{})},
		{"UserDto", "UserDto", reflect.TypeOf(UserDto{})},
		{"UserConfiguration", "UserConfiguration", reflect.TypeOf(UserConfiguration{})},
		{"UserPolicy", "UserPolicy", reflect.TypeOf(UserPolicy{})},
		{"SessionInfoDto", "SessionInfoDto", reflect.TypeOf(SessionInfoDto{})},
		{"PlayerStateInfo", "PlayerStateInfo", reflect.TypeOf(PlayerStateInfo{})},
		{"AuthenticationResult", "AuthenticationResult", reflect.TypeOf(AuthenticationResult{})},
		{"PublicSystemInfo", "PublicSystemInfo", reflect.TypeOf(PublicSystemInfo{})},
		{"SystemInfo", "SystemInfo", reflect.TypeOf(SystemInfo{})},
		{"UserItemDataDto", "UserItemDataDto", reflect.TypeOf(UserItemDataDto{})},
		{"MediaSourceInfo", "MediaSourceInfo", reflect.TypeOf(MediaSourceInfo{})},
		{"MediaStreamDto", "MediaStream", reflect.TypeOf(MediaStreamDto{})},
		{"PlaybackInfoResponse", "PlaybackInfoResponse", reflect.TypeOf(PlaybackInfoResponse{})},
		{"MediaSegmentDto", "MediaSegmentDto", reflect.TypeOf(MediaSegmentDto{})},
		{"TrickplayInfo", "TrickplayInfo", reflect.TypeOf(TrickplayInfo{})},
		{"ChapterDto", "ChapterInfo", reflect.TypeOf(ChapterDto{})},
		{"NameGuidPair", "NameGuidPair", reflect.TypeOf(NameGuidPair{})},
		{"SearchHintResult", "SearchHintResult", reflect.TypeOf(SearchHintResult{})},
		{"SearchHint", "SearchHint", reflect.TypeOf(SearchHint{})},
		{"RemoteSubtitleInfo", "RemoteSubtitleInfo", reflect.TypeOf(RemoteSubtitleInfo{})},
		{"ImageInfoDto", "ImageInfo", reflect.TypeOf(ImageInfoDto{})},
		{"CultureDto", "CultureDto", reflect.TypeOf(CultureDto{})},
		{"CountryInfo", "CountryInfo", reflect.TypeOf(CountryInfo{})},
		{"ParentalRating", "ParentalRating", reflect.TypeOf(ParentalRating{})},
		{"LocalizationOption", "LocalizationOption", reflect.TypeOf(LocalizationOption{})},
		{"ExternalIdInfo", "ExternalIdInfo", reflect.TypeOf(ExternalIdInfo{})},
		{"QueryResult", "BaseItemDtoQueryResult", reflect.TypeOf(QueryResult{})},
		{"RemoteSearchCandidate", "RemoteSearchResult", reflect.TypeOf(metadata.RemoteSearchCandidate{})},
		{"PersonDto", "BaseItemPerson", reflect.TypeOf(PersonDto{})},
	}
}

func tier0JSONFields(typ reflect.Type) map[string]reflect.Type {
	fields := map[string]reflect.Type{}
	var walk func(reflect.Type)
	walk = func(rt reflect.Type) {
		for rt.Kind() == reflect.Pointer {
			rt = rt.Elem()
		}
		if rt.Kind() != reflect.Struct {
			return
		}
		for i := 0; i < rt.NumField(); i++ {
			field := rt.Field(i)
			if field.PkgPath != "" {
				continue
			}
			tag := field.Tag.Get("json")
			if tag == "-" {
				continue
			}
			name := strings.Split(tag, ",")[0]
			if field.Anonymous && name == "" {
				walk(field.Type)
				continue
			}
			if name == "" {
				continue
			}
			fields[name] = field.Type
		}
	}
	walk(typ)
	return fields
}

func tier0SortedKeys(in map[string]bool) []string {
	out := make([]string, 0, len(in))
	for k := range in {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func tier0OpenAPIKind(typeLabel string, schemas map[string]tier0Schema) string {
	typeLabel = strings.TrimPrefix(typeLabel, "?")
	if typeLabel == "" || typeLabel == "?" || strings.ContainsAny(typeLabel, "|,") ||
		strings.HasPrefix(typeLabel, "oneOf(") {
		return ""
	}
	if strings.HasPrefix(typeLabel, "array<") {
		return "array"
	}
	if strings.HasPrefix(typeLabel, "map<") || typeLabel == "object" {
		return "object"
	}
	switch typeLabel {
	case "string":
		return "string"
	case "integer", "number":
		return "number"
	case "boolean":
		return "boolean"
	}
	if schema, ok := schemas[typeLabel]; ok && len(schema.Properties) > 0 {
		return "object"
	}
	return ""
}

func tier0GoKind(typ reflect.Type) string {
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	switch typ.Kind() {
	case reflect.String:
		return "string"
	case reflect.Bool:
		return "boolean"
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
		reflect.Float32, reflect.Float64:
		return "number"
	case reflect.Slice, reflect.Array:
		return "array"
	case reflect.Map, reflect.Struct:
		return "object"
	}
	return ""
}

func TestTier0DTOFieldSets(t *testing.T) {
	contract := mustLoadTier0Contract(t)
	cases := tier0CaseTypes()
	gaps := tier0DTOGapsFile{
		SpecSHA256:  tier0SpecSHA256,
		Comparisons: make([]tier0DTOGap, 0, len(cases)),
	}
	for _, tc := range cases {
		schema, ok := contract.Schemas[tc.schema]
		if !ok {
			t.Fatalf("official schema %q for %s not in contract", tc.schema, tc.goType)
		}
		fields := tier0JSONFields(tc.typ)
		missingSet := map[string]bool{}
		extraSet := map[string]bool{}
		for name := range schema.Properties {
			if _, exists := fields[name]; !exists {
				missingSet[name] = true
			}
		}
		for name := range fields {
			if _, exists := schema.Properties[name]; !exists {
				extraSet[name] = true
			}
		}
		requiredMissingSet := map[string]bool{}
		for _, name := range schema.Required {
			if _, exists := fields[name]; !exists {
				requiredMissingSet[name] = true
			}
		}
		gap := tier0DTOGap{
			GoType:          tc.goType,
			Schema:          tc.schema,
			OursFields:      len(fields),
			OfficialFields:  len(schema.Properties),
			Missing:         tier0SortedKeys(missingSet),
			Extra:           tier0SortedKeys(extraSet),
			RequiredMissing: tier0SortedKeys(requiredMissingSet),
		}
		gaps.Comparisons = append(gaps.Comparisons, gap)

		if len(gap.Missing) == 0 && len(gap.Extra) == 0 {
			for name, wantType := range schema.Properties {
				wantKind := tier0OpenAPIKind(wantType, contract.Schemas)
				if wantKind == "" {
					continue
				}
				gotKind := tier0GoKind(fields[name])
				if gotKind == "" {
					continue
				}
				if gotKind != wantKind {
					t.Fatalf("%s.%s JSON kind = %q, want %q (schema type %q)",
						tc.goType, name, gotKind, wantKind, wantType)
				}
			}
		}
	}

	if *updateTier0DTOGaps {
		path := filepath.Join("testdata", "jellyfin-10.10.7", "dto_gaps.json")
		rendered, err := json.MarshalIndent(gaps, "", " ")
		if err != nil {
			t.Fatalf("encode dto_gaps.json: %v", err)
		}
		rendered = append(rendered, '\n')
		if err := os.WriteFile(path, rendered, 0o644); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
		t.Logf("updated %s (%d comparisons)", path, len(gaps.Comparisons))
		return
	}

	var snapshot tier0DTOGapsFile
	if err := json.Unmarshal(tier0DTOGapsBytes, &snapshot); err != nil {
		t.Fatalf("decode dto_gaps.json: %v", err)
	}
	if snapshot.SpecSHA256 != tier0SpecSHA256 {
		t.Fatalf("dto_gaps specSha256 = %q", snapshot.SpecSHA256)
	}
	if !reflect.DeepEqual(snapshot.Comparisons, gaps.Comparisons) {
		for i := range gaps.Comparisons {
			if i >= len(snapshot.Comparisons) {
				t.Fatalf("dto_gaps.json missing comparison %s; run: go test ./internal/jellyfin -run TestTier0DTOFieldSets -update-tier0-dto-gaps", gaps.Comparisons[i].GoType)
			}
			if !reflect.DeepEqual(snapshot.Comparisons[i], gaps.Comparisons[i]) {
				t.Fatalf("dto_gaps mismatch for %s:\n got %+v\nwant %+v\n(update with: go test ./internal/jellyfin -run TestTier0DTOFieldSets -update-tier0-dto-gaps)",
					gaps.Comparisons[i].GoType, gaps.Comparisons[i], snapshot.Comparisons[i])
			}
		}
		t.Fatalf("dto_gaps comparison count = %d, want %d", len(snapshot.Comparisons), len(gaps.Comparisons))
	}
}

func TestTier0TestdataBudget(t *testing.T) {
	dir := filepath.Join("testdata", "jellyfin-10.10.7")
	files := []string{"contract.json", "manifest.json", "coverage.json", "dto_gaps.json"}
	total := int64(0)
	for _, name := range files {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("stat %s: %v", name, err)
		}
		total += info.Size()
	}
	const maxTier0Bytes = 500 << 10
	t.Logf("Tier 0 inventory bytes: %d / %d", total, maxTier0Bytes)
	if total > maxTier0Bytes {
		t.Fatalf("Tier 0 test data = %d bytes, exceeds %d-byte budget", total, maxTier0Bytes)
	}
}
