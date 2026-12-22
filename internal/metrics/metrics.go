// Package metrics exposes a Prometheus text exposition endpoint for
// Tektifin using only the standard library: no client_golang dependency and
// no background goroutines. Counters are sync/atomic values updated by the
// caller, and each scrape renders a point-in-time snapshot synchronously in
// the HTTP handler.
package metrics

import (
	"fmt"
	"net/http"
	"runtime"
	"sort"
	"strings"
	"sync/atomic"
	"time"
)

// Snapshot carries the optional live gauges sampled once per scrape.
type Snapshot struct {
	// ItemsByType counts library items per collection type (e.g. "movies").
	ItemsByType map[string]int
	// UsersTotal is the current number of users.
	UsersTotal int
	// ActiveSessions is the current number of active sessions.
	ActiveSessions int
	// SyncPlayGroups is the current number of SyncPlay watch-party groups.
	SyncPlayGroups int
}

// StatsFunc samples live server stats for one scrape. It is called
// synchronously from the HTTP handler, so it must be fast and safe for
// concurrent use.
type StatsFunc func() Snapshot

// Collector holds the process-wide Tektifin metric counters. The zero value
// is ready to use.
type Collector struct {
	httpRequestsTotal atomic.Int64
	authFailuresTotal atomic.Int64
	activeStreams     atomic.Int64
	lastScanUnix      atomic.Int64

	// Stats optionally samples live gauges at scrape time; nil renders the
	// library, user, session and SyncPlay families with zero values.
	Stats StatsFunc
}

// NewCollector returns a Collector sampling live gauges via stats (may be nil).
func NewCollector(stats StatsFunc) *Collector {
	return &Collector{Stats: stats}
}

// IncHTTPRequest increments the total HTTP request counter.
func (c *Collector) IncHTTPRequest() { c.httpRequestsTotal.Add(1) }

// IncAuthFailure increments the total authentication failure counter.
func (c *Collector) IncAuthFailure() { c.authFailuresTotal.Add(1) }

// IncActiveStream increments the active stream gauge.
func (c *Collector) IncActiveStream() { c.activeStreams.Add(1) }

// DecActiveStream decrements the active stream gauge.
func (c *Collector) DecActiveStream() { c.activeStreams.Add(-1) }

// SetLastScan records the completion time of the last library scan. A zero
// time resets the timestamp to 0 (never scanned).
func (c *Collector) SetLastScan(t time.Time) {
	if t.IsZero() {
		c.lastScanUnix.Store(0)
		return
	}
	c.lastScanUnix.Store(t.Unix())
}

