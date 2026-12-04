package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"codex-lb/internal/application"
	"codex-lb/internal/domain"
)

// groupAdminBodyLimit bounds a group administrator's key write body.
const groupAdminBodyLimit = 64 << 10

// groupAdminService is the group-administrator use case of this server.
func (s *Server) groupAdminService() *application.GroupAdminService {
	var models application.GroupModelCatalog
	if s.catalog != nil {
		models = s.catalog
	}
	issue := func() (id, plain, hash, prefix string) {
		plain, hash, prefix = issueKey()
		return newID("key_"), plain, hash, prefix
	}
	return application.NewGroupAdminService(s.store, application.NewKeyUsageReportService(s.store, nil), s.keyPageService(), models, issue, nil)
}

// registerGroupAdminRoutes mounts the group administrator's routes beside the
// report session (specs/group-admin-keys.md R4): the report cookie alone
// authenticates, the key is revalidated on every request and must currently
// administer its group, the firewall applies (keyReportFirewallPath), cross-
// origin protection covers the writes, and answers are no-store, vary by
// cookie and are compressed.
func (s *Server) registerGroupAdminRoutes(mux *http.ServeMux, auth *application.KeyReportAuth, service *application.GroupAdminService) {
	admin := func(serve func(w http.ResponseWriter, r *http.Request, key domain.APIKey)) http.Handler {
		return compressJSON(serverTiming(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Add("Vary", "Cookie")
			key, err := auth.Authenticate(r.Context(), keyReportToken(r))
			if err != nil {
				s.fail(w, err)
				return
			}
			if !key.IsGroupAdmin() {
				s.fail(w, domain.ErrGroupAdminRequired)
				return
			}
			serve(w, r, key)
		})))
	}
	for _, suffix := range []string{"", "/{$}"} {
		mux.Handle("GET /api/key-reports/group"+suffix, admin(func(w http.ResponseWriter, r *http.Request, key domain.APIKey) {
			params, ok := keyPageParams(w, r)
			if !ok {
				return
			}
			summary, err := service.Summary(r.Context(), key, params)
			switch {
			case errors.Is(err, domain.ErrInvalid):
				// The period is validated like the key page's (R5).
				s.failKeyPage(w, err, "invalid_report_date_range")
				return
			case err != nil:
				s.failKeyUsageReport(w, err)
				return
			}
			writeJSON(w, http.StatusOK, summary)
		}))
		mux.Handle("GET /api/key-reports/group/accounts"+suffix, admin(func(w http.ResponseWriter, r *http.Request, key domain.APIKey) {
			if _, ok := keyPageQuery(w, r, nil); !ok {
				return
			}
			accounts, err := service.Accounts(r.Context(), key)
			if err != nil {
				s.fail(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"accounts": accounts})
		}))
		mux.Handle("POST /api/key-reports/group/keys"+suffix, admin(func(w http.ResponseWriter, r *http.Request, key domain.APIKey) {
			payload, ok := decodeGroupKeyPayload(w, r)
			if !ok {
				return
			}
			if payload.IsActive != nil {
				writeError(w, http.StatusBadRequest, "invalid_request", "A new key is always enabled; isActive is not accepted")
				return
			}
			view, plain, err := service.CreateKey(r.Context(), key, payload.apply)
			if err != nil {
				s.failGroupAdmin(w, err)
				return
			}
			s.logGroupAdminWrite(key, view.ID, "create")
			writeJSON(w, http.StatusCreated, groupKeySecret{APIKey: view, Key: plain})
		}))
		mux.Handle("GET /api/key-reports/group/keys/{id}/page"+suffix, admin(func(w http.ResponseWriter, r *http.Request, key domain.APIKey) {
			params, ok := keyPageParams(w, r)
			if !ok {
				return
			}
			page, err := service.KeyPage(r.Context(), key, r.PathValue("id"), params)
			if err != nil {
				s.failKeyPage(w, err, "invalid_report_date_range")
				return
			}
			writeJSON(w, http.StatusOK, page)
		}))
		mux.Handle("GET /api/key-reports/group/keys/{id}/requests"+suffix, admin(func(w http.ResponseWriter, r *http.Request, key domain.APIKey) {
			params, ok := keyRequestParams(w, r)
			if !ok {
				return
			}
			page, err := service.Requests(r.Context(), key, r.PathValue("id"), params)
			if err != nil {
				s.failKeyPage(w, err, "invalid_report_filters")
				return
			}
			writeJSON(w, http.StatusOK, page)
		}))
	}
	mux.Handle("PATCH /api/key-reports/group/keys/{id}", admin(func(w http.ResponseWriter, r *http.Request, key domain.APIKey) {
		payload, ok := decodeGroupKeyPayload(w, r)
		if !ok {
			return
		}
		view, err := service.UpdateKey(r.Context(), key, r.PathValue("id"), payload.apply)
		if err != nil {
			s.failGroupAdmin(w, err)
			return
		}
		s.logGroupAdminWrite(key, view.ID, "update")
		writeJSON(w, http.StatusOK, view)
	}))
	mux.Handle("POST /api/key-reports/group/keys/{id}/regenerate", admin(func(w http.ResponseWriter, r *http.Request, key domain.APIKey) {
		view, plain, err := service.RegenerateKey(r.Context(), key, r.PathValue("id"))
		if err != nil {
			s.failGroupAdmin(w, err)
			return
		}
		s.logGroupAdminWrite(key, view.ID, "regenerate")
		writeJSON(w, http.StatusOK, groupKeySecret{APIKey: view, Key: plain})
	}))
	mux.Handle("DELETE /api/key-reports/group/keys/{id}", admin(func(w http.ResponseWriter, r *http.Request, key domain.APIKey) {
		id := r.PathValue("id")
		if err := service.DeleteKey(r.Context(), key, id); err != nil {
			s.failGroupAdmin(w, err)
			return
		}
		s.logGroupAdminWrite(key, id, "delete")
		w.WriteHeader(http.StatusNoContent)
	}))
}

