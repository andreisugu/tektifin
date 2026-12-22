package metrics

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func testStats() Snapshot {
	return Snapshot{
		ItemsByType:    map[string]int{"movies": 12, "tvshows": 34},
		UsersTotal:     5,
		ActiveSessions: 3,
		SyncPlayGroups: 2,
	}
}

func scrape(c *Collector, version string, allowed func(*http.Request) bool, method string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "/metrics", nil)
	rec := httptest.NewRecorder()
	c.Handler(version, allowed).ServeHTTP(rec, req)
	return rec
}

var (
	metricNameRE = regexp.MustCompile(`^[a-zA-Z_:][a-zA-Z0-9_:]*$`)
	labelPairRE  = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*="([^"\\]|\\.)*"$`)
)

// validateExposition parses the text exposition format strictly enough to
// catch malformed output: HELP before TYPE before samples per family, valid
// metric names, well-formed label pairs and numeric sample values.
func validateExposition(t *testing.T, body string) {
	t.Helper()
	stage := map[string]int{} // family -> 1 HELP seen, 2 TYPE seen, 3 sample seen
	for i, line := range strings.Split(body, "\n") {
		if line == "" {
			continue // trailing newline
		}
		switch {
		case strings.HasPrefix(line, "# HELP "):
			fields := strings.SplitN(line[len("# HELP "):], " ", 2)
			if len(fields) != 2 || !metricNameRE.MatchString(fields[0]) || fields[1] == "" {
				t.Errorf("line %d: malformed HELP: %q", i+1, line)
				continue
			}
			if stage[fields[0]] != 0 {
				t.Errorf("line %d: duplicate or late HELP for %s", i+1, fields[0])
			}
			stage[fields[0]] = 1
		case strings.HasPrefix(line, "# TYPE "):
			fields := strings.Split(line[len("# TYPE "):], " ")
			if len(fields) != 2 || !metricNameRE.MatchString(fields[0]) {
				t.Errorf("line %d: malformed TYPE: %q", i+1, line)
				continue
			}
			switch fields[1] {
			case "counter", "gauge", "histogram", "summary", "untyped":
			default:
				t.Errorf("line %d: invalid metric type %q", i+1, fields[1])
			}
			if stage[fields[0]] != 1 {
				t.Errorf("line %d: TYPE for %s without preceding HELP", i+1, fields[0])
			}
			stage[fields[0]] = 2
		default:
			// Split at the last space: label values may themselves contain
			// spaces, the sample value is always the final token.
			idx := strings.LastIndexByte(line, ' ')
			if idx < 0 {
				t.Errorf("line %d: sample without value: %q", i+1, line)
				continue
			}
			name, value := line[:idx], line[idx+1:]
			family := name
			if open := strings.IndexByte(name, '{'); open >= 0 {
				if !strings.HasSuffix(name, "}") {
					t.Errorf("line %d: unbalanced label braces: %q", i+1, line)
					continue
				}
				family = name[:open]
				labels := name[open+1 : len(name)-1]
				for _, pair := range strings.Split(labels, ",") {
					if !labelPairRE.MatchString(pair) {
						t.Errorf("line %d: malformed label pair %q", i+1, pair)
					}
				}
			}
			if !metricNameRE.MatchString(family) {
				t.Errorf("line %d: invalid metric name %q", i+1, family)
			}
			if stage[family] < 2 {
				t.Errorf("line %d: sample for %s without preceding HELP/TYPE", i+1, family)
			}
			stage[family] = 3
			if _, err := strconv.ParseFloat(value, 64); err != nil {
				t.Errorf("line %d: non-numeric sample value %q", i+1, value)
			}
		}
	}
}

