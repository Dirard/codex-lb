package domain

import (
	"errors"
	"testing"
)

func TestEffectiveKeyRulesKeepTheLowerLimitAndAddOwnRules(t *testing.T) {
	model := "gpt-x"
	group := []LimitRule{{Type: LimitCostUSD, Window: WindowWeekly, MaxValue: 50}, {Type: LimitTotalTokens, Window: WindowDaily, MaxValue: 1000}}
	own := []LimitRule{{Type: LimitCostUSD, Window: WindowWeekly, MaxValue: 10}, {Type: LimitCostUSD, Window: WindowDaily, MaxValue: 3, ModelFilter: &model}}
	got := EffectiveKeyRules(group, own)
	if len(got) != 3 || got[0].MaxValue != 10 || got[1].MaxValue != 1000 || got[2].MaxValue != 3 || got[2].ModelFilter == nil {
		t.Fatalf("effective rules %+v", got)
	}
	// A group lowered below the own rule wins without rewriting the own rule.
	lowered := []LimitRule{{Type: LimitCostUSD, Window: WindowWeekly, MaxValue: 5}}
	if got := EffectiveKeyRules(lowered, own); got[0].MaxValue != 5 || own[0].MaxValue != 10 {
		t.Fatalf("lowered group %+v", got)
	}
	if got := EffectiveKeyRules(group, nil); len(got) != 2 || got[0].MaxValue != 50 {
		t.Fatalf("no own rules %+v", got)
	}
}

func TestCheckOwnLimitsRefusesRulesAboveTheGroup(t *testing.T) {
	group := []LimitRule{{Type: LimitCostUSD, Window: WindowWeekly, MaxValue: 50}}
	if err := CheckOwnLimits(group, []LimitRule{{Type: LimitCostUSD, Window: WindowWeekly, MaxValue: 80}}); !errors.Is(err, ErrLimitAboveGroup) {
		t.Fatalf("above the group: %v", err)
	}
	if err := CheckOwnLimits(group, []LimitRule{{Type: LimitCostUSD, Window: WindowWeekly, MaxValue: 50}, {Type: LimitCostUSD, Window: WindowDaily, MaxValue: 99}}); err != nil {
		t.Fatalf("equal and unmatched rules: %v", err)
	}
	if err := CheckOwnLimits(group, []LimitRule{{Type: LimitCostUSD, Window: WindowDaily, MaxValue: 1}, {Type: LimitCostUSD, Window: WindowDaily, MaxValue: 2}}); !errors.Is(err, ErrInvalidLimit) {
		t.Fatalf("duplicate own rules: %v", err)
	}
}

func TestMaskedAccountLabels(t *testing.T) {
	for _, tc := range []struct {
		account Account
		want    string
	}{
		{Account{Email: "alexander@example.com"}, "al…@example.com"},
		{Account{Email: "a@example.com"}, "a…@example.com"},
		{Account{Email: "alexander@example.com", Alias: "Team pro"}, "Team pro"},
		{Account{ID: "acct-1"}, GroupAdminChatGPTLabel},
		{Account{Email: "not-an-address"}, GroupAdminChatGPTLabel},
		{Account{Kind: AccountExternal, Alias: "Z.AI"}, "Z.AI"},
		{Account{Kind: AccountExternal}, GroupAdminSourceLabel},
	} {
		if got := MaskedAccountLabel(tc.account); got != tc.want {
			t.Fatalf("%+v: %q, want %q", tc.account, got, tc.want)
		}
	}
}

func TestOnlyGroupedPlainKeysAdministerGroups(t *testing.T) {
	group := "g"
	for _, tc := range []struct {
		key  APIKey
		want bool
	}{
		{APIKey{ID: "k", GroupID: &group, GroupAdmin: true}, true},
		{APIKey{ID: "k", GroupAdmin: true}, false},
		{APIKey{ID: "k", GroupID: &group, GroupAdmin: true, Fork: &KeyFork{ParentID: "p"}}, false},
		{APIKey{ID: LocalProxyKeyID, GroupID: &group, GroupAdmin: true}, false},
		{APIKey{ID: "k", GroupID: &group}, false},
	} {
		if got := tc.key.IsGroupAdmin(); got != tc.want {
			t.Fatalf("%+v: %v", tc.key, got)
		}
	}
}
