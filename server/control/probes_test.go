package control

import (
	"testing"
	"time"
)

func TestProbeScheduleEligibility(t *testing.T) {
	now := time.Now()
	key := GatewayKey{Enabled: true, ProbeSchedule: &ProbeSchedule{IntervalMinutes: 15, Model: "m", Protocol: "openai_chat"}}
	if !probeDue(key, now) {
		t.Fatal("首次轮询应执行")
	}
	key.ProbeStartedAt = &now
	interval := time.Duration(key.ProbeSchedule.IntervalMinutes) * time.Minute
	if probeDue(key, now.Add(interval-time.Second)) || !probeDue(key, now.Add(interval)) {
		t.Fatal("未遵守巡检间隔")
	}
	key.ProbeStartedAt = nil
	key.ExpiresAt = &now
	if probeDue(key, now) {
		t.Fatal("已过期密钥仍会发送请求")
	}
	key.ExpiresAt = nil
	key.Enabled = false
	if probeDue(key, now) {
		t.Fatal("停用密钥仍会发送请求")
	}
	key.Enabled = true
	key.resetGatewayChecks()
	if probeDue(key, now) || key.ProbeSchedule != nil {
		t.Fatal("切换分组未撤销测速配置")
	}
}

func TestProbeRouteCooling(t *testing.T) {
	now := time.Date(2026, 12, 20, 6, 0, 0, 0, time.UTC)
	old := now.Add(-3 * time.Hour)
	if cooling, resumed := probeCoolingDecision(false, nil, &old, nil, now); !cooling || resumed {
		t.Fatalf("三小时无主动调用应进入冷却，cooling=%v resumed=%v", cooling, resumed)
	}
	coolingAt := now.Add(-time.Minute)
	recent := now.Add(-time.Second)
	if cooling, resumed := probeCoolingDecision(true, &coolingAt, &recent, nil, now); cooling || !resumed {
		t.Fatalf("冷却期间出现主动调用应恢复，cooling=%v resumed=%v", cooling, resumed)
	}
	if cooling, resumed := probeCoolingDecision(true, &coolingAt, &old, nil, now); !cooling || resumed {
		t.Fatalf("没有新的主动调用不得恢复，cooling=%v resumed=%v", cooling, resumed)
	}
	if cooling, resumed := probeCoolingDecision(false, nil, &recent, nil, now); cooling || resumed {
		t.Fatalf("近期主动调用不应进入冷却，cooling=%v resumed=%v", cooling, resumed)
	}
	if cooling, resumed := probeCoolingDecision(false, nil, nil, nil, now); cooling || resumed {
		t.Fatalf("从未有业务或补测调用时应允许首次补测，cooling=%v resumed=%v", cooling, resumed)
	}
	if cooling, resumed := probeCoolingDecision(false, nil, nil, &old, now); !cooling || resumed {
		t.Fatalf("补测尝试超过三小时且无业务调用应进入冷却，cooling=%v resumed=%v", cooling, resumed)
	}
}
