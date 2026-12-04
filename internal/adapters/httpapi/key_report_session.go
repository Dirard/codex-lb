package httpapi

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"codex-lb/internal/application"
	"codex-lb/internal/domain"
)

const keyReportCookie = "codex_lb_key_report_session"
const keyReportCookiePath = "/api/key-reports"

type keyReportSessionState struct {
	Authenticated bool `json:"authenticated"`
	// Role is owner or group_admin, and Group names a group administrator's
	// group (specs/group-admin-keys.md R3).
	Role  string                     `json:"role,omitempty"`
	Group *domain.GroupAdminGroupRef `json:"group,omitempty"`
}

// registerKeyReportSession keeps browser grants outside admin and bearer APIs.
func (s *Server) registerKeyReportSession(mux *http.ServeMux) {
	auth := application.NewKeyReportAuth(s.store, s.cipher)
	reports := application.NewReportsService(s.store, nil)
	groupAdmin := s.groupAdminService()
	// state is the session state of an authenticated key with its role.
	state := func(r *http.Request, key domain.APIKey) (keyReportSessionState, error) {
		role, group, err := groupAdmin.Role(r.Context(), key)
		return keyReportSessionState{Authenticated: true, Role: role, Group: group}, err
	}
	for _, suffix := range []string{"", "/{$}"} {
		mux.HandleFunc("POST /api/key-reports/session"+suffix, limitBody(authBodyLimit, func(w http.ResponseWriter, r *http.Request) {
			key, err := authenticateBearerKey(r, s.store)
			if err != nil || domain.IsInternalKey(key.ID) {
				if err == nil {
					err = invalidKey()
				}
				writeProxyError(w, err)
				return
			}
			ttl, err := s.sessionTTL(r)
			if err != nil {
				s.fail(w, err)
				return
			}
			token, expires, err := auth.Issue(key, ttl)
			if err != nil {
				s.fail(w, err)
				return
			}
			s.sessionCookie(w, r, keyReportCookie, keyReportCookiePath, token, max(1, int(time.Until(expires).Seconds())))
			current, err := state(r, key)
			if err != nil {
				s.fail(w, err)
				return
			}
			writeJSON(w, http.StatusOK, current)
		}))
		mux.HandleFunc("GET /api/key-reports/session"+suffix, limitBody(authBodyLimit, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Add("Vary", "Cookie")
			key, err := auth.Authenticate(r.Context(), keyReportToken(r))
			if errors.Is(err, application.ErrAuthentication) {
				writeJSON(w, http.StatusOK, keyReportSessionState{})
				return
			}
			if err != nil {
				s.fail(w, err)
				return
			}
			current, err := state(r, key)
			if err != nil {
				s.fail(w, err)
				return
			}
			writeJSON(w, http.StatusOK, current)
		}))
		mux.HandleFunc("DELETE /api/key-reports/session"+suffix, limitBody(authBodyLimit, func(w http.ResponseWriter, r *http.Request) {
			s.sessionCookie(w, r, keyReportCookie, keyReportCookiePath, "", -1)
			writeJSON(w, http.StatusOK, keyReportSessionState{})
		}))
		mux.HandleFunc("GET /api/key-reports/reports"+suffix, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Add("Vary", "Cookie")
			key, err := auth.Authenticate(r.Context(), keyReportToken(r))
			if err != nil {
				s.fail(w, err)
				return
			}
			serveKeyReports(w, r, reports, key)
		})
		s.registerKeyPageOwnerRoutes(mux, auth, suffix)
	}
	s.registerGroupAdminRoutes(mux, auth, groupAdmin)
}

func keyReportToken(r *http.Request) string {
	cookies := r.CookiesNamed(keyReportCookie)
	if len(cookies) != 1 {
		return ""
	}
	return cookies[0].Value
}

func keyReportFirewallPath(r *http.Request) bool {
	path := strings.TrimSuffix(r.URL.Path, "/")
	switch path {
	case "/api/key-reports/reports", "/api/key-reports/page", "/api/key-reports/requests":
		return true
	}
	if path == "/api/key-reports/group" || strings.HasPrefix(path, "/api/key-reports/group/") {
		return true
	}
	return path == "/api/key-reports/session" && r.Method == http.MethodPost
}
