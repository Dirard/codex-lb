package application

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"codex-lb/internal/domain"
)

func TestReplayPreservesAnsweredToolsAndDropsOwnerState(t *testing.T) {
	key := domain.APIKey{AllowedModels: []string{"gpt-6-sol"}}
	request, err := parseResponse(json.RawMessage(`{"model":"gpt-6-sol-2026-09-22","previous_response_id":"old","turn_state":"private-owner-state","input":[{"type":"function_call_output","call_id":"call_1","output":"done"}],"text":{"format":{"type":"json_object"}},"metadata":{"keep":"yes"}}`), key, domain.RuntimeSettings{}, false)
	if err != nil {
		t.Fatal(err)
	}
	history := responseContext{Items: []json.RawMessage{
		json.RawMessage(`{"role":"user","content":"request"}`),
		json.RawMessage(`{"type":"reasoning","encrypted_content":"owner-bound"}`),
		json.RawMessage(`{"type":"function_call","id":"old-item-id","call_id":"call_1","name":"tool","arguments":"{}"}`),
	}}
	body, err := replayBody(request, history)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"previous_response_id", "turn_state", "owner-bound", "old-item-id"} {
		if strings.Contains(string(body), forbidden) {
			t.Fatalf("replay kept %s", forbidden)
		}
	}
	for _, required := range []string{"call_1", "function_call_output", "json_object", "metadata"} {
		if !strings.Contains(string(body), required) {
			t.Fatalf("replay lost %s", required)
		}
	}
	if _, err := replayBody(request, responseContext{}); err == nil {
		t.Fatal("orphan tool output replayed")
	}
	history.Items = append(history.Items, json.RawMessage(`{"type":"input_file","file_id":"file_test"}`))
	if _, err := replayBody(request, history); err == nil {
		t.Fatal("account-owned file replayed")
	}
	if _, err := parseResponse(json.RawMessage(`{"model":"gpt-6-solar","input":"hi"}`), key, domain.RuntimeSettings{}, false); err == nil {
		t.Fatal("pricing alias expanded model access")
	}
	if _, err := parseResponse(json.RawMessage(`{"model":"gpt-6-sol","input":null}`), key, domain.RuntimeSettings{}, false); err == nil {
		t.Fatal("null input accepted")
	}
}

