package httpapi

import (
	"net/http"
	"net/url"
	"strconv"
	"time"

	"codex-lb/internal/application"
)

// registerImagesSummaryRoutes mounts the image activity report behind the
// dashboard administrator session.
func (s *Server) registerImagesSummaryRoutes(mux *http.ServeMux) {
	handler := serverTiming(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		params, ok := imagesSummaryParams(r)
		if !ok {
			writeError(w, http.StatusBadRequest, "invalid_report_filters", "Invalid image report parameters")
			return
		}
		summary, err := application.ImagesSummary(r.Context(), s.store, params, time.Now())
		if err != nil {
			s.failKeyUsageReport(w, err)
			return
		}
		writeJSON(w, http.StatusOK, summary)
	}))
	mux.Handle("GET /api/images/summary", handler)
	mux.Handle("GET /api/images/summary/{$}", handler)
}

func imagesSummaryParams(r *http.Request) (application.ImagesSummaryParams, bool) {
	p := application.ImagesSummaryParams{Days: 7}
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return p, false
	}
	for name, values := range query {
		if len(values) != 1 {
			return p, false
		}
		switch name {
		case "days", "offset":
			if values[0] == "" {
				continue
			}
			n, err := strconv.Atoi(values[0])
			if err != nil {
				return p, false
			}
			if name == "days" {
				p.Days = n
			} else {
				p.Offset = n
			}
		case "q":
			p.Query = values[0]
		case "groupId":
			p.GroupID = values[0]
		default:
			return p, false
		}
	}
	return p, true
}
