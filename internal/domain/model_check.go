package domain

import (
	"slices"
	"strings"
	"time"
)

const (
	// ModelCheckFreshness bounds how long an answer speaks for its account:
	// ChatGPT starts and stops substituting models within hours.
	ModelCheckFreshness = 24 * time.Hour
	// modelReferenceAge bounds how long a full value proves that a model has one.
	modelReferenceAge = 30 * 24 * time.Hour
)

// ModelObservation is what one successful answer tells about the model an
// account gets (specs/substituted-model-routing.md R1). SentAt is when its
// request was sent, so that a long answer does not outdate a later one.
type ModelObservation struct {
	AccountID  string
	Generation int64
	Model      string
	TopP       float64
	SentAt     time.Time
}

// ModelCheck is the latest observation of a model on an account.
type ModelCheck struct {
	ModelObservation
	// ChangedAt is since when the value has been full or reduced.
	ChangedAt time.Time
	// FullAt is the last time the value was full, whatever the generation.
	FullAt *time.Time
}

// ModelIdentity says which model an account gets for a model name.
type ModelIdentity int

const (
	ModelUnknown ModelIdentity = iota
	ModelGenuine
	ModelSubstituted
)

// ModelChecks are the latest observations of any accounts and models. The
// accounts are compared with each other: some models never answer with a full
// value, and only another account's full value shows that one is missing.
type ModelChecks []ModelCheck

// fullTopP is the value of a model that ChatGPT serves as requested.
func fullTopP(value float64) bool { return value >= 1 }

// Identity is the verdict for one model on one account incarnation (R3).
func (checks ModelChecks) Identity(accountID string, generation int64, model string, now time.Time) ModelIdentity {
	for _, check := range checks {
		if check.AccountID == accountID && check.Model == model {
			return checks.identity(check, generation, now)
		}
	}
	return ModelUnknown
}

// Substituted lists the checks of models that the account gets a substitute
// for, in model order.
func (checks ModelChecks) Substituted(accountID string, generation int64, now time.Time) []ModelCheck {
	var found []ModelCheck
	for _, check := range checks {
		if check.AccountID == accountID && checks.identity(check, generation, now) == ModelSubstituted {
			found = append(found, check)
		}
	}
	slices.SortFunc(found, func(a, b ModelCheck) int { return strings.Compare(a.Model, b.Model) })
	return found
}

// Comparable lists the checks of models on the account whose next answer gives
// a verdict, whatever the recorded value is and however old, in model order.
func (checks ModelChecks) Comparable(accountID string, generation int64, now time.Time) []ModelCheck {
	var found []ModelCheck
	for _, check := range checks {
		if check.AccountID == accountID && check.Generation == generation && checks.answeredInFull(check.Model, now) {
			found = append(found, check)
		}
	}
	slices.SortFunc(found, func(a, b ModelCheck) int { return strings.Compare(a.Model, b.Model) })
	return found
}

// answeredInFull reports whether some account answered the model with a full
// value recently enough to judge the answers of the others.
func (checks ModelChecks) answeredInFull(model string, now time.Time) bool {
	return slices.ContainsFunc(checks, func(check ModelCheck) bool {
		return check.Model == model && check.FullAt != nil && now.Sub(*check.FullAt) <= modelReferenceAge
	})
}

// InGroup counts, for every model that one of the group's ChatGPT accounts gets
// a substitute for, how many of these accounts get which model, in model order
// (specs/group-admin-keys.md R18). The verdicts compare with the accounts
// outside the group too, but only the given ones are counted.
func (checks ModelChecks) InGroup(accounts []Account, now time.Time) []GroupSubstitutedModel {
	members := slices.DeleteFunc(slices.Clone(accounts), func(account Account) bool { return account.Kind == AccountExternal })
	found := []GroupSubstitutedModel{}
	for _, account := range members {
		for _, check := range checks.Substituted(account.ID, account.Generation, now) {
			if !slices.ContainsFunc(found, func(known GroupSubstitutedModel) bool { return known.Model == check.Model }) {
				found = append(found, GroupSubstitutedModel{Model: check.Model})
			}
		}
	}
	for i := range found {
		for _, account := range members {
			switch checks.Identity(account.ID, account.Generation, found[i].Model, now) {
			case ModelSubstituted:
				found[i].Substituted++
			case ModelGenuine:
				found[i].Genuine++
			default:
				found[i].Unknown++
			}
		}
	}
	slices.SortFunc(found, func(a, b GroupSubstitutedModel) int { return strings.Compare(a.Model, b.Model) })
	return found
}

func (checks ModelChecks) identity(check ModelCheck, generation int64, now time.Time) ModelIdentity {
	switch {
	case check.Generation != generation || now.Sub(check.SentAt) > ModelCheckFreshness:
		return ModelUnknown
	case fullTopP(check.TopP):
		return ModelGenuine
	case checks.answeredInFull(check.Model, now):
		return ModelSubstituted
	}
	return ModelUnknown
}

// SteersSubstitutedModel reports whether accounts that get a substitute for
// the model are avoided. The others are only reported.
func SteersSubstitutedModel(model string) bool { return strings.HasSuffix(model, "-astra") }
