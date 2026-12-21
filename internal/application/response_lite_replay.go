package application

import (
	"encoding/json"
	"slices"
	"strings"
)

// replayLiteBundle admits only self-contained tool declarations. Function JSON
// schemas are data, not account references; hosted storage/MCP tools stay pinned.
func replayLiteBundle(object map[string]json.RawMessage) bool {
	return compactString(object["role"]) == "developer" && replayFields(object, "type", "role", "tools", "id") && replayTools(object["tools"], true)
}

// replayTools checks a list of tool declarations. Only the outer list may hold
// namespaces and hosted web search.
func replayTools(raw json.RawMessage, outer bool) bool {
	var tools []map[string]json.RawMessage
	if json.Unmarshal(raw, &tools) != nil || tools == nil {
		return false
	}
	for _, tool := range tools {
		kind := compactString(tool["type"])
		if !outer && kind != "function" && kind != "custom" {
			return false
		}
		switch kind {
		case "namespace":
			if !replayFields(tool, "type", "name", "description", "tools") || !replayNamedTool(tool) || !replayTools(tool["tools"], false) {
				return false
			}
		case "function":
			if !replayFields(tool, "type", "name", "description", "parameters", "strict", "defer_loading") || !replayNamedTool(tool) {
				return false
			}
			var schema map[string]json.RawMessage
			var strict, deferred *bool
			if raw := tool["parameters"]; len(raw) != 0 && json.Unmarshal(raw, &schema) != nil {
				return false
			}
			if raw := tool["strict"]; len(raw) != 0 && json.Unmarshal(raw, &strict) != nil {
				return false
			}
			if raw := tool["defer_loading"]; len(raw) != 0 && json.Unmarshal(raw, &deferred) != nil {
				return false
			}
		case "custom":
			if !replayFields(tool, "type", "name", "description", "format") || !replayNamedTool(tool) {
				return false
			}
			var format map[string]json.RawMessage
			if raw := tool["format"]; len(raw) != 0 && json.Unmarshal(raw, &format) != nil {
				return false
			}
			if format != nil {
				switch compactString(format["type"]) {
				case "text":
					if !replayFields(format, "type") {
						return false
					}
				case "grammar":
					var definition string
					if !replayFields(format, "type", "syntax", "definition") ||
						!slices.Contains([]string{"lark", "regex"}, compactString(format["syntax"])) ||
						json.Unmarshal(format["definition"], &definition) != nil || string(format["definition"]) == "null" {
						return false
					}
				default:
					return false
				}
			}
		case "web_search", "web_search_preview":
			if !replayWebSearch(tool, kind) {
				return false
			}
		default:
			return false
		}
	}
	return true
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
	case "configuration_update", "web_search_call", "tool_search_call":
		return true
	case "tool_search_output":
		return replayTools(item["tools"], true)
	case "image_generation_call":
		return filled("result") // Without it only the account knows the image.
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

func replayNamedTool(tool map[string]json.RawMessage) bool {
	if strings.TrimSpace(compactString(tool["name"])) == "" {
		return false
	}
	var description *string
	return len(tool["description"]) == 0 || json.Unmarshal(tool["description"], &description) == nil
}

func replayWebSearch(tool map[string]json.RawMessage, kind string) bool {
	if !replayFields(tool, "type", "filters", "search_context_size", "user_location", "external_web_access", "indexed_web_access", "search_content_types") {
		return false
	}
	if raw := tool["search_context_size"]; len(raw) != 0 && string(raw) != "null" &&
		!slices.Contains([]string{"low", "medium", "high"}, compactString(raw)) {
		return false
	}
	var filters map[string]json.RawMessage
	if raw := tool["filters"]; len(raw) != 0 && json.Unmarshal(raw, &filters) != nil {
		return false
	}
	if !replayFields(filters, "allowed_domains") {
		return false
	}
	var domains []string
	if raw := filters["allowed_domains"]; len(raw) != 0 && json.Unmarshal(raw, &domains) != nil {
		return false
	}
	for _, domain := range domains {
		if strings.TrimSpace(domain) == "" {
			return false
		}
	}
	var location map[string]json.RawMessage
	if raw := tool["user_location"]; len(raw) != 0 && json.Unmarshal(raw, &location) != nil {
		return false
	}
	if !replayFields(location, "type", "city", "country", "region", "timezone") {
		return false
	}
	for name, raw := range location {
		var value *string
		if json.Unmarshal(raw, &value) != nil || name == "type" && value != nil && *value != "approximate" {
			return false
		}
	}
	return location == nil || kind != "web_search_preview" || compactString(location["type"]) == "approximate"
}
