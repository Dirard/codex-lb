package domain

import (
	"slices"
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
	for name, test := range map[string]struct {
		account    string
		generation int64
		want       []string
	}{
		"reduced":               {"weak", 2, []string{"gpt-6.2-sol", "gpt-6.3-astra"}},
		"full":                  {"real", 2, []string{"gpt-6.3-astra"}},
		"however old the value": {"old", 2, []string{"gpt-6.3-astra"}},
		"former generation":     {"weak", 3, nil},
	} {
		var got []string
		for _, check := range checks.Comparable(test.account, test.generation, now) {
			got = append(got, check.Model)
		}
		if !slices.Equal(got, test.want) {
			t.Errorf("%s: comparable models %v, want %v", name, got, test.want)
		}
	}
	if !SteersSubstitutedModel("gpt-6.3-astra") || SteersSubstitutedModel("gpt-6.2-sol") || SteersSubstitutedModel("gpt-6.3-astra-mini") {
		t.Error("only Astra models are steered")
	}
}

// A group's verdicts compare with every account but count only the group's
// ChatGPT accounts (specs/group-admin-keys.md R18).
func TestModelChecksInGroupCountsItsChatGPTAccounts(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	check := func(account, model string, topP float64, sent time.Duration) ModelCheck {
		at := now.Add(-sent)
		found := ModelCheck{ModelObservation: ModelObservation{AccountID: account, Generation: 1, Model: model, TopP: topP, SentAt: at}, ChangedAt: at}
		if topP >= 1 {
			found.FullAt = &at
		}
		return found
	}
	checks := ModelChecks{
		check("weak-1", "gpt-6.3-astra", 0.98, time.Hour),
		check("weak-2", "gpt-6.3-astra", 0.98, 2*time.Hour),
		check("weak-2", "gpt-6.2-sol", 0.98, time.Hour),
		check("real", "gpt-6.3-astra", 1, time.Hour),
		check("stale", "gpt-6.3-astra", 0.98, 25*time.Hour),
		check("renewed", "gpt-6.3-astra", 0.98, time.Hour),
		check("outside", "gpt-6.2-sol", 1, time.Hour),
		check("outside", "gpt-6-sol", 1, time.Hour),
	}
	chatgpt := func(id string) Account { return Account{ID: id, Generation: 1} }
	group := []Account{chatgpt("weak-1"), chatgpt("weak-2"), chatgpt("real"), chatgpt("stale"),
		{ID: "renewed", Generation: 2}, chatgpt("silent"), {ID: "source", Generation: 1, Kind: AccountExternal}}
	want := []GroupSubstitutedModel{
		{Model: "gpt-6.2-sol", Substituted: 1, Unknown: 5},
		{Model: "gpt-6.3-astra", Substituted: 2, Genuine: 1, Unknown: 3},
	}
	if got := checks.InGroup(group, now); !slices.Equal(got, want) {
		t.Errorf("group: %+v, want %+v", got, want)
	}
	for name, members := range map[string][]Account{"genuine only": {chatgpt("real"), chatgpt("outside")}, "no accounts": nil} {
		if got := checks.InGroup(members, now); got == nil || len(got) != 0 {
			t.Errorf("%s: %#v, want an empty list", name, got)
		}
	}
}