func TestExpositionFormat(t *testing.T) {
	c := NewCollector(testStats)
	rec := scrape(c, "1.10.0", nil, http.MethodGet)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if got := rec.Header().Get("Content-Type"); got != "text/plain; version=0.0.4; charset=utf-8" {
		t.Errorf("Content-Type = %q", got)
	}

	body := rec.Body.String()
	validateExposition(t, body)

	want := []string{
		"tektifin_up 1\n",
		"tektifin_info{version=\"1.10.0\"} 1\n",
		"tektifin_items_total{type=\"movies\"} 12\n",
		"tektifin_items_total{type=\"tvshows\"} 34\n",
		"tektifin_users_total 5\n",
		"tektifin_active_sessions 3\n",
		"tektifin_active_streams 0\n",
		"tektifin_syncplay_groups 2\n",
		"tektifin_http_requests_total 0\n",
		"tektifin_auth_failures_total 0\n",
		"tektifin_scan_last_timestamp_seconds 0\n",
		"# TYPE tektifin_http_requests_total counter\n",
		"# TYPE tektifin_auth_failures_total counter\n",
		"# TYPE tektifin_up gauge\n",
	}
	for _, w := range want {
		if !strings.Contains(body, w) {
			t.Errorf("output missing %q", w)
		}
	}
	for _, name := range []string{"go_goroutines", "go_memstats_alloc_bytes", "go_memstats_heap_inuse_bytes", "go_memstats_sys_bytes"} {
		if !strings.Contains(body, "\n"+name+" ") && !strings.HasPrefix(body, name+" ") {
			t.Errorf("output missing %s sample", name)
		}
	}
}

func TestExpositionFormatNilStats(t *testing.T) {
	// A nil StatsFunc must still render a valid endpoint with zero gauges.
	rec := scrape(NewCollector(nil), "1.10.0", nil, http.MethodGet)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	validateExposition(t, body)
	for _, w := range []string{
		"tektifin_users_total 0\n",
		"tektifin_active_sessions 0\n",
		"tektifin_syncplay_groups 0\n",
		"tektifin_active_streams 0\n",
	} {
		if !strings.Contains(body, w) {
			t.Errorf("output missing %q", w)
		}
	}
	if strings.Contains(body, "tektifin_items_total{") {
		t.Errorf("nil stats rendered item samples: %q", body)
	}
}

