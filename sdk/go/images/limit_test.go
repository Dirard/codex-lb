package images_test

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/Dirard/codex-lb/sdk/go/images"
)

func TestLimitImageHeadersWithoutActiveLimit(t *testing.T) {
	const exceeded = `{"error":{"code":"rate_limit_exceeded"}}`
	for _, name := range []string{"Primary", "Secondary"} {
		t.Run(name, func(t *testing.T) {
			headers := map[string]string{
				"X-Image-Gen-" + name + "-Used-Percent": "100",
				"X-Image-Gen-" + name + "-Reset-At":     "1793390082",
			}
			var limit *images.UsageLimitError
			err := failOnce(t, http.StatusTooManyRequests, headers, exceeded)
			if !errors.As(err, &limit) || limit.UsedPercent != 100 || limit.ResetsAt.Unix() != 1793390082 {
				t.Fatalf("missing image quota: %v", err)
			}
			err = failOnce(t, http.StatusTooManyRequests, headers, `{"error":{"message":"Image quota exhausted"}}`)
			if !errors.As(err, &limit) || limit.ResetsAt.Unix() != 1793390082 {
				t.Fatal("lost exhausted image headers without a provider code")
			}
			err = failOnce(t, http.StatusTooManyRequests, headers, `{"error":{"type":"rate_limit_exceeded","code":"account_stream_cap"}}`)
			if errors.As(err, &limit) {
				t.Fatal("concurrency cap classified as image quota")
			}
		})
	}
	for _, headers := range []map[string]string{
		{"X-Codex-Primary-Used-Percent": "100"},
		{"X-Image-Gen-Primary-Used-Percent": "99"},
	} {
		var limit *images.UsageLimitError
		if errors.As(failOnce(t, http.StatusTooManyRequests, headers, exceeded), &limit) {
			t.Fatal("generic throttle classified as image quota")
		}
	}
}

func TestStreamQuotaWindowAfterHTTP200(t *testing.T) {
	err := failOnce(t, http.StatusOK, map[string]string{"Content-Type": "text/event-stream"},
		"event: error\ndata: "+`{"error":{"code":"rate_limit_exceeded","limit_window_minutes":60,"resets_at":1793390082}}`+"\n\n")
	var limit *images.UsageLimitError
	if !errors.As(err, &limit) || limit.WindowMinutes != 60 || limit.ResetsAt.Unix() != 1793390082 {
		t.Fatalf("stream lost the image quota window: %v", err)
	}
}

func TestLimitIgnoresUnexhaustedWindow(t *testing.T) {
	before := time.Now()
	err := failOnce(t, 429, map[string]string{
		"X-Image-Gen-Primary-Used-Percent":        "35",
		"X-Image-Gen-Primary-Window-Minutes":      "60",
		"X-Image-Gen-Primary-Reset-After-Seconds": "30",
		"Retry-After": "3600",
	}, `{"error":{"code":"usage_limit_reached","limit_window_minutes":1440}}`)
	var limit *images.UsageLimitError
	if !errors.As(err, &limit) || limit.WindowMinutes != 1440 || limit.ResetsAt.Before(before.Add(time.Hour)) {
		t.Fatal("the available window overrode the exhausted window")
	}
}

func TestLimitSelectsMatchingWindowDurationWithoutPercentages(t *testing.T) {
	before := time.Now()
	err := failOnce(t, 429, map[string]string{
		"X-Image-Gen-Primary-Reset-After-Seconds":   "30",
		"X-Image-Gen-Secondary-Window-Minutes":      "1440",
		"X-Image-Gen-Secondary-Reset-After-Seconds": "3600",
	}, `{"error":{"code":"usage_limit_reached","limit_window_minutes":1440}}`)
	var limit *images.UsageLimitError
	if !errors.As(err, &limit) || limit.ResetsAt.Before(before.Add(time.Hour)) {
		t.Fatal("ignored the matching window")
	}
}

func TestLimitTwoExhaustedWindows(t *testing.T) {
	for _, tc := range []struct {
		name, primary, secondary, retry, body string
		windowMinutes                         int
		wantAfterPrimary                      time.Duration
	}{
		{"secondary resets last", "60", "120", "90", "30", 1440, time.Minute},
		{"primary resets last", "120", "60", "90", "30", 300, 0},
		{"retry after both", "60", "120", "180", "30", 1440, 2 * time.Minute},
		{"body after both", "60", "120", "90", "180", 1440, 2 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := failOnce(t, http.StatusTooManyRequests, map[string]string{
				"X-Image-Gen-Primary-Used-Percent":          "100",
				"X-Image-Gen-Primary-Window-Minutes":        "300",
				"X-Image-Gen-Primary-Reset-After-Seconds":   tc.primary,
				"X-Image-Gen-Secondary-Used-Percent":        "100",
				"X-Image-Gen-Secondary-Window-Minutes":      "1440",
				"X-Image-Gen-Secondary-Reset-After-Seconds": tc.secondary,
				"Retry-After": tc.retry,
			}, `{"error":{"code":"usage_limit_reached","resets_in_seconds":`+tc.body+`}}`)
			var limit *images.UsageLimitError
			if !errors.As(err, &limit) || limit.Primary == nil || limit.Secondary == nil {
				t.Fatal("expected both quota windows")
			}
			if limit.WindowMinutes != tc.windowMinutes || limit.ResetsAt.Sub(limit.Primary.ResetsAt) != tc.wantAfterPrimary {
				t.Fatalf("unexpected effective window: %+v", limit.RateLimitWindow)
			}
		})
	}
}
