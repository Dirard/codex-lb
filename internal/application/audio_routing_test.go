package application

import (
	"testing"
	"time"

	"codex-lb/internal/domain"
)

func TestAudioRefusalsAreScopedAndNeverEmptyTheChoice(t *testing.T) {
	now := time.Date(2026, 12, 21, 8, 0, 0, 0, time.UTC)
	first, second := domain.Account{ID: "a"}, domain.Account{ID: "b"}
	var refusals audioRefusals
	choices := []accountCandidate{{account: first}, {account: second}}
	ids := func(model string, at time.Time) string {
		out := ""
		for _, choice := range refusals.accepting(choices, model, at) {
			out += choice.account.ID
		}
		return out
	}
	refusals.remember(first, "gpt-6.3-astra", now)
	if got := ids("gpt-6.3-astra", now); got != "b" {
		t.Fatalf("the refusing account stayed: %q", got)
	}
	if got := ids("gpt-6.2-sol", now); got != "ab" {
		t.Fatalf("another model was affected: %q", got)
	}
	if got := ids("gpt-6.3-astra", now.Add(audioRefusalTTL)); got != "ab" {
		t.Fatalf("an expired refusal still counts: %q", got)
	}
	renewed := first
	renewed.Generation++
	if got := refusals.accepting([]accountCandidate{{account: renewed}, {account: second}}, "gpt-6.3-astra", now); len(got) != 2 {
		t.Fatalf("a re-authorized account inherited the refusal: %+v", got)
	}
	refusals.remember(second, "gpt-6.3-astra", now)
	if got := ids("gpt-6.3-astra", now); got != "ab" {
		t.Fatalf("no account left to ask: %q", got)
	}
	refusals.forget(first, "gpt-6.3-astra")
	if got := ids("gpt-6.3-astra", now); got != "a" {
		t.Fatalf("an accepting account was not preferred: %q", got)
	}
}
