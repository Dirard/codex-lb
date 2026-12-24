package domain

import (
	"testing"
	"time"
)

func TestModelIdentityComparesAccounts(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	fullAt := func(d time.Duration) *time.Time { at := ago(d); return &at }
	check := func(account, model string, topP float64, sent time.Duration, full *time.Time) ModelCheck {
		return ModelCheck{ModelObservation: ModelObservation{AccountID: account, Generation: 2, Model: model, TopP: topP, SentAt: ago(sent)}, ChangedAt: ago(sent), FullAt: full}
	}
	checks := ModelChecks{
		check("real", "gpt-6.3-astra", 1, time.Hour, fullAt(time.Hour)),
		check("weak", "gpt-6.3-astra", 0.98, time.Hour, nil),
		check("weak", "gpt-6.2-sol", 0.98, time.Hour, fullAt(29*24*time.Hour)),
		check("weak", "gpt-6-luna", 0.98, time.Hour, nil),
		check("real", "gpt-6-luna", 0.98, time.Hour, nil),
		check("weak", "gpt-6.1-sol", 0.98, time.Hour, fullAt(31*24*time.Hour)),
		check("old", "gpt-6.3-astra", 0.98, 25*time.Hour, nil),
	}
	for name, test := range map[string]struct {
		account    string
		generation int64
		model      string
		want       ModelIdentity
	}{
		"full value":                      {"real", 2, "gpt-6.3-astra", ModelGenuine},
		"reduced beside a full one":       {"weak", 2, "gpt-6.3-astra", ModelSubstituted},
		"reduced after an own full one":   {"weak", 2, "gpt-6.2-sol", ModelSubstituted},
		"never full on any account":       {"weak", 2, "gpt-6-luna", ModelUnknown},
		"full only before the last month": {"weak", 2, "gpt-6.1-sol", ModelUnknown},
		"older than a day":                {"old", 2, "gpt-6.3-astra", ModelUnknown},
		"former generation":               {"weak", 3, "gpt-6.3-astra", ModelUnknown},
		"never asked":                     {"new", 1, "gpt-6.3-astra", ModelUnknown},
	} {
		if got := checks.Identity(test.account, test.generation, test.model, now); got != test.want {
			t.Errorf("%s: %v, want %v", name, got, test.want)
		}
	}
	found := checks.Substituted("weak", 2, now)
	if len(found) != 2 || found[0].Model != "gpt-6.2-sol" || found[1].Model != "gpt-6.3-astra" {
		t.Errorf("substituted models: %+v", found)
	}
	if found := checks.Substituted("real", 2, now); len(found) != 0 {
		t.Errorf("genuine account reported: %+v", found)
	}
	if !SteersSubstitutedModel("gpt-6.3-astra") || SteersSubstitutedModel("gpt-6.2-sol") || SteersSubstitutedModel("gpt-6.3-astra-mini") {
		t.Error("only Astra models are steered")
	}
}
