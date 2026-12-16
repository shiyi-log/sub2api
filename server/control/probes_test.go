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
