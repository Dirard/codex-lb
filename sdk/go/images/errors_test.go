package images_test

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Dirard/codex-lb/sdk/go/images"
)

// failOnce exercises the public call path and checks that even an uncertain
// failure does not issue another paid request or expose the response text.
func failOnce(t *testing.T, status int, headers map[string]string, payload string) error {
	t.Helper()
	var calls atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/v1/images/generations" {
			t.Error("unexpected fallback")
		}
		for k, v := range headers {
			w.Header().Set(k, v)
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, payload)
	}))
	defer s.Close()
	c := newClient(t, images.Config{BaseURL: s.URL + "/v1", Auth: images.BearerToken("private")})
	out, err := c.Generate(t.Context(), images.GenerateRequest{Prompt: "private", Options: images.Options{Stream: true}})
	if err == nil || out != nil || calls.Load() != 1 || strings.Contains(err.Error(), "private") {
		t.Fatal("expected one sanitized failed attempt")
	}
	return err
}

func TestQuotaAfterLongErrorMessage(t *testing.T) {
	payload := `{"error":{"message":"` + strings.Repeat("x", 65536) + `","code":"usage_limit_reached","resets_at":1793390082}}`
	var limit *images.UsageLimitError
	if !errors.As(failOnce(t, 429, nil, payload), &limit) || limit.ResetsAt.Unix() != 1793390082 {
		t.Fatal("lost the quota code or reset after a long provider message")
	}
}

