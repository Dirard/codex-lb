package httpapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"codex-lb/internal/domain"
)

type keyView struct {
	domain.APIKey
	UsageSummary usageSummary `json:"usageSummary"`
}

func (s *Server) listKeys(w http.ResponseWriter, r *http.Request) {
	keys, err := s.store.ListAPIKeys(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	views := make([]keyView, 0, len(keys))
	for _, key := range keys {
		totals, err := s.store.UsageTotals(r.Context(), key.ID, "")
		if err != nil {
			s.fail(w, err)
			return
		}
		views = append(views, keyView{key, summarizeUsage(totals)})
	}
	writeJSON(w, http.StatusOK, views)
}

func issueKey() (plain, hash, prefix string) {
	plain = newID("sk-clb-") + newID("")
	return plain, domain.APIKeyHash(plain), plain[:15]
}

// issueForkKey issues a fork secret, hashed in the fork domain.
func issueForkKey() (plain, hash, prefix string) {
	plain = newID(domain.ForkSecretPrefix) + newID("")
	return plain, domain.ForkKeyHash(plain), plain[:18]
}

func (s *Server) saveKey(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var key domain.APIKey
	var err error
	plain := ""
	if id != "" {
		// A fork is edited from its own settings, not those it inherits.
		key, err = s.store.GetStoredAPIKey(r.Context(), id)
		if err != nil {
			s.fail(w, err)
			return
		}
	} else {
		key = domain.APIKey{ID: newID("key_"), IsActive: true, CreatedAt: time.Now().UTC(), TrafficClass: "foreground", UsageSections: "upstream_limits,account_pool_usage"}
		plain, key.KeyHash, key.KeyPrefix = issueKey()
	}
	payload := struct {
		domain.APIKey
		WeeklyTokenLimit json.RawMessage `json:"weeklyTokenLimit"`
		ResetUsage       bool            `json:"resetUsage"`
		AssignedAccounts *[]string       `json:"assignedAccountIds"`
		AssignedSources  *[]string       `json:"assignedSourceIds"`
		RequestPool      json.RawMessage `json:"requestPool"`
		// Present-or-absent group role and own limits (R2).
		GroupAdmin     *bool               `json:"groupAdmin"`
		LimitOverrides *[]domain.LimitRule `json:"limitOverrides"`
	}{APIKey: key}
	// Decoding may write through pointers. Keep the original group intact
	// for the write transaction's check against a concurrent move.
	if key.GroupID != nil {
		group := *key.GroupID
		payload.GroupID = &group
	}
	if !decodeJSON(w, r, &payload) {
		return
	}
	if payload.RequestPool != nil {
		pool, err := decodeRequestPool(payload.RequestPool)
		if err != nil {
			writeError(w, http.StatusUnprocessableEntity, "invalid_request_pool", err.Error())
			return
		}
		payload.APIKey.RequestPool = pool
	}
	// Server-owned fields cannot be patched through the dashboard wire format.
	payload.EffectiveImagesOnly = key.EffectiveImagesOnly
	payload.ID, payload.KeyHash, payload.KeyPrefix = key.ID, key.KeyHash, key.KeyPrefix
	payload.CreatedAt, payload.LastUsedAt = key.CreatedAt, key.LastUsedAt
	payload.Fork = nil
	if key.Fork != nil {
		fork := *key.Fork
		fork.UpdatedBy = domain.KeyActorAdmin
		payload.Fork = &fork
	}
	if payload.WeeklyTokenLimit != nil {
		filtered := make([]domain.LimitRule, 0, len(payload.Limits)+1)
		for _, limit := range payload.Limits {
			if limit.Type != domain.LimitTotalTokens || limit.Window != domain.WindowWeekly || limit.ModelFilter != nil {
				filtered = append(filtered, limit)
			}
		}
		if string(payload.WeeklyTokenLimit) != "null" {
			var amount int64
			if json.Unmarshal(payload.WeeklyTokenLimit, &amount) != nil || amount <= 0 {
				writeError(w, http.StatusUnprocessableEntity, "invalid_limit", "Weekly token limit must be a positive integer")
				return
			}
			filtered = append(filtered, domain.LimitRule{Type: domain.LimitTotalTokens, Window: domain.WindowWeekly, MaxValue: amount})
		}
		payload.Limits = filtered
	}
	if payload.AssignedAccounts != nil {
		payload.AssignedAccountIDs = *payload.AssignedAccounts
		payload.AccountAssignmentScopeEnabled = len(payload.AssignedAccountIDs) != 0
	}
	if payload.AssignedSources != nil {
		payload.AssignedSourceIDs = *payload.AssignedSources
		payload.SourceAssignmentScopeEnabled = len(payload.AssignedSourceIDs) != 0
	}
	if payload.GroupID != nil {
		payload.AccountAssignmentScopeEnabled = true
	}
	// A group role and own limits belong to the key's group: a group change
	// clears them unless this request sets them again (R2).
	groupChanged := id != "" && !sameGroup(key.GroupID, payload.APIKey.GroupID)
	switch {
	case payload.GroupAdmin != nil:
		payload.APIKey.GroupAdmin = *payload.GroupAdmin
	case groupChanged:
		payload.APIKey.GroupAdmin = false
	}
	switch {
	case payload.LimitOverrides != nil:
		payload.APIKey.LimitOverrides = *payload.LimitOverrides
	case groupChanged:
		payload.APIKey.LimitOverrides = nil
	}
	if id == "" {
		err = s.store.SaveAPIKey(r.Context(), payload.APIKey, time.Now().UTC())
	} else {
		err = s.store.UpdateAPIKey(r.Context(), key, payload.APIKey, time.Now().UTC())
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	if key.Fork != nil {
		s.logger.Info("api key fork updated", "parent_key_id", key.Fork.ParentID, "fork_key_id", key.ID, "actor", domain.KeyActorAdmin)
	}
	if payload.ResetUsage {
		if err := s.store.ResetAPIKeyUsage(r.Context(), key.ID, time.Now().UTC()); err != nil {
			s.fail(w, err)
			return
		}
	}
	key, err = s.store.GetAPIKey(r.Context(), key.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	if plain == "" {
		writeJSON(w, http.StatusOK, key)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		domain.APIKey
		Key string `json:"key"`
	}{key, plain})
}

// decodeRequestPool reads a key's requestPool: null removes the pool, and an
// omitted maximum wait is the default.
func decodeRequestPool(raw json.RawMessage) (*domain.RequestPool, error) {
	if string(raw) == "null" {
		return nil, nil
	}
	var wire struct {
		RequestsPerMinute *int `json:"requestsPerMinute"`
		MaxWaitSeconds    *int `json:"maxWaitSeconds"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	invalid := fmt.Errorf("requestPool needs requestsPerMinute from 1 to %d and maxWaitSeconds from 0 to %d",
		domain.MaxRequestPoolRequestsPerMinute, domain.MaxRequestPoolWaitSeconds)
	if decoder.Decode(&wire) != nil || wire.RequestsPerMinute == nil {
		return nil, invalid
	}
	pool := domain.RequestPool{RequestsPerMinute: *wire.RequestsPerMinute, MaxWaitSeconds: domain.DefaultRequestPoolWaitSeconds}
	if wire.MaxWaitSeconds != nil {
		pool.MaxWaitSeconds = *wire.MaxWaitSeconds
	}
	if pool.Validate() != nil {
		return nil, invalid
	}
	return &pool, nil
}

func (s *Server) deleteKey(w http.ResponseWriter, r *http.Request) {
	if err := s.store.DeleteAPIKey(r.Context(), r.PathValue("id")); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) regenerateKey(w http.ResponseWriter, r *http.Request) {
	key, err := s.store.GetStoredAPIKey(r.Context(), r.PathValue("id"))
	if err != nil {
		s.fail(w, err)
		return
	}
	prior := key
	plain, hash, prefix := issueKey()
	if key.Fork != nil {
		plain, hash, prefix = issueForkKey()
		key.Fork.UpdatedBy = domain.KeyActorAdmin
	}
	key.KeyHash, key.KeyPrefix = hash, prefix
	if err := s.store.UpdateAPIKey(r.Context(), prior, key, time.Now().UTC()); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		domain.APIKey
		Key string `json:"key"`
	}{key, plain})
}

// sameGroup reports whether two optional group ids name the same group.
func sameGroup(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}
