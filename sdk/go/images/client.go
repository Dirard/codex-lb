package images

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"mime"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	DefaultTimeout         = 3 * time.Minute
	DefaultMaxRequestBytes = 64 << 20
	maxInputs              = 16
	maxImages              = 10
)

// Auth supplies a bearer token for each call. A nil Auth sends no credentials.
type Auth func() string

// BearerToken uses a fixed key.
func BearerToken(key string) Auth { return func() string { return key } }

// BearerFromEnv looks up the key on every call, including after key rotation.
func BearerFromEnv(name string) Auth { return func() string { return os.Getenv(name) } }

// Config selects a codex-lb deployment and a deadline for the entire call.
type Config struct {
	BaseURL         string
	Auth            Auth
	HTTPClient      *http.Client
	Timeout         time.Duration // Zero selects DefaultTimeout.
	MaxRequestBytes int           // Encoded JSON body limit. Zero selects DefaultMaxRequestBytes.
}

// Client is safe to share between callers when its Auth and HTTP transport are.
type Client struct {
	base            string
	auth            Auth
	http            http.Client
	timeout         time.Duration
	maxRequestBytes int
}

// NewClient accepts a /v1 or /backend-api/codex base URL, optionally behind
// a path prefix. A bare origin uses /v1. Redirects are always disabled.
func NewClient(cfg Config) (*Client, error) {
	base := strings.TrimRight(cfg.BaseURL, "/")
	u, err := url.Parse(base)
	if err != nil || u.Hostname() == "" || (u.Scheme != "https" && u.Scheme != "http") ||
		u.User != nil || strings.ContainsAny(base, "?#") {
		return nil, errors.New("images: BaseURL must be an HTTP(S) URL without credentials, query or fragment")
	}
	if u.Path == "" {
		base += "/v1"
	} else if !strings.HasSuffix(base, "/v1") && !strings.HasSuffix(base, "/backend-api/codex") {
		return nil, errors.New("images: BaseURL path must end in /v1 or /backend-api/codex")
	}
	if cfg.Timeout < 0 {
		return nil, errors.New("images: Timeout cannot be negative")
	}
	if cfg.Timeout == 0 {
		cfg.Timeout = DefaultTimeout
	}
	if cfg.MaxRequestBytes < 0 {
		return nil, errors.New("images: MaxRequestBytes cannot be negative")
	}
	if cfg.MaxRequestBytes == 0 {
		cfg.MaxRequestBytes = DefaultMaxRequestBytes
	}
	client := &Client{base: base, auth: cfg.Auth, timeout: cfg.Timeout, maxRequestBytes: cfg.MaxRequestBytes}
	if cfg.HTTPClient != nil {
		client.http = *cfg.HTTPClient
	}
	client.http.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return client, nil
}

// Draw chooses generation for a prompt alone and editing for a base with
// optional references and mask. Both ask for up to three draft frames.
func (c *Client) Draw(ctx context.Context, req DrawRequest) (*Result, error) {
	options := Options{Model: req.Model, Size: req.Size, Quality: req.Quality, PartialImages: MaxPartialImages}
	if options.Quality == "" {
		options.Quality = QualityMedium
	}
	if req.Transparent {
		options.Background = BackgroundTransparent
	}
	if req.OnFrame != nil {
		options.OnPartialImage = func(p PartialImage) { req.OnFrame(p.Index+1, p.Data) }
	}
	if len(req.Images) == 0 {
		if len(req.Mask) != 0 {
			return nil, errors.New("images: mask requires a base image")
		}
		return c.Generate(ctx, GenerateRequest{Prompt: req.Prompt, Options: options})
	}
	if len(req.Images) > maxInputs {
		return nil, errors.New("images: edit accepts at most 16 input images")
	}
	edit := EditRequest{Prompt: req.Prompt, Options: options}
	for _, data := range req.Images {
		edit.Images = append(edit.Images, ImageBytes(data))
	}
	if len(req.Mask) != 0 {
		mask := ImageBytes(req.Mask)
		edit.Mask = &mask
	}
	return c.Edit(ctx, edit)
}

