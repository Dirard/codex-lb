package provider

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"codex-lb/internal/application"
)

// Only the provider's exact refusal of audio input may move a turn
// (specs/audio-capable-routing.md R1).
func TestAudioRefusalIsRecognizedExactly(t *testing.T) {
	body := func(kind, code, param, message string) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`{"error":{"type":%q,"code":%q,"param":%q,"message":%q}}`, kind, code, param, message))
	}
	exact := body("invalid_request_error", "invalid_value", "input", application.AudioRefusalMessage)
	failure := func(code string, status int) error { return providerFailure(code, status, true) }
	for name, tc := range map[string]struct {
		err  error
		body json.RawMessage
		want bool
	}{
		"status 400":         {failure("invalid_value", 400), exact, true},
		"status 422":         {failure("invalid_value", 422), exact, true},
		"no status":          {failure("invalid_value", 0), exact, true},
		"failed terminal":    {nil, body("", "invalid_value", "", application.AudioRefusalMessage), true},
		"server error":       {failure("invalid_value", 500), exact, false},
		"another code":       {failure("upstream_error", 400), exact, false},
		"another type":       {failure("invalid_value", 400), body("server_error", "invalid_value", "input", application.AudioRefusalMessage), false},
		"another parameter":  {failure("invalid_value", 400), body("invalid_request_error", "invalid_value", "tools", application.AudioRefusalMessage), false},
		"another message":    {failure("invalid_value", 400), body("invalid_request_error", "invalid_value", "input", "Image input is not supported by this model."), false},
		"no provider answer": {failure("invalid_value", 400), nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			got := chatGPTAudioRefusal(tc.err, tc.body)
			var refused *application.ProviderFailure
			if errors.As(got, &refused) && refused.AudioRefused != tc.want || tc.want && refused == nil || !tc.want && got != tc.err {
				t.Fatalf("%+v", got)
			}
		})
	}
}
