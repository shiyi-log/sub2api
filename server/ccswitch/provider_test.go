package ccswitch

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestProviderLink(t *testing.T) {
	provider := Provider{Name: "自有站 / OpenAI", Endpoint: "https://relay.example/v1", App: "codex",
		APIFormat: "openai_responses", Model: "model-A", APIKey: "test-key+&="}
	link, err := Build(provider)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := Parse(link + "&usageScript=never-execute")
	if err != nil || parsed != provider {
		t.Fatalf("provider round trip failed: %v", err)
	}
	data, err := json.Marshal(parsed)
	if err != nil || strings.Contains(string(data), "test-key") {
		t.Fatal("provider preview exposes the API key")
	}
	for _, bad := range []string{
		link + "&apiKey=duplicate",
		strings.Replace(link, "resource=provider", "resource=mcp", 1),
		strings.Replace(link, "relay.example", "user%40relay.example", 1),
	} {
		if _, err := Parse(bad); err == nil {
			t.Fatal("accepted an invalid provider link")
		}
	}
}
