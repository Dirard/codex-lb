package domain

import (
	"errors"
	"strings"
	"time"
)

// Group administrator errors (specs/group-admin-keys.md R1, R4, R10, R13).
var (
	// ErrInvalidGroupAdmin refuses the group-admin flag on a key that cannot
	// administer a group: an ungrouped key or a fork.
	ErrInvalidGroupAdmin = errors.New("only a grouped key that is not a fork can be a group administrator")
	// ErrLimitAboveGroup refuses an own limit above the group's matching limit.
	ErrLimitAboveGroup = errors.New("a key's own limit cannot exceed the group's limit")
	// ErrOwnLimitsUngrouped refuses own limits on a key without a group: its
	// limits are its own already.
	ErrOwnLimitsUngrouped = errors.New("own limits require a group")
	// ErrGroupAdminRequired refuses group routes to a key that is not
	// currently its group's administrator.
	ErrGroupAdminRequired = errors.New("the key is not a group administrator")
	// ErrKeyProtected refuses a group administrator's write to a fork or a
	// group-administrator key of its group.
	ErrKeyProtected = errors.New("the key cannot be changed by a group administrator")
	// ErrKeyNotInGroup answers any id outside the group administrator's group.
	ErrKeyNotInGroup = errors.New("the key is not in the group")
)

// ruleIdentity is what makes two limit rules "the same limit": type, window
// and model filter.
func ruleIdentity(rule LimitRule) string {
	model := ""
	if rule.ModelFilter != nil {
		model = *rule.ModelFilter
	}
	return string(rule.Type) + "\x00" + string(rule.Window) + "\x00" + model
}

// CheckOwnLimits validates a grouped key's own rules against its group's
// (R13): each must be a valid, distinct rule, and one matching a group rule
// must not exceed it. A rule without a matching group rule only tightens.
func CheckOwnLimits(group, own []LimitRule) error {
	if err := ValidateLimitRules(own); err != nil {
		return err
	}
	ceiling := make(map[string]int64, len(group))
	for _, rule := range group {
		ceiling[ruleIdentity(rule)] = rule.MaxValue
	}
	for _, rule := range own {
		if max, ok := ceiling[ruleIdentity(rule)]; ok && rule.MaxValue > max {
			return ErrLimitAboveGroup
		}
	}
	return nil
}

// CheckOwnLimitsChange validates a save of a key that stays in its group
// (R13, R14): like CheckOwnLimits, except that an own rule above the group's
// matching rule is kept when the stored rule with the same type, window and
// model filter is at least as high. After the administrator lowers a group
// rule below a stored own rule, the key can still be saved (disabled,
// renamed, rotated) without rewriting that rule; the group's maximum applies
// through EffectiveKeyRules. A new or raised rule must stay within the group.
func CheckOwnLimitsChange(group, stored, own []LimitRule) error {
	if err := ValidateLimitRules(own); err != nil {
		return err
	}
	ceiling := make(map[string]int64, len(group))
	for _, rule := range group {
		ceiling[ruleIdentity(rule)] = rule.MaxValue
	}
	kept := make(map[string]int64, len(stored))
	for _, rule := range stored {
		kept[ruleIdentity(rule)] = rule.MaxValue
	}
	for _, rule := range own {
		id := ruleIdentity(rule)
		max, capped := ceiling[id]
		if !capped || rule.MaxValue <= max {
			continue
		}
		if prior, ok := kept[id]; !ok || rule.MaxValue > prior {
			return ErrLimitAboveGroup
		}
	}
	return nil
}

// EffectiveKeyRules is the step "merge with the group's rules" of use case 4
// (R14): every group rule lowered to the key's matching own rule, then the own
// rules without a matching group rule. A group rule below the own rule wins,
// so a later, lower group limit caps the key without rewriting its own rule.
func EffectiveKeyRules(group, own []LimitRule) []LimitRule {
	owned := make(map[string]int64, len(own))
	for _, rule := range own {
		owned[ruleIdentity(rule)] = rule.MaxValue
	}
	rules := make([]LimitRule, 0, len(group)+len(own))
	matched := make(map[string]bool, len(group))
	for _, rule := range group {
		id := ruleIdentity(rule)
		if max, ok := owned[id]; ok && max < rule.MaxValue {
			rule.MaxValue = max
		}
		matched[id] = true
		rules = append(rules, rule)
	}
	for _, rule := range own {
		if !matched[ruleIdentity(rule)] {
			rules = append(rules, rule)
		}
	}
	return rules
}

// Account labels shown to a group administrator (R8).
const (
	GroupAdminChatGPTLabel = "ChatGPT account"
	GroupAdminSourceLabel  = "Model source"
	GroupAdminOtherLabel   = "Other account"
)

// MaskedAccountLabel is the label a group administrator sees for an account
// of its group: the alias, else the e-mail masked to its first two local
// characters and the domain, else a generic name. A model source is its name.
func MaskedAccountLabel(account Account) string {
	if alias := strings.TrimSpace(account.Alias); alias != "" {
		return alias
	}
	if account.Kind == AccountExternal {
		return GroupAdminSourceLabel
	}
	return MaskEmail(account.Email)
}