// Generate posts a prompt to /images/generations.
func (c *Client) Generate(ctx context.Context, req GenerateRequest) (*Result, error) {
	return c.post(ctx, "/images/generations", request{Prompt: req.Prompt, Options: req.Options})
}

// Edit posts the ordered inputs to /images/edits.
func (c *Client) Edit(ctx context.Context, req EditRequest) (*Result, error) {
	if len(req.Images) < 1 || len(req.Images) > maxInputs {
		return nil, errors.New("images: edit needs 1 to 16 input images")
	}
	return c.post(ctx, "/images/edits", request(req))
}

type request struct {
	Prompt        string        `json:"prompt"`
	Images        []InputImage  `json:"images,omitempty"`
	Mask          *InputImage   `json:"mask,omitempty"`
	InputFidelity InputFidelity `json:"input_fidelity,omitempty"`
	Options
}

func (r *request) prepare(maxRequestBytes int) error {
	if len(r.Prompt) > utf8.UTFMax*32000 || !utf8.ValidString(r.Prompt) || strings.TrimSpace(r.Prompt) == "" || utf8.RuneCountInString(r.Prompt) > 32000 {
		return errors.New("images: prompt must contain 1 to 32000 characters")
	}
	if r.Model == "" {
		r.Model = DefaultModel
	}
	if len(r.Model) > 128 || !strings.HasPrefix(strings.ToLower(r.Model), "gpt-image-") {
		return errors.New("images: model must be a gpt-image model")
	}
	if len(r.Size) > 128 || len(r.Quality) > 128 || len(r.Background) > 128 || len(r.OutputFormat) > 128 ||
		len(r.Moderation) > 128 || len(r.InputFidelity) > 128 {
		return errors.New("images: image option too long")
	}
	if r.N < 0 || r.N > maxImages {
		return errors.New("images: N must be between 1 and 10 or left unset")
	}
	if r.OutputCompression != nil && (*r.OutputCompression < 0 || *r.OutputCompression > 100) {
		return errors.New("images: OutputCompression must be between 0 and 100")
	}
	if r.PartialImages < 0 || r.PartialImages > MaxPartialImages {
		return errors.New("images: PartialImages must be between 0 and 3")
	}
	if r.PartialImages == 0 && r.OnPartialImage != nil {
		r.PartialImages = MaxPartialImages
	}
	r.Stream = r.Stream || r.PartialImages > 0
	return validateInputs(r.Images, r.Mask, maxRequestBytes)
}

// post makes one bounded attempt. A failed round trip may already have incurred a charge.
func (c *Client) post(ctx context.Context, path string, body request) (*Result, error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := body.prepare(c.maxRequestBytes); err != nil {
		return nil, err
	}
	payload, err := json.Marshal(body)
	if err != nil || len(payload) > c.maxRequestBytes {
		return nil, errors.New("images: cannot encode JSON within request size limit")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+path, bytes.NewReader(payload))
	if err != nil {
		return nil, errors.New("images: invalid endpoint")
	}
	req.GetBody = nil // Never offer a transport a rewindable POST.
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if body.Stream {
		req.Header.Set("Accept", "text/event-stream")
	}
	if c.auth != nil {
		token := strings.TrimSpace(c.auth())
		if token == "" || strings.ContainsAny(token, " \t\r\n") {
			return nil, errors.New("images: missing or invalid bearer key")
		}
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, transportError(ctx, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return nil, readAPIError(ctx, resp)
	}
	contentType, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	var result *Result
	if contentType == "text/event-stream" {
		result, err = readStream(ctx, resp, body.OnPartialImage)
	} else {
		// In particular a streaming edit may receive the ordinary JSON result.
		result, err = readJSON(ctx, resp)
	}
	if err != nil {
		return nil, err
	}
	result.RequestID = resp.Header.Get("X-Request-ID")
	result.ImagegenRequestID = resp.Header.Get("X-Codex-Imagegen-Request-ID")
	return result, nil
}
