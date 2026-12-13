package httpapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"

	"codex-lb/internal/application"
	"codex-lb/internal/domain"
)

func (h *CodexOperationsHandler) registerPublicWarmupRoutes(mux *http.ServeMux) {
	for _, path := range []string{"/v1/warmup", "/v1/warmup/{$}", "/v1/warmup/{mode}", "/v1/warmup/{mode}/{$}"} {
		mux.HandleFunc("POST "+path, h.publicWarmup)
	}
}

// publicWarmup authenticates a real bearer key before accepting either the
// body-mode or URL-mode form of the pinned public warmup operation.
func (h *CodexOperationsHandler) publicWarmup(w http.ResponseWriter, r *http.Request) {
	key, err := h.publicWarmupKey(r)
	if err != nil {
		writeProxyError(w, err)
		return
	}
	if len(r.Header.Values(domain.RequiredCapabilityHeader)) != 0 {
		writeProxyError(w, &application.ProxyError{Code: "required_capability_transport_unsupported", Status: 400, Message: "Required capability routing is only supported over the Responses WebSocket transport"})
		return
	}
	if !admitRequestPool(w, r, h.pools, key) {
		return
	}
	lease := h.bodies.lease(key.ID)
	defer lease.release()
	mode := r.PathValue("mode")
	if mode == "" {
		body, err := readOperationJSON(w, r, lease, 1024)
		if err != nil {
			writeProxyError(w, err)
			return
		}
		var object map[string]json.RawMessage
		if json.Unmarshal(body, &object) != nil || object == nil || len(object) > 1 {
			writeProxyError(w, &application.ProxyError{Code: "invalid_request", Status: 400, Message: "Invalid warmup request"})
			return
		}
		mode = "normal"
		if raw, ok := object["mode"]; ok {
			var requested string
			if json.Unmarshal(raw, &requested) != nil || strings.TrimSpace(requested) == "" {
				writeProxyError(w, &application.ProxyError{Code: "invalid_request", Status: 400, Message: "Invalid warmup mode"})
				return
			}
			mode = requested
		} else if len(object) != 0 {
			writeProxyError(w, &application.ProxyError{Code: "invalid_request", Status: 400, Message: "Invalid warmup request"})
			return
		}
	} else {
		body, err := readOperationBody(w, r, lease, 1024)
		if err != nil {
			writeProxyError(w, err)
			return
		}
		if len(bytes.TrimSpace(body)) != 0 {
			writeProxyError(w, &application.ProxyError{Code: "invalid_request", Status: 400, Message: "URL-mode warmup does not accept a body"})
			return
		}
	}
	options := h.operationOptions(r, key.ID)
	options.SessionID, options.TurnState, options.ConversationID = "", "", ""
	summary, err := h.ops.PublicWarmup(r.Context(), options, mode)
	if err != nil {
		writeProxyError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, summary)
}

func (h *CodexOperationsHandler) publicWarmupKey(r *http.Request) (domain.APIKey, error) {
	key, err := authenticateBearerKey(r, h.store)
	if err == nil && domain.IsInternalKey(key.ID) {
		return domain.APIKey{}, invalidKey()
	}
	return application.RequireGeneralKey(key, err)
}
