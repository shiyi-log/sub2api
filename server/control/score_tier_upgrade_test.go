package control

import (
	"reflect"
	"testing"
	"time"
)

func TestSelfTierUpgradeFrom071(t *testing.T) {
	load, base, score := 760, 1000, 26
	now := time.Now().UTC()
	a := managedAccount{ID: 2, Name: "自用", GroupIDs: []string{"7"}, Status: "active", Schedulable: true, CanReadLoad: true, Priority: 10350, LoadFactor: &load}
	legacy := schedulerTarget(a)
	legacy.MinPriority, legacy.PriorityStep = 10000, 25
	legacy.BaseLoad, legacy.LastScore, legacy.LastChange = &base, &score, &now

	tiers := defaultPriorityTiers()
	for _, self := range []priorityTier{tiers.Self, {Min: 14000, Step: 40}} {
		tiers.Self = self
		got, want := legacy, legacy
		want.MinPriority, want.PriorityStep = self.Min, self.Step
		got.upgradePriority(a, tiers)
		got.upgradePriority(a, tiers)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("迁移只能更新分层，得到 %+v，期望 %+v", got, want)
		}
		ordinary := schedulerTarget(managedAccount{ID: 3, Name: "普通"}, tiers)
		if targetPriority(got, 100) <= targetPriority(ordinary, 0) {
			t.Fatal("自用最高档也必须排在普通渠道最低档之后")
		}
	}

	manual := a
	manual.Priority++
	got := legacy
	got.upgradePriority(manual)
	if d := (scorePolicy{AdjustLoad: true}).decide(got, manual, nil, now); d.Reason != "已手动调整，请重新预览" {
		t.Fatalf("升级不得接管人工调整 %+v", d)
	}
}

func TestSelfTierUpgradePreservesIdentityAndCustomTiers(t *testing.T) {
	a := managedAccount{ID: 2, Name: "自用", GroupIDs: []string{"7"}}
	legacy := schedulerTarget(a)
	legacy.MinPriority, legacy.PriorityStep = 10000, 25
	for _, change := range []func(*managedAccount){
		func(v *managedAccount) { v.ID++ },
		func(v *managedAccount) { v.GroupIDs = []string{"9"} },
		func(v *managedAccount) { v.Name = "普通" },
	} {
		current, got := a, legacy
		change(&current)
		got.upgradePriority(current)
		if !reflect.DeepEqual(got, legacy) {
			t.Fatal("账户或分组变化时不得迁移")
		}
	}
	renamed := legacy
	renamed.Identity = schedulerIdentityForProfile(a, "ordinary")
	renamed.upgradePriority(a)
	if renamed.MinPriority != 10000 || renamed.Identity != schedulerIdentityForProfile(a, "ordinary") {
		t.Fatal("有步长的普通账户改名不得匹配旧版自用迁移")
	}

	tiers := defaultPriorityTiers()
	tiers.Ordinary.Step = 400
	tiers.Self = priorityTier{Min: 10000, Step: 25}
	got := legacy
	got.upgradePriority(a, tiers)
	if !reflect.DeepEqual(got, legacy) {
		t.Fatal("有效的自定义自用区间不应被默认值替代")
	}
	custom := legacy
	custom.MinPriority, custom.PriorityStep = 13000, 30
	got = custom
	got.upgradePriority(a)
	if !reflect.DeepEqual(got, custom) {
		t.Fatal("不能修改其他已保存的分层")
	}
}
