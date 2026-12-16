package control

import (
	"slices"
	"testing"
	"time"
)

func TestLatestProbeModels(t *testing.T) {
	now := time.Now()
	old := now.Add(-25 * time.Hour)
	a := GatewayKey{ID: "a", Enabled: true, DirectoryStatus: "ok", DirectorySyncedAt: &now, Models: []string{"gpt-6.9-astra", "gpt-image-2.6", "gpt-7-preview", "claude-opus-4-8", "claude-3-5-haiku-20241022", "gemini-4-neon", "grok-4.20-0309-reasoning", "grok-4.20-reasoning", "grok-4.20-multi-agent", "deepseek-v4.1-flash-1214", "unknown"}}
	b := GatewayKey{ID: "b", Enabled: true, DirectoryStatus: "ok", DirectorySyncedAt: &now, Models: []string{"gpt-6.10-astra", "gpt-6.10-astra", "claude-opus-5-5", "claude-sonnet-5-5", "gemini-4-carbon", "gemini-3.8-flash", "grok-4.7", "grok-4.6-latest", "deepseek-v4.1-flash"}}
	c := buildProbeCatalog([]GatewayKey{a, b}, now)
	if !slices.Equal(c.Choices["a"], []string{"gemini-4-neon"}) || len(c.Choices["b"]) != 6 || len(c.Latest) != 7 {
		t.Fatalf("版本或系列过滤错误 %+v", c)
	}
	b.ProbeSchedule = &ProbeSchedule{Model: "gpt-6.9-astra"}
	if c.resolve(b) != "" {
		t.Fatal("旧任务不得测试旧模型")
	}
	b.ProbeSchedule.FollowLatest = true
	if c.resolve(b) != "gpt-6.10-astra" {
		t.Fatal("未跟随同型号的新版本")
	}
	b.ProbeSchedule.Model = "gpt-6.9-sol"
	if c.resolve(b) != "" {
		t.Fatal("不能跨型号切换")
	}
	b.DirectorySyncedAt = &old
	c = buildProbeCatalog([]GatewayKey{a, b}, now)
	if len(c.Choices["b"]) != 0 || slices.Contains(c.Choices["a"], "gpt-6.9-astra") {
		t.Fatal("目录过期不得回退旧模型")
	}
}
