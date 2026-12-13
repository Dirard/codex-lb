package images

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

var (
	ErrInvalidResponse      = errors.New("images: malformed response or missing image")
	ErrResponseTooLarge     = errors.New("images: response exceeds size limit")
	ErrStreamingUnsupported = errors.New("images: server does not support image streaming")
)

// TransportError wraps a network failure. The operation may have executed.
type TransportError struct{ cause error }

func (e *TransportError) Error() string { return "images: HTTP transport failed" }
func (e *TransportError) Unwrap() error { return e.cause }

func transportError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return &TransportError{cause: err}
}

// APIError reports an HTTP or in-stream failure. Message and Code are
// untrusted provider fields. Error deliberately omits them from log output.
type APIError struct {
	Status    int
	RequestID string
	Type      string
	Code      string
	Message   string
	Param     string
}

func (e *APIError) Error() string {
	if e.Status/100 == 2 {
		return "images: provider reported a failure"
	}
	return fmt.Sprintf("images: request failed (HTTP %d)", e.Status)
}

func (e *APIError) Is(target error) bool {
	return target == ErrStreamingUnsupported && e.Status == http.StatusBadRequest &&
		(e.Param == "stream" || strings.Contains(strings.ToLower(e.Message), "streaming image responses are not supported"))
}

// RefusalError is a content policy refusal. Inspect Code and Message for the reason.
type RefusalError struct{ APIError }

func (e *RefusalError) Error() string { return "images: content refused" }
func (e *RefusalError) Unwrap() error { return &e.APIError }

// UsageLimitError reports an exhausted quota. ResetsAt is UTC or zero if unknown.
type UsageLimitError struct {
	APIError
	LimitID string
	RateLimitWindow
	Primary, Secondary *RateLimitWindow
}

// RateLimitWindow describes one reported quota period.
type RateLimitWindow struct {
	ResetsAt      time.Time
	UsedPercent   float64
	WindowMinutes int
	hasPercent    bool
}

func (e *UsageLimitError) Error() string { return "images: usage limit reached" }
func (e *UsageLimitError) Unwrap() error { return &e.APIError }

type problem struct {
	Code            string  `json:"code"`
	Message         string  `json:"message"`
	Type            string  `json:"type"`
	Param           string  `json:"param"`
	ResetsAt        int64   `json:"resets_at"`
	ResetsInSeconds float64 `json:"resets_in_seconds"`
	WindowMinutes   int     `json:"limit_window_minutes"`
}

func readAPIError(ctx context.Context, resp *http.Response) error {
	payload, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return transportError(ctx, err)
	}
	var reply struct {
		problem
		Error *problem `json:"error"`
	}
	if len(payload) <= maxResponseBytes {
		_ = json.Unmarshal(payload, &reply)
	}
	if reply.Error != nil {
		return reply.Error.classify(resp)
	}
	return reply.problem.classify(resp)
}

// classify handles the same error codes in HTTP bodies and flat or nested SSE events.
func (p problem) classify(resp *http.Response) error {
	api := APIError{Status: resp.StatusCode, RequestID: resp.Header.Get("X-Request-ID"),
		Type: p.Type, Code: p.Code, Message: p.Message, Param: p.Param}
	id := strings.TrimSpace(resp.Header.Get("X-Codex-Active-Limit"))
	limited := resp.StatusCode == http.StatusTooManyRequests &&
		(strings.Contains(strings.ToLower(id), "image") || id == "" && imageWindowExhausted(resp.Header))
	for _, reason := range []string{p.Code, p.Type} {
		switch reason {
		case "moderation_blocked", "invalid_prompt", "content_policy_violation", "safety_violation", "cyber_policy", "bio_policy":
			return &RefusalError{APIError: api}
		case "account_stream_cap":
			return &api
		case "rate_limit_exceeded":
			// A quota refusal can arrive in an event after HTTP 200.
			if (p.WindowMinutes > 0 && (p.ResetsAt > 0 || p.ResetsInSeconds > 0)) ||
				(id == "" && imageWindowExhausted(resp.Header)) {
				limited = true
			}
		case "usage_limit_reached", "image_generation_limit", "usage_not_included", "insufficient_quota", "api_key_limit_exceeded",
			"credit_balance_exhausted", "organization_spend_limit_exceeded", "project_spend_limit_exceeded", "organization_usage_limit_exceeded":
			limited = true
		}
	}
	if !limited {
		return &api
	}
	limit := &UsageLimitError{APIError: api, LimitID: id}
	limit.setWindow(resp.Header, p, time.Now().UTC())
	return limit
}

