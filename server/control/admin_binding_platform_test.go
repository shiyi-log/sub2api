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
