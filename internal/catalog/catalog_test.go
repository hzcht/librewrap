package catalog

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestEnrichModelsDevMetadata(t *testing.T) {
	feed := []byte(`{
  "schema": "librewrap.providers.v1",
  "updated_at": "2027-01-02",
  "providers": [
    {
      "id": "example",
      "base_url": "https://api.example.invalid/v1",
      "models": ["m1", "missing"]
    }
  ]
}`)
	snapshot := []byte(`{
  "example": {
    "id": "example",
    "name": "Example",
    "api": "https://api.example.invalid/v1",
    "models": {
      "m1": {
        "id": "m1",
        "name": "Model One",
        "attachment": true,
        "reasoning": true,
        "tool_call": true,
        "structured_output": false,
        "modalities": {"input": ["text", "image"], "output": ["text"]},
        "limit": {"context": 128000, "output": 8192},
        "cost": {"input": 1.5, "output": 4, "cache_read": 0.25}
      }
    }
  }
}`)
	out, stats, err := Enrich(feed, snapshot, time.Date(2027, 1, 3, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("Enrich: %v", err)
	}
	if stats.MatchedProviders != 1 || stats.Models != 2 || stats.MatchedModels != 1 {
		t.Fatalf("stats = %+v", stats)
	}
	var got Feed
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("enriched JSON invalid: %v", err)
	}
	if got.Schema != "librewrap.providers.v2" || got.UpdatedAt != "2027-01-03" {
		t.Fatalf("metadata = schema %q updated %q", got.Schema, got.UpdatedAt)
	}
	models := got.Providers[0].Models
	if len(models) != 2 || models[0].ID != "m1" || models[1].ID != "missing" {
		t.Fatalf("models = %+v", models)
	}
	m := models[0]
	if m.Name != "Model One" || m.Limit == nil || m.Limit.Context != 128000 || m.Limit.Output != 8192 {
		t.Fatalf("model limit/name = %+v", m)
	}
	if m.Cost == nil || m.Cost.Input != 1.5 || m.Cost.Output != 4 || m.Cost.CacheRead != 0.25 {
		t.Fatalf("model cost = %+v", m.Cost)
	}
	if m.Capabilities == nil || !m.Capabilities.ToolCall || !m.Capabilities.Reasoning || !m.Capabilities.Attachment || m.Capabilities.StructuredOutput {
		t.Fatalf("model capabilities = %+v", m.Capabilities)
	}
	if m.Modalities == nil || len(m.Modalities.Input) != 2 || len(m.Modalities.Output) != 1 {
		t.Fatalf("model modalities = %+v", m.Modalities)
	}
	if models[1].Limit != nil || models[1].Cost != nil || models[1].Capabilities != nil {
		t.Fatalf("unmatched model should stay metadata-free: %+v", models[1])
	}
}

func TestEnrichMatchesProviderAliasAndHost(t *testing.T) {
	feed := []byte(`{
  "schema": "librewrap.providers.v1",
  "providers": [
    {"id": "googleai", "base_url": "https://generativelanguage.googleapis.com/v1beta/openai", "models": [{"id": "gemini-test"}]},
    {"id": "byurl", "base_url": "https://api.hostmatch.invalid/v1", "models": [{"id": "h1"}]}
  ]
}`)
	snapshot := []byte(`{
  "google": {"id": "google", "api": "https://generativelanguage.googleapis.com/v1beta", "models": {
    "gemini-test": {"id": "gemini-test", "name": "Gemini Test", "limit": {"context": 1000, "output": 100}}
  }},
  "host-provider": {"id": "host-provider", "api": "https://api.hostmatch.invalid/v1", "models": {
    "h1": {"id": "h1", "name": "Host One", "tool_call": true}
  }}
}`)
	out, stats, err := Enrich(feed, snapshot, time.Time{})
	if err != nil {
		t.Fatalf("Enrich: %v", err)
	}
	if stats.MatchedProviders != 2 || stats.MatchedModels != 2 {
		t.Fatalf("stats = %+v", stats)
	}
	if !strings.Contains(string(out), `"name": "Gemini Test"`) || !strings.Contains(string(out), `"name": "Host One"`) {
		t.Fatalf("enriched output missing metadata:\n%s", out)
	}
}