func TestLabelEscaping(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{`plain`, `plain`},
		{`back\slash`, `back\\slash`},
		{`quo"te`, `quo\"te`},
		{"new\nline", `new\nline`},
		{"mix\n\"\\ed", `mix\n\"\\ed`},
		{"", ""},
	} {
		if got := escapeLabelValue(tc.in); got != tc.want {
			t.Errorf("escapeLabelValue(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	// Escaping must hold through the full handler render path.
	c := NewCollector(func() Snapshot {
		return Snapshot{ItemsByType: map[string]int{"we\"ird\ntype": 1}}
	})
	body := scrape(c, "1.10\"0\\beta\n", nil, http.MethodGet).Body.String()
	validateExposition(t, body)
	if !strings.Contains(body, `tektifin_info{version="1.10\"0\\beta\n"} 1`+"\n") {
		t.Errorf("version label not escaped:\n%s", body)
	}
	if !strings.Contains(body, `tektifin_items_total{type="we\"ird\ntype"} 1`+"\n") {
		t.Errorf("type label not escaped:\n%s", body)
	}
}

func TestAtomicCounters(t *testing.T) {
	var c Collector // zero value must be usable
	c.IncHTTPRequest()
	c.IncHTTPRequest()
	c.IncHTTPRequest()
	c.IncAuthFailure()
	c.IncAuthFailure()
	c.IncActiveStream()
	c.IncActiveStream()
	c.DecActiveStream()
	c.SetLastScan(time.Unix(1700000000, 0))

	body := scrape(&c, "1.10.0", nil, http.MethodGet).Body.String()
	for _, w := range []string{
		"tektifin_http_requests_total 3\n",
		"tektifin_auth_failures_total 2\n",
		"tektifin_active_streams 1\n",
		"tektifin_scan_last_timestamp_seconds 1700000000\n",
	} {
		if !strings.Contains(body, w) {
			t.Errorf("output missing %q", w)
		}
	}

	c.SetLastScan(time.Time{})
	body = scrape(&c, "1.10.0", nil, http.MethodGet).Body.String()
	if !strings.Contains(body, "tektifin_scan_last_timestamp_seconds 0\n") {
		t.Errorf("zero time did not reset scan timestamp:\n%s", body)
	}

	c.DecActiveStream()
	body = scrape(&c, "1.10.0", nil, http.MethodGet).Body.String()
	if !strings.Contains(body, "tektifin_active_streams 0\n") {
		t.Errorf("active streams did not return to 0:\n%s", body)
	}
}

// tektifinLines extracts the deterministic tektifin_* families (HELP, TYPE
// and samples) from a scrape, dropping the runtime-dependent go_* values.
func tektifinLines(body string) []string {
	var out []string
	for _, line := range strings.Split(body, "\n") {
		if strings.Contains(line, "tektifin") {
			out = append(out, line)
		}
	}
	return out
}

func TestDeterministicSortedOutput(t *testing.T) {
	// Alternate the map insertion order between scrapes; the rendered output
	// must be byte-identical because label values are sorted.
	var calls int
	c := NewCollector(func() Snapshot {
		calls++
		s := testStats()
		if calls%2 == 0 {
			s.ItemsByType = map[string]int{"tvshows": 34, "movies": 12}
		}
		return s
	})

	first := tektifinLines(scrape(c, "1.10.0", nil, http.MethodGet).Body.String())
	second := tektifinLines(scrape(c, "1.10.0", nil, http.MethodGet).Body.String())

	if strings.Join(first, "|") != strings.Join(second, "|") {
		t.Errorf("non-deterministic output:\nfirst:  %v\nsecond: %v", first, second)
	}

	body := scrape(c, "1.10.0", nil, http.MethodGet).Body.String()
	movies := strings.Index(body, `tektifin_items_total{type="movies"}`)
	tvshows := strings.Index(body, `tektifin_items_total{type="tvshows"}`)
	if movies < 0 || tvshows < 0 || movies > tvshows {
		t.Errorf("item types not sorted (movies@%d tvshows@%d)", movies, tvshows)
	}

	// The sorted sample lines themselves must be in ascending label order.
	var samples []string
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(line, "tektifin_items_total{") {
			samples = append(samples, line)
		}
	}
	if !sort.StringsAreSorted(samples) {
		t.Errorf("item samples not sorted: %v", samples)
	}
}

func TestAccessGate(t *testing.T) {
	c := NewCollector(testStats)

	if rec := scrape(c, "1.10.0", func(*http.Request) bool { return false }, http.MethodGet); rec.Code != http.StatusForbidden {
		t.Errorf("rejected request: status = %d, want 403", rec.Code)
	}
	if rec := scrape(c, "1.10.0", func(*http.Request) bool { return true }, http.MethodGet); rec.Code != http.StatusOK {
		t.Errorf("allowed request: status = %d, want 200", rec.Code)
	}
	if rec := scrape(c, "1.10.0", nil, http.MethodGet); rec.Code != http.StatusOK {
		t.Errorf("nil gate: status = %d, want 200", rec.Code)
	}

	// The gate receives the actual request so it can inspect path, headers
	// and remote address.
	var sawPath string
	gate := func(r *http.Request) bool { sawPath = r.URL.Path; return true }
	scrape(c, "1.10.0", gate, http.MethodGet)
	if sawPath != "/metrics" {
		t.Errorf("gate saw path %q, want /metrics", sawPath)
	}
}

func TestMethodGuard(t *testing.T) {
	c := NewCollector(testStats)
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch} {
		rec := scrape(c, "1.10.0", nil, method)
		if rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s: status = %d, want 405", method, rec.Code)
		}
		if got := rec.Header().Get("Allow"); got != "GET, HEAD" {
			t.Errorf("%s: Allow = %q, want %q", method, got, "GET, HEAD")
		}
	}
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		if rec := scrape(c, "1.10.0", nil, method); rec.Code != http.StatusOK {
			t.Errorf("%s: status = %d, want 200", method, rec.Code)
		}
	}
}

func TestRaceSafety(t *testing.T) {
	c := NewCollector(testStats)
	handler := c.Handler("1.10.0", nil)

	const writers = 8
	const scrapers = 4
	const iterations = 200

	var wg sync.WaitGroup
	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < iterations; i++ {
				c.IncHTTPRequest()
				c.IncAuthFailure()
				c.IncActiveStream()
				c.DecActiveStream()
				if i%50 == 0 {
					c.SetLastScan(time.Unix(int64(i), 0))
				}
			}
		}()
	}
	for s := 0; s < scrapers; s++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < iterations; i++ {
				rec := httptest.NewRecorder()
				handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
				if rec.Code != http.StatusOK {
					t.Errorf("scrape status = %d", rec.Code)
					return
				}
				validateExposition(t, rec.Body.String())
			}
		}()
	}
	wg.Wait()

	body := scrape(c, "1.10.0", nil, http.MethodGet).Body.String()
	want := fmt.Sprintf("tektifin_http_requests_total %d\n", writers*iterations)
	if !strings.Contains(body, want) {
		t.Errorf("final request count wrong, want %q", want)
	}
	if !strings.Contains(body, "tektifin_active_streams 0\n") {
		t.Errorf("balanced inc/dec did not return to 0:\n%s", body)
	}
}
