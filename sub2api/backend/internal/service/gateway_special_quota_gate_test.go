package service

import (
	"context"
	"testing"
	"time"
)

func specialGateAccount(id int64, name string, used float64) Account {
	return Account{
		ID: id, Name: name, Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
		Status: StatusActive, Schedulable: true, GroupIDs: []int64{2},
		Extra: map[string]any{"quota_limit": 1.0, "quota_used": used},
	}
}

func TestApplyNamedQuotaGateKeepsFixedPriorityAndBlocksOrdinaryAccounts(t *testing.T) {
	ordinary := specialGateAccount(7, "普通渠道", 0)
	longTerm := specialGateAccount(3, "长效车", 0)
	overnight := specialGateAccount(1, "过夜车", 0)
	accounts := []Account{ordinary, longTerm, overnight}
	got := applyNamedQuotaGate(context.Background(), quotaInt64Ptr(2), PlatformOpenAI, accounts)
	if len(got) != 2 || got[0].Name != "过夜车" || got[1].Name != "长效车" {
		t.Fatalf("额度未耗尽时必须固定只走过夜车、长效车且顺序固定: %+v", got)
	}

	accounts[1].Extra["quota_used"] = 1.0
	got = applyNamedQuotaGate(context.Background(), quotaInt64Ptr(2), PlatformOpenAI, accounts)
	if len(got) != 2 {
		t.Fatalf("只一个特殊账户限额时不应放行普通渠道: %+v", got)
	}
	accounts[2].Extra["quota_used"] = 1.0
	got = applyNamedQuotaGate(context.Background(), quotaInt64Ptr(2), PlatformOpenAI, accounts)
	if len(got) != 3 {
		t.Fatalf("两个特殊账户都限额后应恢复普通渠道: %+v", got)
	}
}

func TestApplyNamedQuotaGateOnlyAppliesToOpenAIGroups(t *testing.T) {
	accounts := []Account{specialGateAccount(1, "过夜车", 0), specialGateAccount(3, "长效车", 0), specialGateAccount(7, "普通渠道", 0)}
	for _, tc := range []struct {
		name     string
		groupID  *int64
		platform string
	}{
		{name: "other platform", groupID: quotaInt64Ptr(2), platform: PlatformAnthropic},
		{name: "ungrouped", groupID: nil, platform: PlatformOpenAI},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := applyNamedQuotaGate(context.Background(), tc.groupID, tc.platform, accounts); len(got) != len(accounts) {
				t.Fatalf("不应对该请求应用特殊账户闸门: %+v", got)
			}
		})
	}
}

func TestApplyNamedQuotaGateUsesCodexOAuthWindowsAndRejectsDuplicateNames(t *testing.T) {
	overnight := Account{ID: 1, Name: "过夜车", Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true,
		Extra: map[string]any{"codex_5h_used_percent": float64(100), "codex_5h_reset_at": "2099-01-01T00:00:00Z"}}
	longTerm := Account{ID: 3, Name: "长效车", Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true}
	ordinary := specialGateAccount(7, "普通渠道", 0)
	got := applyNamedQuotaGate(context.Background(), quotaInt64Ptr(2), PlatformOpenAI, []Account{overnight, longTerm, ordinary})
	if len(got) != 2 || got[0].Name != "过夜车" || got[1].Name != "长效车" {
		t.Fatalf("仅过夜车达到 OAuth 窗口限额时仍不应放行普通渠道: %+v", got)
	}
	longTerm.Extra = map[string]any{"codex_5h_used_percent": float64(100), "codex_5h_reset_at": "2099-01-01T00:00:00Z"}
	got = applyNamedQuotaGate(context.Background(), quotaInt64Ptr(2), PlatformOpenAI, []Account{overnight, longTerm, ordinary})
	if len(got) != 3 {
		t.Fatalf("两个 OAuth 特殊账户都达到窗口限额后应放行普通渠道: %+v", got)
	}
	duplicate := []Account{specialGateAccount(1, "过夜车", 0), specialGateAccount(3, "过夜车", 0), ordinary}
	if got = applyNamedQuotaGate(context.Background(), quotaInt64Ptr(2), PlatformOpenAI, duplicate); len(got) != 3 {
		t.Fatalf("重复特殊名称不能误开启闸门: %+v", got)
	}
	other := specialGateAccount(1, "过夜车", 0)
	other.Platform = PlatformAnthropic
	if namedPriorityRank(&other) != 2 {
		t.Fatal("其他平台的同名账户不应改变固定排序")
	}
}

func TestApplyNamedQuotaGateUsesFullDirectoryWhenSchedulableProjectionOmitsSpecial(t *testing.T) {
	overnight := specialGateAccount(1, "过夜车", 0)
	overnight.Schedulable = false
	longTerm := specialGateAccount(3, "长效车", 0)
	ordinary := specialGateAccount(7, "普通渠道", 0)
	got := applyNamedQuotaGateWithSource(context.Background(), quotaInt64Ptr(2), PlatformOpenAI,
		[]Account{ordinary, longTerm}, []Account{overnight, longTerm, ordinary})
	if len(got) != 1 || got[0].Name != "长效车" {
		t.Fatalf("特殊账号因非配额状态被过滤时只能保留可见特殊账号: %+v", got)
	}

	resetAt := time.Now().Add(time.Hour)
	overnight.Schedulable = true
	overnight.RateLimitResetAt = &resetAt
	longTerm.Schedulable = true
	longTerm.RateLimitResetAt = &resetAt
	got = applyNamedQuotaGateWithSource(context.Background(), quotaInt64Ptr(2), PlatformOpenAI,
		[]Account{ordinary, longTerm}, []Account{overnight, longTerm, ordinary})
	if len(got) != 2 {
		t.Fatalf("两个特殊账号明确处于限额冷却时应放行完整候选: %+v", got)
	}
}

func TestApplyNamedQuotaGateReleasesOrdinaryAccountsWhenSpecialAccountsUnavailable(t *testing.T) {
	overnight := specialGateAccount(1, "过夜车", 0)
	overnight.Status = StatusError
	overnight.Schedulable = false
	longTerm := specialGateAccount(3, "长效车", 1)
	ordinary := specialGateAccount(7, "普通渠道", 0)
	got := applyNamedQuotaGate(context.Background(), quotaInt64Ptr(2), PlatformOpenAI, []Account{overnight, longTerm, ordinary})
	if len(got) != 3 {
		t.Fatalf("特殊账号均不可用时应恢复普通候选: %+v", got)
	}
}

func quotaInt64Ptr(value int64) *int64 { return &value }