// groupKeySecret is a created or regenerated key with its secret, shown once.
type groupKeySecret struct {
	APIKey domain.GroupAdminKey `json:"apiKey"`
	Key    string               `json:"key"`
}

// logGroupAdminWrite records a group administrator's write without secrets
// (R12).
func (s *Server) logGroupAdminWrite(actor domain.APIKey, keyID, action string) {
	s.logger.Info("group admin changed key", "actor_key_id", actor.ID, "key_id", keyID, "action", action)
}

// failGroupAdmin answers a write: a malformed field is 400 invalid_request,
// everything else maps like any operation (403 key_protected, 404
// key_not_found, 400 limit_above_group, 422 invalid data).
func (s *Server) failGroupAdmin(w http.ResponseWriter, err error) {
	var invalid groupKeyFieldError
	if errors.As(err, &invalid) {
		writeError(w, http.StatusBadRequest, "invalid_request", "Invalid "+string(invalid))
		return
	}
	s.fail(w, err)
}

// groupKeyFieldError names a write body field that does not parse.
type groupKeyFieldError string

func (e groupKeyFieldError) Error() string { return "invalid " + string(e) }

// groupKeyPayload holds the only fields a group administrator writes (R9):
// an absent field is kept and null clears a nullable one.
type groupKeyPayload struct {
	Name                    *string         `json:"name"`
	IsActive                *bool           `json:"isActive"`
	ExpiresAt               json.RawMessage `json:"expiresAt"`
	AllowedModels           json.RawMessage `json:"allowedModels"`
	AllowedReasoningEfforts json.RawMessage `json:"allowedReasoningEfforts"`
	LimitOverrides          json.RawMessage `json:"limitOverrides"`
	RequestPool             json.RawMessage `json:"requestPool"`
}

// decodeGroupKeyPayload reads one strict JSON object of at most
// groupAdminBodyLimit bytes; anything else is 400 invalid_request.
func decodeGroupKeyPayload(w http.ResponseWriter, r *http.Request) (groupKeyPayload, bool) {
	var payload groupKeyPayload
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, groupAdminBodyLimit))
	if err == nil {
		err = strictUnmarshal(body, &payload)
	}
	if err == nil && strings.TrimSpace(string(body)) != "" && strings.TrimSpace(string(body))[0] != '{' {
		err = errors.New("not an object")
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "The body must be a JSON object with name, isActive, expiresAt, allowedModels, allowedReasoningEfforts, limitOverrides or requestPool")
		return groupKeyPayload{}, false
	}
	return payload, true
}

// apply sets the present fields on key: the step "apply the whitelisted
// fields" of use case 3; the store then checks names, rules, the pool and
// the group's ceiling.
func (p groupKeyPayload) apply(key *domain.APIKey) error {
	if p.Name != nil {
		key.Name = *p.Name
	}
	if p.IsActive != nil {
		key.IsActive = *p.IsActive
	}
	if p.ExpiresAt != nil {
		var expires *time.Time
		if strictUnmarshal(p.ExpiresAt, &expires) != nil {
			return groupKeyFieldError("expiresAt")
		}
		key.ExpiresAt = expires
	}
	if p.AllowedModels != nil {
		var models []string
		if strictUnmarshal(p.AllowedModels, &models) != nil {
			return groupKeyFieldError("allowedModels")
		}
		if len(models) == 0 {
			models = nil // no list allows every model
		}
		key.AllowedModels = models
	}
	if p.AllowedReasoningEfforts != nil {
		var efforts []string
		if strictUnmarshal(p.AllowedReasoningEfforts, &efforts) != nil || efforts != nil && len(efforts) == 0 {
			return groupKeyFieldError("allowedReasoningEfforts")
		}
		key.AllowedReasoningEfforts = efforts
	}
	if p.LimitOverrides != nil {
		var rules []domain.LimitRule
		if strictUnmarshal(p.LimitOverrides, &rules) != nil {
			return groupKeyFieldError("limitOverrides")
		}
		for i := range rules {
			rules[i].ID, rules[i].CurrentValue, rules[i].ResetAt = 0, 0, time.Time{}
		}
		key.LimitOverrides = rules
	}
	if p.RequestPool != nil {
		pool, err := decodeRequestPool(p.RequestPool)
		if err != nil {
			return groupKeyFieldError("requestPool")
		}
		key.RequestPool = pool
	}
	return nil
}
