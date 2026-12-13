package upstream

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMissingStreamContentTypeStillRequiresValidProtocol(t *testing.T) {
	const completed = "event: response.completed\ndata: " + `{"type":"response.completed","response":{"id":"r","status":"completed","usage":{"input_tokens":9,"output_tokens":6}}}` + "\n\n"
	for _, test := range []struct {
		name, contentType, body string
		allowMissing, success   bool
	}{
		{"subscription missing header", "", completed, true, true},
		{"external missing header", "", completed, false, false},
		{"explicit SSE", "text/event-stream; charset=utf-8", completed, false, true},
		{"explicit JSON", "application/json", completed, true, false},
		{"explicit HTML", "text/html", completed, true, false},
		{"headerless HTML", "", "<html>not a model response</html>", true, false},
		{"invalid JSON event", "", "data: not JSON\n\n", true, false},
		{"missing terminal", "", "data: {\"type\":\"response.created\"}\n\n", true, false},
		{"missing usage", "", "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"r\",\"status\":\"completed\"}}\n\n", true, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header()["Content-Type"] = nil
				if test.contentType != "" {
					w.Header().Set("Content-Type", test.contentType)
				}
				_, _ = w.Write([]byte(test.body))
			}))
			defer server.Close()
			adapter := New(server.Client(), nil)
			defer adapter.Close()
			capabilities := ResponsesCapabilities()
			capabilities.AllowMissingSSEContentType = test.allowMissing
			completedEvents := 0
			result, err := adapter.OpenStream(context.Background(), testTarget(server.URL, capabilities), Request{Body: json.RawMessage(`{"model":"gpt-6-luna","input":"Say OK.","stream":true}`)}, func(event Event) error {
				if event.Type == "response.completed" {
					completedEvents++
				}
				return nil
			})
			if test.success {
				if err != nil || !result.UsageKnown || result.Usage.InputTokens != 9 || result.Usage.OutputTokens != 6 || completedEvents != 1 {
					t.Fatalf("valid stream lost: result=%+v completed=%d err=%v", result, completedEvents, err)
				}
			} else if err == nil || completedEvents != 0 {
				t.Fatalf("invalid stream was accepted: completed=%d err=%v", completedEvents, err)
			}
		})
	}
}

func TestChatGPTResponsesSSENameSuppliesMissingJSONType(t *testing.T) {
	const delta = `{"delta":"hi","sequence_number":9007199254740993}`
	const typed = `{ "type": "response.in_progress", "value": 1.50 }`
	const end = `{"response":{"id":"r","status":"completed","usage":{"input_tokens":2,"output_tokens":1}}}`
	stream := "event: response.output_text.delta\ndata: " + delta + "\n\nevent: ignored\ndata: " + typed + "\n\nevent: response.completed\ndata: " + end + "\n\n"
	for _, bridge := range []bool{true, false} {
		target := testTarget("https://upstream.invalid", ResponsesCapabilities())
		target.SSEToWebSocket = bridge
		adapter := New(&http.Client{Transport: memoryStreamTransport{[]byte(stream)}}, nil)
		defer adapter.Close()
		log, emit := collectEvents()
		result, err := adapter.OpenStream(t.Context(), target, Request{Body: []byte(`{"model":"m","input":"hi","stream":true}`)}, emit)
		if err != nil || !result.UsageKnown || len(log.events) != 3 || string(log.events[1].Data) != typed {
			t.Fatalf("bridge=%t: lost events, usage or original typed data: %v", bridge, err)
		}
		if !bridge {
			if string(log.events[0].Data) != delta || string(log.events[2].Data) != end {
				t.Fatal("ordinary SSE data changed")
			}
			continue
		}
		for _, event := range log.events {
			header, err := decodeEventHeader(event.Data)
			if err != nil || header.Type == "" || header.Type != event.Type {
				t.Fatalf("missing JSON type for %s: %v", event.Type, err)
			}
		}
		if !bytes.Contains(log.events[0].Data, []byte(`"sequence_number":9007199254740993`)) {
			t.Fatal("sequence number lost precision")
		}
	}
}

func TestChatGPTResponsesSSEInvalidNameOrObject(t *testing.T) {
	for _, tc := range []struct{ name, data string }{
		{"response.created", "null"},
		{"response.create", "{}"},
		{"response.interrupt.accepted", "{}"},
		{"arbitrary_event", "{}"},
		{"response." + strings.Repeat("x", 128), "{}"},
		{"response.created\x00", "{}"},
		{"response.created", "{} {}"},
	} {
		target := testTarget("https://upstream.invalid", ResponsesCapabilities())
		target.SSEToWebSocket = true
		stream := "event: " + tc.name + "\ndata: " + tc.data + "\n\n"
		adapter := New(&http.Client{Transport: memoryStreamTransport{[]byte(stream)}}, nil)
		defer adapter.Close()
		log, emit := collectEvents()
		_, err := adapter.OpenStream(t.Context(), target, Request{Body: []byte(`{"model":"m","input":"hi","stream":true}`)}, emit)
		var failure *Error
		if !errors.As(err, &failure) || failure.Code != ErrorCodeInvalidStream || len(log.events) != 0 {
			t.Fatalf("invalid SSE event %q: emitted=%d err=%v", tc.name, len(log.events), err)
		}
	}
}