// Handler serves the Prometheus text exposition format
// (text/plain; version=0.0.4; charset=utf-8) for the collector. Only GET and
// HEAD are allowed; other methods get 405. When allowed is non-nil and
// rejects the request, the handler answers 403 Forbidden so the caller can
// gate /metrics to loopback, admin_allowed_cidrs or an X-Tektifin-Token
// check.
func (c *Collector) Handler(version string, allowed func(*http.Request) bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", http.MethodGet+", "+http.MethodHead)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if allowed != nil && !allowed(r) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}

		var snap Snapshot
		if c.Stats != nil {
			snap = c.Stats()
		}

		var mem runtime.MemStats
		runtime.ReadMemStats(&mem)

		var b strings.Builder
		b.Grow(2048)

		b.WriteString("# HELP tektifin_up Whether the Tektifin server is reachable (1 = up).\n")
		b.WriteString("# TYPE tektifin_up gauge\n")
		b.WriteString("tektifin_up 1\n")

		b.WriteString("# HELP tektifin_info Tektifin build information; version is the server version.\n")
		b.WriteString("# TYPE tektifin_info gauge\n")
		fmt.Fprintf(&b, "tektifin_info{version=\"%s\"} 1\n", escapeLabelValue(version))

		b.WriteString("# HELP tektifin_items_total Current library items by collection type.\n")
		b.WriteString("# TYPE tektifin_items_total gauge\n")
		// Sorted label order keeps the output deterministic across scrapes.
		types := make([]string, 0, len(snap.ItemsByType))
		for typ := range snap.ItemsByType {
			types = append(types, typ)
		}
		sort.Strings(types)
		for _, typ := range types {
			fmt.Fprintf(&b, "tektifin_items_total{type=\"%s\"} %d\n", escapeLabelValue(typ), snap.ItemsByType[typ])
		}

		b.WriteString("# HELP tektifin_users_total Current number of users.\n")
		b.WriteString("# TYPE tektifin_users_total gauge\n")
		fmt.Fprintf(&b, "tektifin_users_total %d\n", snap.UsersTotal)

		b.WriteString("# HELP tektifin_active_sessions Current number of active sessions.\n")
		b.WriteString("# TYPE tektifin_active_sessions gauge\n")
		fmt.Fprintf(&b, "tektifin_active_sessions %d\n", snap.ActiveSessions)

		b.WriteString("# HELP tektifin_active_streams Current number of active media streams.\n")
		b.WriteString("# TYPE tektifin_active_streams gauge\n")
		fmt.Fprintf(&b, "tektifin_active_streams %d\n", c.activeStreams.Load())

		b.WriteString("# HELP tektifin_syncplay_groups Current number of SyncPlay watch-party groups.\n")
		b.WriteString("# TYPE tektifin_syncplay_groups gauge\n")
		fmt.Fprintf(&b, "tektifin_syncplay_groups %d\n", snap.SyncPlayGroups)

		b.WriteString("# HELP tektifin_http_requests_total Total HTTP requests handled.\n")
		b.WriteString("# TYPE tektifin_http_requests_total counter\n")
		fmt.Fprintf(&b, "tektifin_http_requests_total %d\n", c.httpRequestsTotal.Load())

		b.WriteString("# HELP tektifin_auth_failures_total Total authentication failures.\n")
		b.WriteString("# TYPE tektifin_auth_failures_total counter\n")
		fmt.Fprintf(&b, "tektifin_auth_failures_total %d\n", c.authFailuresTotal.Load())

		b.WriteString("# HELP tektifin_scan_last_timestamp_seconds Unix timestamp of the last completed library scan.\n")
		b.WriteString("# TYPE tektifin_scan_last_timestamp_seconds gauge\n")
		fmt.Fprintf(&b, "tektifin_scan_last_timestamp_seconds %d\n", c.lastScanUnix.Load())

		b.WriteString("# HELP go_goroutines Number of goroutines that currently exist.\n")
		b.WriteString("# TYPE go_goroutines gauge\n")
		fmt.Fprintf(&b, "go_goroutines %d\n", runtime.NumGoroutine())

		b.WriteString("# HELP go_memstats_alloc_bytes Bytes allocated and still in use (runtime.MemStats.Alloc).\n")
		b.WriteString("# TYPE go_memstats_alloc_bytes gauge\n")
		fmt.Fprintf(&b, "go_memstats_alloc_bytes %d\n", mem.Alloc)

		b.WriteString("# HELP go_memstats_heap_inuse_bytes Bytes in in-use heap spans (runtime.MemStats.HeapInuse).\n")
		b.WriteString("# TYPE go_memstats_heap_inuse_bytes gauge\n")
		fmt.Fprintf(&b, "go_memstats_heap_inuse_bytes %d\n", mem.HeapInuse)

		b.WriteString("# HELP go_memstats_sys_bytes Bytes obtained from the OS (runtime.MemStats.Sys).\n")
		b.WriteString("# TYPE go_memstats_sys_bytes gauge\n")
		fmt.Fprintf(&b, "go_memstats_sys_bytes %d\n", mem.Sys)

		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(b.String()))
	}
}

// labelEscaper escapes the three characters Prometheus label values require:
// backslash, double quote and line feed. strings.Replacer scans left to right
// in a single pass, so escape sequences are never re-escaped.
var labelEscaper = strings.NewReplacer(
	`\`, `\\`,
	`"`, `\"`,
	"\n", `\n`,
)

// escapeLabelValue renders s safe for use inside a double-quoted Prometheus
// label value.
func escapeLabelValue(s string) string {
	return labelEscaper.Replace(s)
}