// specs/chat-account-continuity.md R1 and R2.
func TestReplayKeepsOnlyPortableCodexItems(t *testing.T) {
	const compaction = `{"type":"compaction","id":"cmp_1","encrypted_content":"past"}`
	bundle := func(tool string) string {
		return `{"type":"additional_tools","role":"developer","tools":[` + tool + `]}`
	}
	namespace := func(tool string) string {
		return bundle(`{"type":"namespace","name":"files","description":"Files","tools":[` + tool + `]}`)
	}
	for name, test := range map[string]struct {
		item, keeps string
		source      bool
	}{
		"agent message":                    {item: `{"type":"agent_message","id":"amsg_1","author":"/root","recipient":"/root/a","content":[{"type":"encrypted_content","encrypted_content":"task"}]}`, keeps: "task"},
		"plain agent message, source":      {item: `{"type":"agent_message","author":"/root","recipient":"/root/a","content":[{"type":"input_text","text":"task"}]}`, keeps: "task", source: true},
		"compaction":                       {item: compaction, keeps: "past"},
		"context compaction":               {item: `{"type":"context_compaction","encrypted_content":"past"}`, keeps: "past"},
		"tool search":                      {item: `{"type":"tool_search_output","call_id":"s","status":"completed","execution":"client","tools":[{"type":"function","name":"read","defer_loading":true}]}`, keeps: "defer_loading"},
		"generated image":                  {item: `{"type":"image_generation_call","id":"ig_1","status":"completed","result":"aW1n"}`, keeps: "ig_1"},
		"image removed by Codex":           {item: `{"type":"image_generation_call","id":"ig_1","status":"completed","result":""}`, keeps: "ig_1"},
		"deferred custom tool":             {item: namespace(`{"type":"custom","name":"exec","defer_loading":true}`), keeps: "defer_loading"},
		"tool of a later Codex":            {item: bundle(`{"type":"new_tool","setting":{"a":1}}`), keeps: "new_tool"},
		"search tool":                      {item: bundle(`{"type":"tool_search","execution":"client","parameters":{"properties":{"file_id":{"type":"string"}}}}`), keeps: "execution"},
		"found tool with a file parameter": {item: `{"type":"tool_search_output","call_id":"s","status":"completed","execution":"client","tools":[{"type":"namespace","name":"drive","tools":[{"type":"function","name":"read","parameters":{"properties":{"file_id":{"type":"string"}}}}]}]}`, keeps: "drive"},
		"report without a call":            {item: `{"type":"function_call_output","name":"context","output":"file-upload is broken"}`, keeps: "file-upload"},
		"words that look like files":       {item: `{"role":"assistant","content":"file_a.go has the bug"}`, keeps: "file_a.go"},
		"result of an unknown call":        {item: `{"type":"function_call_output","call_id":"c","output":"done"}`},
		"uploaded file":                    {item: `{"role":"user","content":[{"type":"input_image","image_url":"file-8F3kQm2LrT5vXy7ZaBcDeF"}]}`},
		"container":                        {item: bundle(`{"type":"code_interpreter","container":"cntr_1"}`)},
		"web search with new settings":     {item: bundle(`{"type":"web_search","external_web_access":true,"indexed_web_access":false,"search_content_types":["text"]}`), keeps: "indexed_web_access"},
		"namespace":                        {item: namespace(`{"type":"custom","name":"exec"}`), keeps: "exec"},
		"agent message without author":     {item: `{"type":"agent_message","recipient":"/root/a","content":[{"type":"input_text","text":"task"}]}`},
		"agent message without content":    {item: `{"type":"agent_message","author":"/root","recipient":"/root/a"}`},
		"encrypted agent message, source":  {item: `{"type":"agent_message","author":"/root","recipient":"/root/a","content":[{"type":"encrypted_content","encrypted_content":"task"}]}`, source: true},
		"compaction of a source":           {item: compaction, source: true},
		"empty compaction":                 {item: `{"type":"compaction","id":"cmp_1"}`},
		"stored item":                      {item: `{"type":"item_reference","id":"msg_1"}`},
		"connector call":                   {item: `{"type":"mcp_call","id":"mcp_1","name":"read"}`},
		"file inside an agent message":     {item: `{"type":"agent_message","author":"/root","recipient":"/root/a","content":[{"type":"input_file","file_id":"file-a"}]}`},
		"store inside a namespace":         {item: namespace(`{"type":"file_search","vector_store_ids":["vs_1"]}`)},
		"connector inside a namespace":     {item: namespace(`{"type":"mcp","server_url":"https://example.test"}`)},
		"connector found by tool search":   {item: `{"type":"tool_search_output","call_id":"s","status":"completed","execution":"client","tools":[{"type":"mcp","server_url":"https://example.test"}]}`},
	} {
		t.Run(name, func(t *testing.T) {
			request := responseRequest{Object: map[string]json.RawMessage{}, PreserveReasoning: test.source, Input: []json.RawMessage{json.RawMessage(test.item), json.RawMessage(`{"role":"user","content":"next"}`)}}
			body, err := replayBody(request, responseContext{})
			if (err == nil) != (test.keeps != "") || !strings.Contains(string(body), test.keeps) {
				t.Fatalf("replay: %v %s", err, body)
			}
			if !test.source && accountBoundItems(request.Input) && err == nil {
				t.Fatal("a portable item pins the request")
			}
		})
	}
}

func TestSelectionStrategiesAndWeights(t *testing.T) {
	proxy := &Proxy{}
	now := time.Now()
	soon, later := now.Add(time.Hour), now.Add(48*time.Hour)
	choices := func() []accountCandidate {
		return []accountCandidate{
			{account: domain.Account{ID: "a", PlanType: "plus"}, primary: 70, secondary: 20, secondaryKnown: true, secondaryReset: &later},
			{account: domain.Account{ID: "b", PlanType: "pro"}, primary: 10, secondary: 30, secondaryKnown: true, secondaryReset: &soon},
		}
	}
	for strategy, want := range map[string]string{"usage_weighted": "a", "fill_first": "a", "sequential_drain": "a", "reset_drain": "b"} {
		selected, err := proxy.chooseAccount(choices(), domain.RuntimeSettings{RoutingStrategy: strategy, PreferEarlierResetWindow: "secondary"})
		if err != nil || selected.account.ID != want {
			t.Fatalf("%s selected %s: %v", strategy, selected.account.ID, err)
		}
	}
	selected, err := proxy.chooseAccount(choices(), domain.RuntimeSettings{RoutingStrategy: "usage_weighted", PreferEarlierResetAccounts: true, PreferEarlierResetWindow: "secondary"})
	if err != nil || selected.account.ID != "b" {
		t.Fatal("earlier reset preference ignored")
	}
	if weightedIndex([]float64{1, 3}, 0.1) != 0 || weightedIndex([]float64{1, 3}, 0.5) != 1 {
		t.Fatal("capacity weighting incorrect")
	}
	for _, strategy := range []string{"capacity_weighted", "relative_availability", "round_robin", "single_account"} {
		if _, err := proxy.chooseAccount(choices(), domain.RuntimeSettings{RoutingStrategy: strategy, RelativeAvailabilityPower: 2, RelativeAvailabilityTopK: 5}); err != nil {
			t.Fatal(err)
		}
	}
}
