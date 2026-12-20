package control

import "testing"

func TestBindingPlatformCompatible(t *testing.T) {
	tests := []struct {
		platform string
		protocol string
		want     bool
	}{
		{"openai", "openai_chat", true},
		{"openai", "openai_responses", true},
		{"deepseek", "openai_chat", true},
		{"grok", "openai_responses", true},
		{"anthropic", "openai_chat", false},
		{"deepseek", "anthropic", false},
		{"gemini", "gemini_native", true},
		{"grok", "gemini_native", false},
	}
	for _, test := range tests {
		if got := bindingPlatformCompatible(test.platform, test.protocol); got != test.want {
			t.Errorf("bindingPlatformCompatible(%q, %q) = %t, want %t", test.platform, test.protocol, got, test.want)
		}
	}
}

func TestBindingGroupCompatibilityUsesTargetPlatform(t *testing.T) {
	tests := []struct {
		target, protocol, group string
		want                    bool
	}{
		{"deepseek", "openai_chat", "deepseek", true},
		{"deepseek", "openai_chat", "openai", false},
		{"grok", "openai_chat", "grok", true},
		{"grok", "openai_chat", "composite", true},
		{"", "openai_chat", "openai", true},
		{"", "openai_chat", "deepseek", false},
		{"", "unknown", "", false},
		{"", "unknown", "composite", false},
		{"unknown", "openai_chat", "unknown", false},
		{"openai", "openai_chat", "", false},
		{"grok", "anthropic", "composite", false},
	}
	for _, test := range tests {
		if got := bindingGroupCompatible(test.target, test.protocol, test.group); got != test.want {
			t.Errorf("bindingGroupCompatible(%q, %q, %q) = %t, want %t", test.target, test.protocol, test.group, got, test.want)
		}
	}
}

func TestEffectiveBindingAccountIDPrefersExplicitThenExisting(t *testing.T) {
	if got := effectiveBindingAccountID(bindingInput{AccountID: "50"}, bindingDTO{AccountID: "60"}); got != "50" {
		t.Fatalf("explicit account id got %q", got)
	}
	if got := effectiveBindingAccountID(bindingInput{}, bindingDTO{AccountID: "60"}); got != "60" {
		t.Fatalf("existing binding account id got %q", got)
	}
}

func TestBindingForcedProtocol(t *testing.T) {
	for _, tc := range []struct {
		protocol, mode string
		want           bool
	}{
		{"openai_chat", "auto", true},
		{"openai_responses", "", true},
		{"openai_responses", "force_chat_completions", false},
		{"openai_chat", "force_responses", false},
		{"openai_responses", "force_responses", true},
		{"openai_chat", "force_chat_completions", true},
	} {
		if bindingModeCompatible("openai", tc.protocol, tc.mode) != tc.want {
			t.Fatalf("协议 %s 与固定模式 %s 的匹配结果错误", tc.protocol, tc.mode)
		}
	}
}
