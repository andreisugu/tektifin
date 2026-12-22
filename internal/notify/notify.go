// Package notify dispatches Tektifin event notifications to outbound
// webhooks (optionally signed with HMAC-SHA256) and to an Apprise API HTTP
// bridge. It uses only the standard library and starts no persistent
// background goroutines: Dispatch is synchronous and bounded by the caller's
// context and the HTTP client timeout.
package notify

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Supported event types.
const (
	EventLibraryAdded  = "library.added"
	EventPlaybackStart = "playback.start"
	EventPlaybackStop  = "playback.stop"
	EventAuthFailed    = "auth.failed"
)

const (
	// userAgent identifies Tektifin on outbound notification requests.
	userAgent = "Tektifin"
	// maxDrainBytes bounds how much of a response body is drained so the
	// connection can close cleanly without reading an unbounded body.
	maxDrainBytes = 64 << 10 // 64 KiB
	// maxRedirects caps redirect following, mirroring the net/http default.
	maxRedirects = 10
)

// WebhookTarget is one outbound webhook endpoint.
type WebhookTarget struct {
	// URL is the http(s) endpoint events are POSTed to.
	URL string
	// Secret optionally keys the X-Tektifin-Signature-256 HMAC-SHA256
	// signature computed over the exact request body. Empty disables signing.
	Secret string
	// Events lists the subscribed event types; empty subscribes to all.
	Events []string
}

// AppriseConfig configures the Apprise API HTTP bridge.
type AppriseConfig struct {
	// URL is the Apprise API endpoint, e.g. http://127.0.0.1:8000/notify.
	// Empty disables the bridge.
	URL string
	// Tags is the optional Apprise tag list sent as the "tag" field.
	Tags string
}

// Event is a single notification dispatched to every matching target.
type Event struct {
	Type       string         `json:"type"`
	Timestamp  string         `json:"timestamp"`
	ServerName string         `json:"server_name"`
	Title      string         `json:"title"`
	Message    string         `json:"message"`
	Data       map[string]any `json:"data,omitempty"`
}

// Dispatcher fans events out to the configured webhook targets and the
// optional Apprise bridge.
type Dispatcher struct {
	webhooks []WebhookTarget
	apprise  *AppriseConfig
	client   *http.Client
}

// ValidateURL restricts notification targets to http and https URLs with a
// non-empty host. Local and LAN hosts are intentionally allowed: self-hosters
// commonly run Apprise, n8n or Home Assistant on loopback or Docker service
// names, while file://, gopher:// and host-less URLs are rejected.
func ValidateURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("notify: invalid URL %q: %w", raw, err)
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https":
	default:
		return fmt.Errorf("notify: invalid URL %q: scheme must be http or https", raw)
	}
	if u.Host == "" {
		return fmt.Errorf("notify: invalid URL %q: empty host", raw)
	}
	return nil
}

// NewDispatcher builds a Dispatcher for the given webhook targets and
// Apprise config, validating every URL up front. A zero AppriseConfig
// disables the bridge.
func NewDispatcher(targets []WebhookTarget, apprise AppriseConfig) (*Dispatcher, error) {
	d := &Dispatcher{client: newHTTPClient()}
	for _, t := range targets {
		if err := ValidateURL(t.URL); err != nil {
			return nil, err
		}
		d.webhooks = append(d.webhooks, t)
	}
	if apprise.URL != "" {
		if err := ValidateURL(apprise.URL); err != nil {
			return nil, err
		}
		cfg := apprise
		d.apprise = &cfg
	}
	return d, nil
}

// newHTTPClient returns the bounded client used for all outbound requests.
// Keep-alives are disabled so no idle-connection goroutines linger between
// dispatches, and redirects are only followed to http/https URLs.
func newHTTPClient() *http.Client {
	return &http.Client{
		Timeout: 8 * time.Second,
		Transport: &http.Transport{
			DisableKeepAlives:   true,
			TLSHandshakeTimeout: 5 * time.Second,
		},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= maxRedirects {
				return errors.New("notify: too many redirects")
			}
			switch strings.ToLower(req.URL.Scheme) {
			case "http", "https":
				return nil
			default:
				return fmt.Errorf("notify: refusing redirect to scheme %q", req.URL.Scheme)
			}
		},
	}
}

// matches reports whether the target subscribes to the given event type.
func (t WebhookTarget) matches(eventType string) bool {
	if len(t.Events) == 0 {
		return true
	}
	for _, e := range t.Events {
		if e == eventType {
			return true
		}
	}
	return false
}

// Dispatch sends ev to every matching webhook target and to the Apprise
// bridge when configured. It is synchronous: the caller bounds the total
// time via ctx. All targets are attempted even when some fail; the returned
// error joins the per-target failures (nil when every target succeeded or
// none are configured).
func (d *Dispatcher) Dispatch(ctx context.Context, ev Event) error {
	if ctx == nil {
		ctx = context.Background()
	}

	body, err := json.Marshal(ev)
	if err != nil {
		return fmt.Errorf("notify: marshal event %q: %w", ev.Type, err)
	}

	var errs []error
	for _, t := range d.webhooks {
		if !t.matches(ev.Type) {
			continue
		}
		if err := d.sendWebhook(ctx, t, ev, body); err != nil {
			errs = append(errs, err)
		}
	}
	if d.apprise != nil {
		if err := d.sendApprise(ctx, *d.apprise, ev); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// sendWebhook POSTs the marshaled event to one webhook target, attaching the
// HMAC-SHA256 signature header when the target has a secret.
func (d *Dispatcher) sendWebhook(ctx context.Context, t WebhookTarget, ev Event, body []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.URL, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("notify: webhook %s: %w", t.URL, err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("X-Tektifin-Event", ev.Type)
	if t.Secret != "" {
		req.Header.Set("X-Tektifin-Signature-256", "sha256="+hex.EncodeToString(sign(t.Secret, body)))
	}
	return d.do(req, "webhook "+t.URL)
}

// sign returns the HMAC-SHA256 of body under secret.
func sign(secret string, body []byte) []byte {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return mac.Sum(nil)
}

// apprisePayload is the standard Apprise API JSON body. Tag is omitted when
// empty.
type apprisePayload struct {
	Title string `json:"title"`
	Body  string `json:"body"`
	Tag   string `json:"tag,omitempty"`
}

// sendApprise POSTs the event to the Apprise API bridge using its standard
// {"title", "body", "tag"} payload.
func (d *Dispatcher) sendApprise(ctx context.Context, cfg AppriseConfig, ev Event) error {
	payload, err := json.Marshal(apprisePayload{Title: ev.Title, Body: ev.Message, Tag: cfg.Tags})
	if err != nil {
		return fmt.Errorf("notify: apprise %s: marshal payload: %w", cfg.URL, err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.URL, bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("notify: apprise %s: %w", cfg.URL, err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", userAgent)
	return d.do(req, "apprise "+cfg.URL)
}

// do performs one outbound request, draining at most maxDrainBytes of the
// response body and treating non-2xx statuses as failures.
func (d *Dispatcher) do(req *http.Request, what string) error {
	resp, err := d.client.Do(req)
	if err != nil {
		return fmt.Errorf("notify: %s: %w", what, err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxDrainBytes))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("notify: %s: unexpected status %s", what, resp.Status)
	}
	return nil
}
