package images_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Dirard/codex-lb/sdk/go/images"
)

func newClient(t *testing.T, cfg images.Config) *images.Client {
	t.Helper()
	c, err := images.NewClient(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func pngFile(t *testing.T, size int, opaque bool) []byte {
	t.Helper()
	pic := image.NewNRGBA(image.Rect(0, 0, size, size))
	if opaque {
		for x := range size {
			for y := range size {
				pic.Set(x, y, color.White)
			}
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, pic); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func jpegFile(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, image.NewGray(image.Rect(0, 0, 1, 2)), nil); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func checkRequest(t *testing.T, r *http.Request, path, key, accept string, fields map[string]any) {
	t.Helper()
	if r.Method != "POST" || r.URL.Path != path || r.Header.Get("Authorization") != "Bearer "+key ||
		r.Header.Get("Content-Type") != "application/json" || r.Header.Get("Accept") != accept {
		t.Errorf("unexpected method, path or headers on %s %s", r.Method, r.URL.Path)
	}
	var body map[string]any
	if json.NewDecoder(r.Body).Decode(&body) != nil || !reflect.DeepEqual(body, fields) {
		t.Errorf("unexpected request fields on %s", path)
	}
}

func TestGenerateOptionsAndJSON(t *testing.T) {
	file, other := pngFile(t, 3, true), pngFile(t, 2, true)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		checkRequest(t, r, "/v1/images/generations", "fixed", "application/json", map[string]any{
			"model": "gpt-image-2.5-flare", "prompt": "маяк", "size": "1024x1536", "quality": "high",
			"background": "opaque", "n": float64(2), "output_format": "png", "output_compression": float64(0), "moderation": "auto",
		})
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Request-ID", "req-1")
		w.Header().Set("X-Codex-Imagegen-Request-ID", "req-2")
		_, _ = io.WriteString(w, `{"created":1793303698,"background":"opaque","output_format":"png","quality":"low","size":"1254x1254",
			"data":[{"b64_json":"`+base64.StdEncoding.EncodeToString(file)+`","generation_id":"gen-1","revised_prompt":"маяк у моря"},{"b64_json":"`+base64.StdEncoding.EncodeToString(other)+`"}],
			"usage":{"input_tokens":21,"input_tokens_details":{"image_tokens":1,"text_tokens":20},
			"output_tokens":515,"output_tokens_details":{"image_tokens":513,"text_tokens":2},"total_tokens":536}}`)
	}))
	defer s.Close()
	c := newClient(t, images.Config{BaseURL: s.URL + "/v1/", Auth: images.BearerToken("fixed")})
	compression := 0
	result, err := c.Generate(t.Context(), images.GenerateRequest{
		Prompt: "маяк",
		Options: images.Options{
			Model: "gpt-image-2.5-flare", Size: "1024x1536", Quality: images.QualityHigh, Background: images.BackgroundOpaque, N: 2,
			OutputFormat: images.OutputFormatPNG, OutputCompression: &compression, Moderation: images.ModerationAuto,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	first := result.Image()
	if len(result.Images) != 2 || !bytes.Equal(result.Images[1].Data, other) || !bytes.Equal(first.Data, file) || first.RevisedPrompt != "маяк у моря" ||
		first.GenerationID != "gen-1" || first.Width != 3 || first.Height != 3 || first.MediaType != "image/png" {
		t.Fatal("incorrect decoded images")
	}
	if result.Size != "1254x1254" || result.Quality != images.QualityLow || result.Background != images.BackgroundOpaque ||
		result.OutputFormat != images.OutputFormatPNG || result.Created.Unix() != 1793303698 || result.RequestID != "req-1" || result.ImagegenRequestID != "req-2" {
		t.Fatal("missing response metadata")
	}
	want := images.Usage{InputTokens: 21, InputTextTokens: 20, InputImageTokens: 1, OutputTokens: 515, OutputTextTokens: 2, OutputImageTokens: 513, TotalTokens: 536}
	if result.Usage != want {
		t.Fatalf("usage = %+v", result.Usage)
	}
}

func TestDrawChoosesRouteAndRotatesBearer(t *testing.T) {
	t.Setenv("DRAW_TEST_KEY", "first")
	base, mask := pngFile(t, 4, true), pngFile(t, 4, false)
	ref := jpegFile(t)
	encode := base64.StdEncoding.EncodeToString
	asURL := func(kind string, file []byte) map[string]any {
		return map[string]any{"image_url": "data:image/" + kind + ";base64," + base64.StdEncoding.EncodeToString(file)}
	}
	const root = "/backend-api/codex"
	var calls atomic.Int32
	frameSeen := make(chan struct{})
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch calls.Add(1) {
		case 1:
			checkRequest(t, r, root+"/images/generations", "first", "text/event-stream", map[string]any{
				"prompt": "маяк", "model": "gpt-image-2", "quality": "medium", "size": "1024x1024", "stream": true, "partial_images": float64(3),
			})
			w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
			_, _ = io.WriteString(w, ": ping\r\n\r\nevent: keepalive\ndata: {}\n\n"+
				"event: image_generation.partial_image\r\ndata: {\"partial_image_index\":0,\r\ndata: \"b64_json\":\""+encode(ref)+"\"}\r\n\r\n")
			w.(http.Flusher).Flush()
			select {
			case <-frameSeen:
			case <-r.Context().Done():
				return
			}
			_, _ = io.WriteString(w, "data: "+`{"type":"image_generation.completed","created_at":1793308156,"b64_json":"`+encode(base)+`",`+
				`"revised_prompt":"морской маяк","usage":{"input_tokens":120,"output_tokens":4200}}`+"\n\ndata: [DONE]\n\n")
		case 2:
			checkRequest(t, r, root+"/images/edits", "second", "text/event-stream", map[string]any{
				"prompt": "сохрани цвет", "model": "gpt-image-2", "quality": "low", "size": "auto", "stream": true,
				"partial_images": float64(3), "background": "transparent", "mask": asURL("png", mask),
				"images": []any{asURL("png", base), asURL("jpeg", ref)},
			})
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"data":[{"b64_json":"`+encode(mask)+`"}],"usage":{"input_tokens":900,"output_tokens":4200}}`)
		default:
			t.Error("unexpected repeat")
			w.WriteHeader(500)
		}
	}))
	defer s.Close()
	c := newClient(t, images.Config{BaseURL: s.URL + root, Auth: images.BearerFromEnv("DRAW_TEST_KEY"), HTTPClient: s.Client(), Timeout: 5 * time.Second})
	out, err := c.Draw(t.Context(), images.DrawRequest{Prompt: "маяк", Size: "1024x1024", OnFrame: func(n int, data []byte) {
		if n != 1 || !bytes.Equal(data, ref) {
			t.Error("unexpected draft")
		}
		close(frameSeen)
	}})
	if err != nil || out.StreamError != nil || out.PartialImages != 1 || !bytes.Equal(out.Image().Data, base) || out.Image().RevisedPrompt != "морской маяк" ||
		out.Usage.TotalTokens != 4320 || out.Created.Unix() != 1793308156 {
		t.Fatalf("streamed drawing failed: %v", err)
	}
	t.Setenv("DRAW_TEST_KEY", "second")
	out, err = c.Draw(t.Context(), images.DrawRequest{Prompt: "сохрани цвет", Size: images.SizeAuto, Quality: images.QualityLow,
		Transparent: true, Images: [][]byte{base, ref}, Mask: mask})
	if err != nil || out.PartialImages != 0 || !bytes.Equal(out.Image().Data, mask) || out.Usage.InputTokens != 900 || calls.Load() != 2 {
		t.Fatalf("streaming edit with JSON response failed: %v", err)
	}
}

func TestEditReferencesAndLateFailure(t *testing.T) {
	file := pngFile(t, 1, true)
	var calls atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		checkRequest(t, r, "/v1/images/edits", "test", "text/event-stream", map[string]any{
			"model": "gpt-image-2", "prompt": "edit", "stream": true, "input_fidelity": "high", "partial_images": float64(2),
			"images": []any{map[string]any{"file_id": "file-owned"}, map[string]any{"image_url": "https://example.invalid/ref.png"}},
		})
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "event: image_edit.completed\ndata: "+`{"b64_json":"`+base64.StdEncoding.EncodeToString(file)+`","generation_id":"gen"}`+"\n\ndata: [DONE]\n\n"+
			"event: error\ndata: "+`{"type":"error","error":{"code":"usage_unavailable","message":"private"}}`+"\n\n")
	}))
	defer s.Close()
	c := newClient(t, images.Config{BaseURL: s.URL, Auth: images.BearerToken("test")})
	out, err := c.Edit(t.Context(), images.EditRequest{Prompt: "edit",
		Images:        []images.InputImage{images.ImageFileID("file-owned"), images.ImageURL("https://example.invalid/ref.png")},
		InputFidelity: images.InputFidelityHigh, Options: images.Options{PartialImages: 2}})
	var api *images.APIError
	if err != nil || !errors.As(out.StreamError, &api) || api.Code != "usage_unavailable" || strings.Contains(out.StreamError.Error(), "private") ||
		!bytes.Equal(out.Image().Data, file) || out.Image().GenerationID != "gen" || calls.Load() != 1 {
		t.Fatalf("lost completed image or repeated operation: %v", err)
	}
}

func TestValidateBeforeDispatch(t *testing.T) {
	for _, raw := range []string{"ftp://localhost", "https:///v1", "http://private@localhost/v1", "https://localhost/v1?private", "https://localhost/v1#private", "https://localhost/responses"} {
		if _, err := images.NewClient(images.Config{BaseURL: raw}); err == nil || strings.Contains(err.Error(), "private") {
			t.Error("expected sanitized configuration error")
		}
	}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("unexpected request") }))
	defer s.Close()
	c := newClient(t, images.Config{BaseURL: s.URL})
	ctx := t.Context()
	for _, req := range []images.GenerateRequest{
		{Prompt: " \n"}, {Prompt: strings.Repeat("ж", 32001)}, {Prompt: "x", Options: images.Options{N: 11}},
		{Prompt: "x", Options: images.Options{Model: "gpt-6"}}, {Prompt: "x", Options: images.Options{PartialImages: 4}},
	} {
		if _, err := c.Generate(ctx, req); err == nil {
			t.Error("invalid generation accepted")
		}
	}
	base := pngFile(t, 3, true)
	for _, mask := range [][]byte{base, pngFile(t, 2, false)} {
		if _, err := c.Draw(ctx, images.DrawRequest{Prompt: "x", Images: [][]byte{base}, Mask: mask}); err == nil {
			t.Error("invalid mask accepted")
		}
	}
	if _, err := c.Draw(ctx, images.DrawRequest{Prompt: "x", Mask: base}); err == nil {
		t.Error("mask without base accepted")
	}
	for _, inputs := range [][]images.InputImage{nil, {images.ImageBytes(nil)}, make([]images.InputImage, 17), {images.ImageURL("file:///example")}} {
		if _, err := c.Edit(ctx, images.EditRequest{Prompt: "x", Images: inputs}); err == nil {
			t.Error("invalid edit accepted")
		}
	}
	t.Setenv("DRAW_MISSING_KEY", "")
	c = newClient(t, images.Config{BaseURL: s.URL, Auth: images.BearerFromEnv("DRAW_MISSING_KEY")})
	if _, err := c.Generate(ctx, images.GenerateRequest{Prompt: "x"}); err == nil {
		t.Error("empty credential accepted")
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := c.Generate(canceled, images.GenerateRequest{Prompt: "x"}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestMaxRequestBytes(t *testing.T) {
	file := pngFile(t, 2, true)
	encoded := base64.StdEncoding.EncodeToString(file)
	req := images.EditRequest{Prompt: "x", Images: []images.InputImage{images.ImageBytes(file)}}
	length := len(`{"prompt":"x","images":[{"image_url":"data:image/png;base64,` + encoded + `"}],"model":"gpt-image-2"}`)
	var calls atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.ContentLength != int64(length) {
			t.Error("unexpected encoded request size")
		}
		_, _ = io.WriteString(w, `{"data":[{"b64_json":"`+encoded+`"}]}`)
	}))
	defer s.Close()
	if _, err := images.NewClient(images.Config{BaseURL: s.URL, MaxRequestBytes: -1}); err == nil {
		t.Fatal("accepted negative limit")
	}
	for _, limit := range []int{len(file), length - 1, length, 0, 128 << 20} {
		c := newClient(t, images.Config{BaseURL: s.URL, MaxRequestBytes: limit})
		_, err := c.Edit(t.Context(), req)
		if (err != nil) != (limit > 0 && limit < length) {
			t.Fatalf("limit %d: %v", limit, err)
		}
	}
	if calls.Load() != 3 {
		t.Error("oversized request reached the server")
	}
}
