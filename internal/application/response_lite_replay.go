package application

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
)

// replayLiteBundle admits a bundle of self-contained tool declarations.
func replayLiteBundle(object map[string]json.RawMessage) bool {
	var tools []any
	return compactString(object["role"]) == "developer" && json.Unmarshal(object["tools"], &tools) == nil && tools != nil && !boundTools(tools)
}

// boundTools reports tools that work with state of their account: connectors
// and tools that name a store, a container or a file. Everything else in a
// declaration is data, also names and schemas that this version does not know.
func boundTools(tools any) bool {
	list, _ := tools.([]any)
	return slices.ContainsFunc(list, func(entry any) bool {
		tool, ok := entry.(map[string]any)
		if !ok {
			return true
		}
		if container, named := tool["container"].(string); tool["type"] == "mcp" || named && container != "" || boundTools(tool["tools"]) {
			return true
		}
		settings := maps.Clone(tool)
		for _, data := range []string{"tools", "name", "description", "parameters", "format"} {
			delete(settings, data)
		}
		return accountBoundValue(settings)
	})
}

// replayCodexItem recognizes the Codex items that carry their whole content and
// belong to no tool call pair. ChatGPT accounts read each other's compaction
// items and encrypted agent messages (checked on 2026-12-21). References to
// files and containers inside them are found by accountBoundItems.
func replayCodexItem(kind string, item map[string]json.RawMessage) bool {
	filled := func(name string) bool { return strings.TrimSpace(compactString(item[name])) != "" }
	switch kind {
	case "agent_message":
		var parts []json.RawMessage
		return filled("author") && filled("recipient") && json.Unmarshal(item["content"], &parts) == nil && len(parts) != 0
	case "compaction", "compaction_summary", "context_compaction":
		return filled("encrypted_content")
	case "configuration_update", "web_search_call", "tool_search_call", "image_generation_call":
		return true
	case "tool_search_output":
		var tools []any
		return json.Unmarshal(item["tools"], &tools) == nil && !boundTools(tools)
	case "function_call_output":
		return !filled("call_id") && filled("name") // Codex reports untrusted context like this; it answers no call.
	}
	return false
}

// encryptedContext reports an item whose meaning is only in its encrypted part.
func encryptedContext(kind string, raw json.RawMessage) bool {
	switch kind {
	case "compaction", "compaction_summary", "context_compaction":
		return true
	case "agent_message":
		return strings.Contains(string(raw), `"encrypted_content"`)
	}
	return false
}

func replayFields(object map[string]json.RawMessage, allowed ...string) bool {
	for key := range object {
		if !slices.Contains(allowed, key) {
			return false
		}
	}
	return true
}

func replayPatchCall(object map[string]json.RawMessage) bool {
	if !replayFields(object, "type", "call_id", "id", "input", "operation", "patch", "status", "caller", "internal_chat_message_metadata_passthrough") || !replayDirectCaller(object) {
		return false
	}
	forms := 0
	for _, field := range []string{"input", "operation", "patch"} {
		if _, exists := object[field]; exists {
			forms++
		}
	}
	if forms != 1 {
		return false
	}
	var operation map[string]json.RawMessage
	if raw := object["operation"]; len(raw) != 0 && string(raw) != "null" {
		if json.Unmarshal(raw, &operation) != nil || !replayFields(operation, "type", "path", "diff") {
			return false
		}
		return slices.Contains([]string{"create_file", "delete_file", "update_file"}, compactString(operation["type"])) &&
			strings.TrimSpace(compactString(operation["path"])) != ""
	}
	return strings.TrimSpace(compactString(object["patch"])) != "" || strings.TrimSpace(compactString(object["input"])) != ""
}

func replayDirectCaller(object map[string]json.RawMessage) bool {
	var caller map[string]string
	if raw := object["caller"]; len(raw) != 0 && json.Unmarshal(raw, &caller) != nil {
		return false
	}
	return caller == nil || len(caller) == 1 && caller["type"] == "direct"
}
