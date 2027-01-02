// Package catalog enriches the dated librewrap provider feed with offline
// metadata copied from a local models.dev JSON snapshot. It never performs
// network calls and never reads or writes secrets.
package catalog

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"time"
)

// Feed is the dated, sourced provider catalog document (docs/providers.json).
type Feed struct {
	Schema     string     `json:"schema"`
	UpdatedAt  string     `json:"updated_at"`
	VerifiedAt string     `json:"verified_at,omitempty"`
	License    string     `json:"license,omitempty"`
	Sources    []Source   `json:"sources,omitempty"`
	Notes      string     `json:"notes,omitempty"`
	Providers  []Provider `json:"providers"`
}

type Source struct {
	Title string `json:"title"`
	URL   string `json:"url"`
}

type Provider struct {
	ID         string  `json:"id"`
	BaseURL    string  `json:"base_url"`
	Region     string  `json:"region,omitempty"`
	Tier       string  `json:"tier,omitempty"`
	Routed     bool    `json:"routed,omitempty"`
	Models     []Model `json:"models"`
	Notes      string  `json:"notes,omitempty"`
	VerifiedAt string  `json:"verified_at,omitempty"`
	Source     string  `json:"source,omitempty"`
}

type Model struct {
	ID           string        `json:"id"`
	Name         string        `json:"name,omitempty"`
	Limit        *Limit        `json:"limit,omitempty"`
	Cost         *Cost         `json:"cost,omitempty"`
	Capabilities *Capabilities `json:"capabilities,omitempty"`
	Modalities   *Modalities   `json:"modalities,omitempty"`
}

// UnmarshalJSON accepts both v1 model id strings and v2 model objects.
func (m *Model) UnmarshalJSON(data []byte) error {
	trim := bytes.TrimSpace(data)
	if len(trim) > 0 && trim[0] == '"' {
		var id string
		if err := json.Unmarshal(trim, &id); err != nil {
			return err
		}
		*m = Model{ID: id}
		return nil
	}
	type modelAlias Model
	var alias modelAlias
	if err := json.Unmarshal(trim, &alias); err != nil {
		return err
	}
	*m = Model(alias)
	return nil
}

type Limit struct {
	Context int `json:"context"`
	Output  int `json:"output"`
}

type Cost struct {
	Input      float64 `json:"input"`
	Output     float64 `json:"output"`
	CacheRead  float64 `json:"cache_read,omitempty"`
	CacheWrite float64 `json:"cache_write,omitempty"`
}

type Capabilities struct {
	ToolCall         bool `json:"tool_call"`
	Reasoning        bool `json:"reasoning"`
	Attachment       bool `json:"attachment"`
	StructuredOutput bool `json:"structured_output"`
}

type Modalities struct {
	Input  []string `json:"input,omitempty"`
	Output []string `json:"output,omitempty"`
}

// Snapshot is the subset of https://models.dev/api.json used for enrichment.
type Snapshot map[string]SnapshotProvider

type SnapshotProvider struct {
	ID     string                   `json:"id"`
	Name   string                   `json:"name"`
	API    string                   `json:"api"`
	Models map[string]SnapshotModel `json:"models"`
}

type SnapshotModel struct {
	ID               string      `json:"id"`
	Name             string      `json:"name"`
	Attachment       bool        `json:"attachment"`
	Reasoning        bool        `json:"reasoning"`
	ToolCall         bool        `json:"tool_call"`
	StructuredOutput bool        `json:"structured_output"`
	Modalities       *Modalities `json:"modalities"`
	Limit            *Limit      `json:"limit"`
	Cost             *Cost       `json:"cost"`
}

type Stats struct {
	Providers        int
	MatchedProviders int
	Models           int
	MatchedModels    int
}

var providerAliases = map[string]string{
	"googleai": "google",
}

// Enrich merges metadata from a models.dev snapshot into the feed and returns
// indented JSON. Unmatched models keep only their id/metadata; existing matched
// metadata is refreshed. Network access is never used.
func Enrich(feedData, snapshotData []byte, now time.Time) ([]byte, Stats, error) {
	var feed Feed
	if err := json.Unmarshal(feedData, &feed); err != nil {
		return nil, Stats{}, fmt.Errorf("parse provider feed: %w", err)
	}
	var snapshot Snapshot
	if err := json.Unmarshal(snapshotData, &snapshot); err != nil {
		return nil, Stats{}, fmt.Errorf("parse models.dev snapshot: %w", err)
	}
	byHost := make(map[string]string, len(snapshot))
	for key, prov := range snapshot {
		if host := urlHost(prov.API); host != "" {
			if _, exists := byHost[host]; !exists {
				byHost[host] = key
			}
		}
	}
	var stats Stats
	stats.Providers = len(feed.Providers)
	for i := range feed.Providers {
		p := &feed.Providers[i]
		stats.Models += len(p.Models)
		md, ok := snapshot[p.ID]
		if !ok {
			if alias, exists := providerAliases[p.ID]; exists {
				md, ok = snapshot[alias]
			}
		}
		if !ok {
			if key, exists := byHost[urlHost(p.BaseURL)]; exists {
				md, ok = snapshot[key]
			}
		}
		if !ok {
			continue
		}
		stats.MatchedProviders++
		for j := range p.Models {
			m, found := md.Models[p.Models[j].ID]
			if !found {
				continue
			}
			stats.MatchedModels++
			p.Models[j].Name = m.Name
			if m.Limit != nil && (m.Limit.Context > 0 || m.Limit.Output > 0) {
				limit := *m.Limit
				p.Models[j].Limit = &limit
			}
			if m.Cost != nil {
				cost := *m.Cost
				p.Models[j].Cost = &cost
			}
			p.Models[j].Capabilities = &Capabilities{
				ToolCall:         m.ToolCall,
				Reasoning:        m.Reasoning,
				Attachment:       m.Attachment,
				StructuredOutput: m.StructuredOutput,
			}
			if m.Modalities != nil {
				mod := *m.Modalities
				p.Models[j].Modalities = &mod
			}
		}
	}
	feed.Schema = "librewrap.providers.v2"
	if now.IsZero() {
		now = time.Now()
	}
	feed.UpdatedAt = now.UTC().Format("2006-01-02")
	out, err := json.MarshalIndent(feed, "", "  ")
	if err != nil {
		return nil, Stats{}, fmt.Errorf("encode provider feed: %w", err)
	}
	return append(out, '\n'), stats, nil
}

func urlHost(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}
