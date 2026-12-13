package httpapi_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Dirard/codex-lb/sdk/go/images"

	"codex-lb/internal/adapters/httpapi"
	"codex-lb/internal/application"
	"codex-lb/internal/domain"
)

// Only the upstream is simulated. Both operations use the public SDK and a
// credential issued by the administrator for an image-only group.
func TestImagesSDKAndAdminAccounting(t *testing.T) {
	file := func(red uint8) []byte {
		t.Helper()
		var buf bytes.Buffer
		pic := image.NewNRGBA(image.Rect(0, 0, 2, 2))
		pic.Set(0, 0, color.NRGBA{R: red, A: 127})
		if err := png.Encode(&buf, pic); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}
	base, reference, mask, output := file(1), file(2), file(3), file(4)
	encode := base64.StdEncoding.EncodeToString
	f := newImageFixture(t, 1, func(call imageCall, index int) (int, string) {
		switch {
		case index == 0 && call.path == "/codex/images/generations":
			early := "event: image_generation.partial_image\ndata: " +
				`{"type":"image_generation.partial_image","partial_image_index":0,"b64_json":"` + encode(base) + `"}` + "\n\n"
			return http.StatusOK, early + strings.ReplaceAll(imageStreamOK, "aGVsbG8=", encode(output))
		case index == 1 && call.path == "/codex/images/edits":
			type input struct {
				URL string `json:"image_url"`
			}
			var body struct {
				Images     []input
				Mask       input
				Background string
			}
			if json.Unmarshal(call.body, &body) != nil || len(body.Images) != 2 || !strings.HasSuffix(body.Images[0].URL, encode(base)) ||
				!strings.HasSuffix(body.Images[1].URL, encode(reference)) || !strings.HasSuffix(body.Mask.URL, encode(mask)) || body.Background != "transparent" {
				t.Error("edit did not preserve the base, reference, mask and transparency")
			}
			return http.StatusOK, strings.ReplaceAll(imageOK, "aGVsbG8=", encode(output))
		default:
			t.Error("unexpected provider request")
			return http.StatusBadRequest, "{}"
		}
	})
	api := httpapi.New(f.store, f.vault, httpapi.Config{DashboardAuthMode: "disabled"}, nil)
	admin := &keyAdmin{handler: api.Handler(nil, nil)}
	var group domain.AccountGroup
	g := admin.do(t, "POST", "/api/account-groups", `{"name":"Artists","imagesOnly":true,"accountIds":["wire-account"],"limits":[]}`)
	if g.Code != http.StatusOK || json.Unmarshal(g.Body.Bytes(), &group) != nil || !group.ImagesOnly {
		t.Fatalf("group creation: %d", g.Code)
	}
	var issued struct {
		Key                 string
		EffectiveImagesOnly bool
	}
	k := admin.do(t, "POST", "/api/api-keys", `{"name":"Draw","groupId":"`+group.ID+`"}`)
	if k.Code != http.StatusOK || json.Unmarshal(k.Body.Bytes(), &issued) != nil || !issued.EffectiveImagesOnly {
		t.Fatalf("key creation: %d", k.Code)
	}
	lb := httptest.NewServer(f.mux)
	defer lb.Close()
	frames := 0
	for i, prefix := range []string{"/v1", "/backend-api/codex"} {
		client, err := images.NewClient(images.Config{BaseURL: lb.URL + prefix, Auth: images.BearerToken(issued.Key), HTTPClient: lb.Client()})
		if err != nil {
			t.Fatal(err)
		}
		req := images.DrawRequest{Prompt: "Draw", Transparent: true, OnFrame: func(index int, data []byte) {
			if !bytes.Equal(data, base) || index != 1 {
				t.Error("incorrect partial frame")
			}
			frames++
		}}
		if i == 1 {
			req.Images, req.Mask = [][]byte{base, reference}, mask
		}
		got, err := client.Draw(t.Context(), req)
		if err != nil {
			t.Fatalf("%s SDK: %v", prefix, err)
		}
		if !bytes.Equal(got.Image().Data, output) || got.Usage.InputTokens != 21 || got.Usage.OutputTokens != 515 {
			t.Fatal("incorrect final image or usage")
		}
	}
	if frames != 1 || len(f.stub.snapshot()) != 2 || f.pending(t) != 0 {
		t.Fatal("unexpected output count or pending usage")
	}
	report, err := application.ImagesSummary(t.Context(), f.store, application.ImagesSummaryParams{Days: 7}, time.Now().Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	want := domain.ImageMetrics{Generations: 1, Edits: 1, CostMicrodollars: 2 * imageOKCost}
	if report.Totals != want || len(report.Keys) != 1 || report.Keys[0].Usage != want || len(report.Groups) != 1 || report.Groups[0].Usage != want {
		t.Fatalf("unexpected image totals: %+v", report.Totals)
	}
}
