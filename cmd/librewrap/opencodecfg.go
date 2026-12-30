package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"strings"

	"github.com/hzcht/librewrap/internal/config"
)

type ocProvider struct {
	Name     string             `json:"name"`
	Package  string             `json:"package"`
	Settings ocSettings         `json:"settings"`
	Models   map[string]ocModel `json:"models"`
}

type ocSettings struct {
	BaseURL string `json:"baseURL"`
	APIKey  string `json:"apiKey"`
}

type ocModel struct {
	ModelID      string         `json:"modelID"`
	Name         string         `json:"name"`
	Capabilities ocCapabilities `json:"capabilities"`
	Limit        *ocLimit       `json:"limit,omitempty"`
}

type ocCapabilities struct {
	Tools  bool     `json:"tools"`
	Input  []string `json:"input"`
	Output []string `json:"output"`
}

type ocLimit struct {
	Context int `json:"context,omitempty"`
	Output  int `json:"output,omitempty"`
}

const opencodeProviderPackage = "@opencode/ai/providers/openai-compatible"

// buildOpencodeProvider derives the providers.librewrap block for opencode.jsonc
// from the librewrap config. It never embeds server.api_key: when client auth is
// enabled it emits an {env:LIBREWRAP_API_KEY} reference instead.
func buildOpencodeProvider(cfg *config.Config) ocProvider {
	host, port, err := net.SplitHostPort(cfg.Server.Listen)
	if err != nil {
		host, port = "127.0.0.1", "8080"
	}
	switch host {
	case "", "0.0.0.0", "::", "[::]":
		host = "127.0.0.1"
	}
	apiKey := "librewrap-local" // #nosec G101 -- dummy local OpenCode client key when server.api_key is unset
	if cfg.Server.APIKey != "" {
		apiKey = "{env:LIBREWRAP_API_KEY}" // #nosec G101 -- OpenCode env placeholder reference, not a credential
	}
	models := make(map[string]ocModel, len(cfg.Aliases))
	for _, aliasName := range cfg.AliasNames() {
		alias := cfg.Aliases[aliasName]
		key := aliasName
		if _, rest, ok := strings.Cut(aliasName, "/"); ok && rest != "" {
			key = rest
		}
		ctxLen, maxOut := configAliasLimits(cfg, alias)
		var limit *ocLimit
		if ctxLen > 0 || maxOut > 0 {
			limit = &ocLimit{Context: ctxLen, Output: maxOut}
		}
		models[key] = ocModel{
			ModelID: aliasName,
			Name:    "librewrap " + key,
			Capabilities: ocCapabilities{
				Tools:  configAliasSupportsTools(cfg, alias),
				Input:  []string{"text"},
				Output: []string{"text"},
			},
			Limit: limit,
		}
	}
	return ocProvider{
		Name:    "librewrap",
		Package: opencodeProviderPackage,
		Settings: ocSettings{
			BaseURL: "http://" + net.JoinHostPort(host, port) + "/v1",
			APIKey:  apiKey,
		},
		Models: models,
	}
}

func writeOpencodeConfig(w io.Writer, cfg *config.Config) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	if err := enc.Encode(buildOpencodeProvider(cfg)); err != nil {
		return fmt.Errorf("encode opencode provider config: %w", err)
	}
	return nil
}

func configAliasSupportsTools(cfg *config.Config, alias *config.Alias) bool {
	if alias == nil {
		return true
	}
	if alias.Type == "direct" {
		if prov := cfg.Providers[alias.Provider]; prov != nil {
			if mdl := prov.Models[alias.Model]; mdl != nil {
				return mdl.ToolsSupported()
			}
		}
		return true
	}
	for _, entry := range alias.Pool {
		prov := cfg.Providers[entry.Provider]
		if prov == nil {
			continue
		}
		if mdl := prov.Models[entry.Model]; mdl != nil && mdl.ToolsSupported() {
			return true
		}
	}
	return false
}

func configAliasLimits(cfg *config.Config, alias *config.Alias) (int, int) {
	if alias == nil {
		return 0, 0
	}
	ctxLen, maxOut := alias.ContextWindow, alias.MaxOutputTokens
	if alias.Type == "direct" {
		if prov := cfg.Providers[alias.Provider]; prov != nil {
			if mdl := prov.Models[alias.Model]; mdl != nil {
				if ctxLen == 0 {
					ctxLen = mdl.ContextWindow
				}
				if maxOut == 0 {
					maxOut = mdl.MaxOutputTokens
				}
			}
		}
		return ctxLen, maxOut
	}
	minCtx, minOut := 0, 0
	for _, entry := range alias.Pool {
		prov := cfg.Providers[entry.Provider]
		if prov == nil {
			continue
		}
		mdl := prov.Models[entry.Model]
		if mdl == nil {
			continue
		}
		if mdl.ContextWindow > 0 && (minCtx == 0 || mdl.ContextWindow < minCtx) {
			minCtx = mdl.ContextWindow
		}
		if mdl.MaxOutputTokens > 0 && (minOut == 0 || mdl.MaxOutputTokens < minOut) {
			minOut = mdl.MaxOutputTokens
		}
	}
	if ctxLen == 0 {
		ctxLen = minCtx
	}
	if maxOut == 0 {
		maxOut = minOut
	}
	return ctxLen, maxOut
}
