package librewrap

import (
	"encoding/json"
	"net/url"
	"os"
	"testing"
)

func TestProvidersFeedIsDatedSourcedAndValid(t *testing.T) {
	raw, err := os.ReadFile("docs/providers.json")
	if err != nil {
		t.Fatalf("read docs/providers.json: %v", err)
	}
	var feed struct {
		Schema    string `json:"schema"`
		UpdatedAt string `json:"updated_at"`
		Verified  string `json:"verified_at"`
		Providers []struct {
			ID      string `json:"id"`
			BaseURL string `json:"base_url"`
			Models  []struct {
				ID    string `json:"id"`
				Limit *struct {
					Context int `json:"context"`
					Output  int `json:"output"`
				} `json:"limit"`
				Cost *struct {
					Input  float64 `json:"input"`
					Output float64 `json:"output"`
				} `json:"cost"`
				Capabilities *struct {
					ToolCall bool `json:"tool_call"`
				} `json:"capabilities"`
			} `json:"models"`
			VerifiedAt string `json:"verified_at"`
			Source     string `json:"source"`
		} `json:"providers"`
	}
	if err := json.Unmarshal(raw, &feed); err != nil {
		t.Fatalf("parse docs/providers.json: %v", err)
	}
	if feed.Schema != "librewrap.providers.v2" || feed.UpdatedAt == "" || feed.Verified == "" {
		t.Fatalf("feed metadata = schema %q updated %q verified %q", feed.Schema, feed.UpdatedAt, feed.Verified)
	}
	if len(feed.Providers) == 0 {
		t.Fatal("providers feed is empty")
	}
	seen := map[string]bool{}
	enriched := 0
	for i, p := range feed.Providers {
		if p.ID == "" || seen[p.ID] {
			t.Fatalf("provider[%d] id %q missing or duplicate", i, p.ID)
		}
		seen[p.ID] = true
		u, err := url.Parse(p.BaseURL)
		if err != nil || u.Scheme != "https" || u.Host == "" {
			t.Fatalf("provider %q base_url %q is not https", p.ID, p.BaseURL)
		}
		if len(p.Models) == 0 || p.VerifiedAt == "" || p.Source == "" {
			t.Fatalf("provider %q missing models/verified_at/source", p.ID)
		}
		for _, m := range p.Models {
			if m.ID == "" {
				t.Fatalf("provider %q has a model without id", p.ID)
			}
			if m.Limit != nil || m.Cost != nil || m.Capabilities != nil {
				enriched++
			}
		}
	}
	if enriched == 0 {
		t.Fatal("providers feed has no enriched model metadata")
	}
	for _, want := range []string{"tokenharbor", "kilo", "requesty"} {
		if !seen[want] {
			t.Fatalf("feed is missing %q", want)
		}
	}
}