// Generic throttling can also be unrelated to the image quota.
func imageWindowExhausted(h http.Header) bool {
	for _, key := range []string{"X-Image-Gen-Primary-Used-Percent", "X-Image-Gen-Secondary-Used-Percent"} {
		if used, err := strconv.ParseFloat(h.Get(key), 64); err == nil && used >= 100 {
			return true
		}
	}
	return false
}

// setWindow prefers the active image window headers, then the image and
// Codex copies. Of two exhausted windows, the later reset is decisive.
func (e *UsageLimitError) setWindow(h http.Header, p problem, now time.Time) {
	prefixes := []string{"X-Image-Gen", "X-Codex"}
	if e.LimitID != "" {
		prefixes = append([]string{"X-" + strings.ReplaceAll(e.LimitID, "_", "-")}, prefixes...)
	}
	e.Primary = readWindow(h, prefixes, "-Primary-", now)
	e.Secondary = readWindow(h, prefixes, "-Secondary-", now)
	var selected *RateLimitWindow
	for _, window := range []*RateLimitWindow{e.Primary, e.Secondary} {
		if window == nil || window.hasPercent && window.UsedPercent < 100 {
			continue
		}
		if window.UsedPercent < 100 && p.WindowMinutes > 0 && window.WindowMinutes > 0 && window.WindowMinutes != p.WindowMinutes {
			continue
		}
		if selected == nil || window.UsedPercent >= 100 && (selected.UsedPercent < 100 || window.ResetsAt.After(selected.ResetsAt)) ||
			selected.UsedPercent < 100 && selected.WindowMinutes == 0 && p.WindowMinutes > 0 && window.WindowMinutes == p.WindowMinutes {
			selected = window
		}
	}
	if selected != nil {
		e.RateLimitWindow = *selected
	}
	if e.WindowMinutes == 0 {
		e.WindowMinutes = p.WindowMinutes
	}
	// With two blocking windows the body may describe only the first one.
	// Neither its reset nor Retry-After can shorten the wait for the other.
	bothExhausted := e.Primary != nil && e.Primary.UsedPercent >= 100 &&
		e.Secondary != nil && e.Secondary.UsedPercent >= 100
	reset := resetTime(p.ResetsAt, p.ResetsInSeconds, now)
	if !reset.IsZero() && (!bothExhausted || reset.After(e.ResetsAt)) {
		e.ResetsAt = reset
	}
	if !bothExhausted && !e.ResetsAt.IsZero() {
		return
	}
	retry := h.Get("Retry-After")
	retryAt, err := http.ParseTime(retry)
	if err != nil {
		wait, _ := strconv.ParseFloat(retry, 64)
		retryAt = resetTime(0, wait, now)
	}
	if retryAt.After(e.ResetsAt) {
		e.ResetsAt = retryAt.UTC()
	}
}

// A deployment may forward the usage percentage under the active limit
// and the reset time under X-Image-Gen or X-Codex for the same window.
func readWindow(h http.Header, prefixes []string, suffix string, now time.Time) *RateLimitWindow {
	var window RateLimitWindow
	for _, prefix := range prefixes {
		key := prefix + suffix
		if !window.hasPercent {
			used, err := strconv.ParseFloat(h.Get(key+"Used-Percent"), 64)
			window.UsedPercent, window.hasPercent = used, err == nil
		}
		if window.WindowMinutes == 0 {
			window.WindowMinutes, _ = strconv.Atoi(h.Get(key + "Window-Minutes"))
		}
		if window.ResetsAt.IsZero() {
			at, _ := strconv.ParseInt(h.Get(key+"Reset-At"), 10, 64)
			wait, _ := strconv.ParseFloat(h.Get(key+"Reset-After-Seconds"), 64)
			window.ResetsAt = resetTime(at, wait, now)
		}
	}
	if window.ResetsAt.IsZero() && !window.hasPercent && window.WindowMinutes == 0 {
		return nil
	}
	return &window
}

func resetTime(unix int64, seconds float64, now time.Time) time.Time {
	if unix > 0 {
		return time.Unix(unix, 0).UTC()
	}
	if seconds > 0 && seconds < 1<<33 {
		return now.Add(time.Duration(seconds * float64(time.Second)))
	}
	return time.Time{}
}