func TestRefusalAndStreamErrors(t *testing.T) {
	sse := map[string]string{"Content-Type": "text/event-stream"}
	for name, payload := range map[string]string{
		"flat":       "event: error\ndata: " + `{"type":"error","code":"moderation_blocked","message":"private"}` + "\n\n",
		"nested":     "data: " + `{"type":"image_generation.failed","error":{"code":"moderation_blocked","message":"private"}}`,
		"event_name": "event: error\ndata: " + `{"code":"moderation_blocked","message":"private"}`,
		"flat_type":  "event: error\ndata: " + `{"type":"invalid_request_error","code":"moderation_blocked","message":"private"}`,
		"http":       `{"error":{"code":"moderation_blocked","type":"invalid_request_error","message":"private"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			status, headers := 200, sse
			if name == "http" {
				status, headers = 400, nil
			}
			err := failOnce(t, status, headers, payload)
			var refused *images.RefusalError
			if !errors.As(err, &refused) || refused.Code != "moderation_blocked" || refused.Message != "private" {
				t.Fatalf("refusal = %T", err)
			}
		})
	}
	err := failOnce(t, 200, sse, "event: keepalive\ndata: {}\n\nevent: error\ndata: "+`{"error":{"code":"invalid_upstream_response","message":"private"}}`)
	var api *images.APIError
	if !errors.As(err, &api) || api.Code != "invalid_upstream_response" {
		t.Fatalf("stream failure = %T", err)
	}
	err = failOnce(t, 400, nil, `{"error":{"code":"invalid_request","param":"stream","message":"private"}}`)
	if !errors.Is(err, images.ErrStreamingUnsupported) {
		t.Fatal(err)
	}
}

func TestLimitResetSources(t *testing.T) {
	const limited = `{"error":{"type":"usage_limit_reached","message":"private"}}`
	for _, tc := range []struct {
		name    string
		headers map[string]string
		payload string
		reset   int64
	}{
		{"body", map[string]string{"Retry-After": "60"}, `{"error":{"code":"usage_limit_reached","resets_at":1793308156}}`, 1793308156},
		{"active limit", map[string]string{
			"X-Codex-Active-Limit":                        "imagegen_premium",
			"X-Imagegen-Premium-Primary-Used-Percent":     "35",
			"X-Imagegen-Premium-Primary-Reset-At":         "1793308156",
			"X-Imagegen-Premium-Secondary-Used-Percent":   "100",
			"X-Imagegen-Premium-Secondary-Window-Minutes": "1440",
			"X-Imagegen-Premium-Secondary-Reset-At":       "1793390082",
			"X-Image-Gen-Primary-Reset-At":                "1793308157",
			"X-Codex-Primary-Reset-At":                    "1793308158",
			"Retry-After":                                 "3600",
		}, limited, 1793390082},
		{"image headers", map[string]string{"X-Image-Gen-Primary-Reset-At": "1793308157"}, limited, 1793308157},
		{"split headers", map[string]string{
			"X-Codex-Active-Limit":                      "imagegen_premium",
			"X-Imagegen-Premium-Secondary-Used-Percent": "100",
			"X-Image-Gen-Primary-Reset-At":              "1793308157",
			"X-Codex-Secondary-Reset-At":                "1793390082",
		}, limited, 1793390082},
		{"retry date", map[string]string{"Retry-After": time.Unix(1793390082, 0).UTC().Format(http.TimeFormat)}, limited, 1793390082},
		{"unknown", nil, limited, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := failOnce(t, 429, tc.headers, tc.payload)
			var limit *images.UsageLimitError
			if !errors.As(err, &limit) || limit.LimitID != tc.headers["X-Codex-Active-Limit"] ||
				tc.reset == 0 && !limit.ResetsAt.IsZero() || tc.reset != 0 && !limit.ResetsAt.Equal(time.Unix(tc.reset, 0)) {
				t.Fatalf("unexpected limit reset: %v", err)
			}
			if tc.name == "active limit" && (limit.WindowMinutes != 1440 || limit.UsedPercent != 100) {
				t.Error("did not select exhausted window")
			}
		})
	}
	for _, headers := range []map[string]string{
		{"Retry-After": "90"},
		{"X-Codex-Active-Limit": "image_gen", "X-Codex-Primary-Reset-After-Seconds": "90"},
	} {
		before := time.Now()
		err := failOnce(t, 429, headers, limited)
		var limit *images.UsageLimitError
		if !errors.As(err, &limit) || limit.ResetsAt.Before(before.Add(90*time.Second)) || limit.ResetsAt.After(time.Now().Add(90*time.Second)) {
			t.Error("relative reset was not preserved")
		}
	}
	err := failOnce(t, 200, map[string]string{"Content-Type": "text/event-stream"}, "event: error\ndata: "+`{"type":"error","code":"image_generation_limit","resets_at":1793390082}`)
	var limit *images.UsageLimitError
	if !errors.As(err, &limit) || limit.ResetsAt.Unix() != 1793390082 {
		t.Fatal("missing reset time for in-stream error")
	}
	err = failOnce(t, 429, nil, `{"error":{"type":"rate_limit_error","code":"account_stream_cap"}}`)
	if errors.As(err, &limit) {
		t.Fatal("concurrency cap classified as image quota")
	}
}

func TestMalformedAndOversizedResponses(t *testing.T) {
	file := base64.StdEncoding.EncodeToString(pngFile(t, 1, false))
	for _, raw := range []string{
		`private`, `{}`, `{"data":[]}`, `{"data":[{"b64_json":""}]}`, `{"data":[{"b64_json":"not private base64"}]}`,
		`{"data":[{"url":"https://example.invalid/private"}]}`, `{"data":[` + strings.Repeat(`{"b64_json":"`+file+`"},`, 10) + `{}]}`,
		`{"data":[{"b64_json":"YQ=="}]}`, `{"data":[{"b64_json":"iVBORw0KGgo="}]}`,
	} {
		if err := failOnce(t, 200, nil, raw); !errors.Is(err, images.ErrInvalidResponse) {
			t.Fatal(err)
		}
	}
	for _, raw := range []string{
		"data: [DONE]\n\n", "event: keepalive\ndata: {}\n\n",
		"event: image_edit.completed\ndata: {}\n\n", "event: image_edit.partial_image\ndata: " + `{"b64_json":"YQ=="}`,
		"event: image_edit.completed\ndata: private\n\n",
		"event: image_edit.completed\ndata: " + `{"b64_json":"YQ=="}`,
		"event: image_edit.partial_image\ndata: " + `{"b64_json":"YQ=="}` + "\n\nevent: image_edit.completed\ndata: " + `{"b64_json":"` + file + `"}`,
	} {
		if err := failOnce(t, 200, map[string]string{"Content-Type": "text/event-stream"}, raw); !errors.Is(err, images.ErrInvalidResponse) {
			t.Fatal(err)
		}
	}
	err := failOnce(t, 200, map[string]string{"Content-Length": "33554433"}, "")
	if !errors.Is(err, images.ErrResponseTooLarge) {
		t.Fatal(err)
	}
}

func TestStopsOnRedirectAndServerFailure(t *testing.T) {
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("redirect followed") }))
	defer redirect.Close()
	for _, status := range []int{302, 307, 308, 401, 502, 503} {
		err := failOnce(t, status, map[string]string{"Location": redirect.URL}, `{"error":{"code":"private","message":"private"}}`)
		var api *images.APIError
		if !errors.As(err, &api) || api.Status != status {
			t.Fatalf("status %d: %v", status, err)
		}
	}
}

func TestCancellationTimeoutAndDisconnect(t *testing.T) {
	file := base64.StdEncoding.EncodeToString(pngFile(t, 1, false))
	var calls atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		switch calls.Add(1) {
		case 1:
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: "+`{"type":"image_generation.partial_image","partial_image_index":0,"b64_json":"`+file+`"}`+"\n\n")
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		case 2:
			panic(http.ErrAbortHandler)
		default:
			t.Error("unexpected replay")
		}
	}))
	defer s.Close()
	hc := s.Client()
	c := newClient(t, images.Config{BaseURL: s.URL, Timeout: 5 * time.Second, HTTPClient: hc})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	_, err := c.Generate(ctx, images.GenerateRequest{Prompt: "x", Options: images.Options{OnPartialImage: func(p images.PartialImage) {
		if p.Index != 0 {
			t.Error("wrong SDK partial index")
		}
		cancel()
	}}})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation: %v", err)
	}
	_, err = c.Generate(t.Context(), images.GenerateRequest{Prompt: "x"})
	var transport *images.TransportError
	if !errors.As(err, &transport) || calls.Load() != 2 {
		t.Fatalf("disconnect: %v", err)
	}
	short := newClient(t, images.Config{BaseURL: s.URL, Timeout: time.Nanosecond})
	_, err = short.Generate(t.Context(), images.GenerateRequest{Prompt: "x"})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("timeout: %v", err)
	}
	if hc.CheckRedirect != nil || hc.Timeout != 0 {
		t.Fatal("modified caller's HTTP client")
	}
}
