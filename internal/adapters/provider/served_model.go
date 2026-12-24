package provider

import (
	"encoding/json"

	"codex-lb/internal/application"
)

// servedTopP is the top_p that ChatGPT reports for an answer. It tells the
// requested model from a substitute (specs/substituted-model-routing.md R1).
type servedTopP struct{ value *float64 }

// watch reads the value from the first startup event that has it.
func (s *servedTopP) watch(emit func(application.ResponseEvent) error) func(application.ResponseEvent) error {
	return func(event application.ResponseEvent) error {
		if s.value == nil && (event.Type == "response.created" || event.Type == "response.in_progress") {
			var started struct {
				Response struct {
					TopP *float64 `json:"top_p"`
				} `json:"response"`
			}
			if json.Unmarshal(event.Data, &started) == nil {
				s.value = started.Response.TopP
			}
		}
		return emit(event)
	}
}

// of returns the watched value, else the one in the terminal response.
func (s *servedTopP) of(response json.RawMessage) *float64 {
	if s.value == nil {
		var finished struct {
			TopP *float64 `json:"top_p"`
		}
		if json.Unmarshal(response, &finished) == nil {
			s.value = finished.TopP
		}
	}
	return s.value
}