// MaskEmail keeps the first two characters of the local part and the domain:
// "alexander@example.com" becomes "al…@example.com". Anything that is not an
// address becomes the generic ChatGPT label, so no identifier leaks.
func MaskEmail(email string) string {
	local, domain, ok := strings.Cut(strings.TrimSpace(email), "@")
	if !ok || local == "" || domain == "" {
		return GroupAdminChatGPTLabel
	}
	runes := []rune(local)
	if len(runes) > 2 {
		runes = runes[:2]
	}
	return string(runes) + "…@" + domain
}

// CanAdministerGroup reports whether a key may hold the group-admin flag (R1).
func (k APIKey) CanAdministerGroup() bool {
	return k.GroupID != nil && *k.GroupID != "" && k.Fork == nil && !IsInternalKey(k.ID)
}

// IsGroupAdmin reports whether a key currently administers its group (R4).
func (k APIKey) IsGroupAdmin() bool {
	return k.GroupAdmin && !k.OnlyImages() && k.CanAdministerGroup()
}

// GroupAdminGroupRef names a group administrator's group in its session.
type GroupAdminGroupRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// GroupAdminSummary is GET /api/key-reports/group (R5).
type GroupAdminSummary struct {
	GeneratedAt time.Time       `json:"generatedAt"`
	Group       GroupAdminGroup `json:"group"`
	Period      ReportPeriod    `json:"period"`
	Summary     UsageMeasures   `json:"summary"`
	Previous    *UsageMeasures  `json:"previous"`
	Daily       []GroupAdminDay `json:"daily"`
	Keys        []GroupAdminKey `json:"keys"`
	Pool        *KeyPagePool    `json:"pool"`
	Models      []string        `json:"models"`
}

// GroupAdminDay is one local day of the summary: the group's totals only.
type GroupAdminDay struct {
	Date  string        `json:"date"`
	Total UsageMeasures `json:"total"`
}

// GroupAdminGroup is the group with its limits, the ceiling of own limits.
type GroupAdminGroup struct {
	ID           string      `json:"id"`
	Name         string      `json:"name"`
	Limits       []LimitRule `json:"limits"`
	AccountCount int         `json:"accountCount"`
	// SubstitutedModels are the models that accounts of the group currently
	// get a substitute for (R18).
	SubstitutedModels []GroupSubstitutedModel `json:"substitutedModels"`
}

// GroupSubstitutedModel counts a group's ChatGPT accounts by the model they
// currently get for one model name.
type GroupSubstitutedModel struct {
	Model       string `json:"model"`
	Substituted int    `json:"substituted"`
	Genuine     int    `json:"genuine"`
	Unknown     int    `json:"unknown"`
}

// GroupAdminKey is one key of the group as its administrator sees and edits
// it. Measures and MaxLimitPercent are the summary period's; write answers
// omit the measures.
type GroupAdminKey struct {
	ID                      string         `json:"id"`
	Name                    string         `json:"name"`
	Prefix                  string         `json:"prefix"`
	Status                  string         `json:"status"`
	ParentID                *string        `json:"parentId"`
	GroupAdmin              bool           `json:"groupAdmin"`
	IsCurrent               bool           `json:"isCurrent"`
	Editable                bool           `json:"editable"`
	ExpiresAt               *time.Time     `json:"expiresAt"`
	LastUsedAt              *time.Time     `json:"lastUsedAt"`
	CreatedAt               time.Time      `json:"createdAt"`
	AllowedModels           []string       `json:"allowedModels"`
	AllowedReasoningEfforts []string       `json:"allowedReasoningEfforts"`
	LimitOverrides          []LimitRule    `json:"limitOverrides"`
	RequestPool             *RequestPool   `json:"requestPool"`
	Measures                *UsageMeasures `json:"measures,omitempty"`
	MaxLimitPercent         *float64       `json:"maxLimitPercent"`
}

// GroupAdminAccount is one account of the group without identifiers (R6).
type GroupAdminAccount struct {
	Label     string            `json:"label"`
	Kind      string            `json:"kind"`
	PlanType  string            `json:"planType"`
	Status    string            `json:"status"`
	Primary   *GroupAdminWindow `json:"primary"`
	Secondary *GroupAdminWindow `json:"secondary"`
	// SubstitutedModels are the models the account currently gets a
	// substitute for (R18).
	SubstitutedModels []GroupAdminSubstitutedModel `json:"substitutedModels"`
}

// GroupAdminSubstitutedModel is one model an account gets a substitute for.
type GroupAdminSubstitutedModel struct {
	Model     string    `json:"model"`
	Since     time.Time `json:"since"`
	CheckedAt time.Time `json:"checkedAt"`
}

// GroupAdminWindow is one quota window's use and reset.
type GroupAdminWindow struct {
	UsedPercent float64    `json:"usedPercent"`
	ResetAt     *time.Time `json:"resetAt"`
}
