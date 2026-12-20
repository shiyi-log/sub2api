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
