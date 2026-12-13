package images_test

import (
	"bytes"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Dirard/codex-lb/sdk/go/images"
)

func TestImageFormats(t *testing.T) {
	// All fixtures are 1x2 pixels. The three WebP files use VP8, VP8L and VP8X.
	for _, tc := range []struct{ kind, encoded string }{
		{"image/jpeg", base64.StdEncoding.EncodeToString(jpegFile(t))},
		{"image/gif", "R0lGODdhAQACAIEAAAQICgAAAAAAAAAAACwAAAAAAQACAAAIBQABAAgIADs="},
		{"image/webp", "UklGRioAAABXRUJQVlA4IB4AAABwAQCdASoBAAIAAUAmJZwCdAFAAAD+/OcCLvyAAAA="},
		{"image/webp", "UklGRiIAAABXRUJQVlA4TBUAAAAvAEAAAAdQBAJJW7ztr0L/44iI/gcA"},
		{"image/webp", "UklGRkgAAABXRUJQVlA4WAoAAAAQAAAAAAAAAQAAQUxQSAMAAAAAMjIAVlA4IB4AAABwAQCdASoBAAIAAUAmJZwCdAFAAAD+/OcCLvyAAAA="},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, `{"data":[{"b64_json":"`+tc.encoded+`"}]}`)
			}))
			defer s.Close()
			c := newClient(t, images.Config{BaseURL: s.URL})
			r, err := c.Generate(t.Context(), images.GenerateRequest{Prompt: "photo"})
			if err != nil {
				t.Fatal(err)
			}
			img := r.Image()
			if img.MediaType != tc.kind || img.Width != 1 || img.Height != 2 || base64.StdEncoding.EncodeToString(img.Data) != tc.encoded {
				t.Error("did not preserve the image file and dimensions")
			}
		})
	}
}

func TestTruncatedImages(t *testing.T) {
	png := pngFile(t, 3, true)
	jpeg := jpegFile(t)
	corrupt := bytes.Clone(png)
	corrupt[bytes.Index(corrupt, []byte("IDAT"))+4] ^= 1
	metadataOnly := []byte("RIFF\x20\x00\x00\x00WEBPVP8X\x0a\x00\x00\x00" + strings.Repeat("\x00", 10) + "ICCP\x02\x00\x00\x00ab")
	for _, data := range [][]byte{png[:33], png[:len(png)-1], corrupt, jpeg[:len(jpeg)-2], []byte("GIF89a"), []byte("RIFF1234WEBPVP8L0000"), metadataOnly} {
		body := `{"data":[{"b64_json":"` + base64.StdEncoding.EncodeToString(data) + `"}]}`
		if err := failOnce(t, 200, nil, body); !errors.Is(err, images.ErrInvalidResponse) {
			t.Fatal(err)
		}
	}
}

func TestUsageAliasesAndLateInvalidEvent(t *testing.T) {
	file := pngFile(t, 2, true)
	image := `"b64_json":"` + base64.StdEncoding.EncodeToString(file) + `"`
	usage := `"usage":{"prompt_tokens":4,"completion_tokens":9,"prompt_tokens_details":{"text_tokens":4},"completion_tokens_details":{"image_tokens":9}}`
	want := images.Usage{InputTokens: 4, InputTextTokens: 4, OutputTokens: 9, OutputImageTokens: 9, TotalTokens: 13}
	both := strings.Replace(usage, "{", `{"input_tokens":4,"output_tokens":9,"total_tokens":13,`, 1)
	event := "event: image_generation.completed\ndata: {" + image + "," + usage + "}\n\n"
	badImage := `data: {"type":"image_generation.completed","b64_json":"YQ=="}`
	badUsage := "event: image_generation.completed\ndata: {" + image + `,"usage":{"input_tokens":4,"output_tokens":-1}}`
	for _, tc := range []struct {
		name, body string
		stream     bool
		wantImages int
		wantUsage  images.Usage
		wantErr    error
	}{
		{"chat counters", `{"data":[{` + image + `}],` + usage + `}`, false, 1, want, nil},
		{"both counter names", `{"data":[{` + image + `}],` + both + `}`, false, 1, want, nil},
		{"request usage repeated per image", event + event, true, 2, want, nil},
		{"invalid subsequent image", event + badImage, true, 1, want, images.ErrInvalidResponse},
		{"invalid usage with a valid image", badUsage, true, 1, images.Usage{}, images.ErrInvalidResponse},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				if tc.stream {
					w.Header().Set("Content-Type", "text/event-stream")
				}
				_, _ = io.WriteString(w, tc.body)
			}))
			defer s.Close()
			c := newClient(t, images.Config{BaseURL: s.URL})
			r, err := c.Generate(t.Context(), images.GenerateRequest{Prompt: "photo", Options: images.Options{Stream: tc.stream, N: 2}})
			if err != nil || !bytes.Equal(r.Image().Data, file) || calls.Load() != 1 {
				t.Fatalf("missing image or repeated operation: %v", err)
			}
			if r.Usage != tc.wantUsage || len(r.Images) != tc.wantImages || !errors.Is(r.StreamError, tc.wantErr) {
				t.Fatalf("got %d images, %+v, stream error %v", len(r.Images), r.Usage, r.StreamError)
			}
		})
	}
}

func TestInvalidUsage(t *testing.T) {
	file := base64.StdEncoding.EncodeToString(pngFile(t, 2, true))
	for _, usage := range []string{
		`{"input_tokens":0,"prompt_tokens":4,"completion_tokens":9}`,
		`{"input_tokens":4,"output_tokens":9,"completion_tokens":0}`,
		`{"input_tokens":4,"completion_tokens":9,"total_tokens":0}`,
		`{"input_tokens":4,"completion_tokens":-1}`,
		`{"prompt_tokens":null,"input_tokens":0,"output_tokens":9}`,
		`{"prompt_tokens":9223372036854775807,"output_tokens":1}`,
		`{"prompt_tokens":3}`,
	} {
		body := `{"data":[{"b64_json":"` + file + `"}],"usage":` + usage + `}`
		if err := failOnce(t, 200, nil, body); !errors.Is(err, images.ErrInvalidResponse) {
			t.Fatal(err)
		}
	}
}
