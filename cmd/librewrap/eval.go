package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/hzcht/librewrap/internal/config"
)

type evalAliasSummary struct {
	Alias              string  `json:"alias"`
	Requests           int     `json:"requests"`
	OK                 int     `json:"ok"`
	Errors             int     `json:"errors"`
	PromptTokens       int64   `json:"prompt_tokens"`
	CompletionTokens   int64   `json:"completion_tokens"`
	CachedPromptTokens int64   `json:"cached_prompt_tokens"`
	FreshPromptTokens  int64   `json:"fresh_prompt_tokens"`
	Cost               float64 `json:"cost"`
	TTFTP50MS          int64   `json:"ttft_p50_ms"`
	TTFTP95MS          int64   `json:"ttft_p95_ms"`
	DurationP50MS      int64   `json:"duration_p50_ms"`
	DurationP95MS      int64   `json:"duration_p95_ms"`
}

type evalReport struct {
	GeneratedAt string             `json:"generated_at"`
	BaseURL     string             `json:"base_url"`
	Prompts     int                `json:"prompts"`
	Aliases     []evalAliasSummary `json:"aliases"`
}

type evalPrompt struct {
	raw    string
	body   map[string]any
	parsed bool
}

type evalUsage struct {
	PromptTokens     int64    `json:"prompt_tokens"`
	CompletionTokens int64    `json:"completion_tokens"`
	Cost             *float64 `json:"cost"`
	PromptDetails    *struct {
		CachedTokens int64 `json:"cached_tokens"`
	} `json:"prompt_tokens_details"`
	CacheReadInputTokens int64 `json:"cache_read_input_tokens"`
}

func runEval(w io.Writer, cfg *config.Config, opts cliOptions) error {
	if opts.evalFile == "" {
		return fmt.Errorf("eval requires --file prompts.jsonl")
	}
	prompts, err := readEvalPrompts(opts.evalFile)
	if err != nil {
		return err
	}
	if len(prompts) == 0 {
		return fmt.Errorf("eval file %q has no prompts", opts.evalFile)
	}
	aliases := evalAliases(opts.evalAliases, cfg)
	if len(aliases) == 0 {
		return fmt.Errorf("no aliases configured or selected for eval")
	}
	baseURL := evalBaseURL(cfg, opts.evalBaseURL)
	client := &http.Client{Timeout: 180 * time.Second}
	report := evalReport{GeneratedAt: time.Now().UTC().Format(time.RFC3339), BaseURL: baseURL, Prompts: len(prompts)}
	for _, alias := range aliases {
		summary := runEvalAlias(client, baseURL, cfg.Server.APIKey, alias, prompts)
		report.Aliases = append(report.Aliases, summary)
	}
	if opts.evalOut != "" {
		data, err := json.MarshalIndent(report, "", "  ")
		if err != nil {
			return err
		}
		data = append(data, '\n')
		if err := os.WriteFile(opts.evalOut, data, 0o644); err != nil { // #nosec G304 G306 G703 -- operator-selected report path.
			return fmt.Errorf("write eval report %q: %w", opts.evalOut, err)
		}
	}
	if _, err := fmt.Fprintf(w, "eval: %d prompts × %d aliases -> %s\n", len(prompts), len(aliases), baseURL); err != nil {
		return err
	}
	for _, s := range report.Aliases {
		if _, err := fmt.Fprintf(w, "%-20s ok=%d/%d prompt=%d completion=%d cached=%d fresh=%d cost=%.4f ttft_p50=%dms ttft_p95=%dms dur_p50=%dms dur_p95=%dms\n",
			s.Alias, s.OK, s.Requests, s.PromptTokens, s.CompletionTokens, s.CachedPromptTokens, s.FreshPromptTokens,
			s.Cost, s.TTFTP50MS, s.TTFTP95MS, s.DurationP50MS, s.DurationP95MS); err != nil {
			return err
		}
	}
	return nil
}

func readEvalPrompts(path string) ([]evalPrompt, error) {
	f, err := os.Open(path) // #nosec G304 -- operator-selected prompts file.
	if err != nil {
		return nil, fmt.Errorf("open eval file %q: %w", path, err)
	}
	defer func() { _ = f.Close() }()
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	out := make([]evalPrompt, 0)
	lineNo := 0
	for scanner.Scan() {
		lineNo++
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "//") || strings.HasPrefix(line, "#") {
			continue
		}
		p := evalPrompt{raw: line}
		if strings.HasPrefix(line, "{") {
			var body map[string]any
			if err := json.Unmarshal([]byte(line), &body); err != nil {
				return nil, fmt.Errorf("eval file line %d: invalid JSON: %w", lineNo, err)
			}
			p.body = body
			p.parsed = true
		}
		out = append(out, p)
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read eval file: %w", err)
	}
	return out, nil
}

func evalAliases(raw string, cfg *config.Config) []string {
	if strings.TrimSpace(raw) != "" {
		parts := strings.Split(raw, ",")
		out := make([]string, 0, len(parts))
		for _, p := range parts {
			if name := strings.TrimSpace(p); name != "" {
				out = append(out, name)
			}
		}
		return out
	}
	if cfg != nil {
		if _, ok := cfg.Aliases["librewrap/auto"]; ok {
			return []string{"librewrap/auto"}
		}
		names := cfg.AliasNames()
		if len(names) > 0 {
			return []string{names[0]}
		}
	}
	return nil
}

func evalBaseURL(cfg *config.Config, override string) string {
	if strings.TrimSpace(override) != "" {
		return strings.TrimRight(strings.TrimSpace(override), "/")
	}
	host, port, err := net.SplitHostPort(cfg.Server.Listen)
	if err != nil {
		host, port = "127.0.0.1", "8080"
	}
	switch host {
	case "", "0.0.0.0", "::", "[::]":
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port) + "/v1"
}

func runEvalAlias(client *http.Client, baseURL, apiKey, alias string, prompts []evalPrompt) evalAliasSummary {
	out := evalAliasSummary{Alias: alias}
	var ttfts, durations []int64
	for _, p := range prompts {
		out.Requests++
		body := evalPromptBody(p, alias)
		raw, err := json.Marshal(body)
		if err != nil {
			out.Errors++
			continue
		}
		start := time.Now()
		req, err := http.NewRequest(http.MethodPost, baseURL+"/chat/completions", bytes.NewReader(raw))
		if err != nil {
			out.Errors++
			continue
		}
		req.Header.Set("Content-Type", "application/json")
		if apiKey != "" {
			req.Header.Set("Authorization", "Bearer "+apiKey)
		}
		resp, err := client.Do(req)
		if err != nil {
			out.Errors++
			continue
		}
		payload, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		duration := time.Since(start).Milliseconds()
		if resp.StatusCode != http.StatusOK {
			out.Errors++
			continue
		}
		out.OK++
		durations = append(durations, duration)
		if rawTTFT := resp.Header.Get("X-Librewrap-TTFT-Ms"); rawTTFT != "" {
			if ms, err := strconv.ParseInt(rawTTFT, 10, 64); err == nil && ms > 0 {
				ttfts = append(ttfts, ms)
			}
		}
		var envelope struct {
			Usage *evalUsage `json:"usage"`
		}
		_ = json.Unmarshal(payload, &envelope)
		var promptTokens, completionTokens, cached int64
		var cost float64
		if envelope.Usage != nil {
			promptTokens = envelope.Usage.PromptTokens
			completionTokens = envelope.Usage.CompletionTokens
			cached = envelope.Usage.CacheReadInputTokens
			if envelope.Usage.PromptDetails != nil && envelope.Usage.PromptDetails.CachedTokens > cached {
				cached = envelope.Usage.PromptDetails.CachedTokens
			}
			if envelope.Usage.Cost != nil {
				cost = *envelope.Usage.Cost
			}
		}
		if cost == 0 {
			if rawCost := resp.Header.Get("X-Librewrap-Cost"); rawCost != "" {
				if v, err := strconv.ParseFloat(rawCost, 64); err == nil {
					cost = v
				}
			}
		}
		out.PromptTokens += promptTokens
		out.CompletionTokens += completionTokens
		out.CachedPromptTokens += cached
		out.Cost += cost
	}
	if out.PromptTokens >= out.CachedPromptTokens {
		out.FreshPromptTokens = out.PromptTokens - out.CachedPromptTokens
	}
	out.TTFTP50MS = percentileInt64(ttfts, 0.50)
	out.TTFTP95MS = percentileInt64(ttfts, 0.95)
	out.DurationP50MS = percentileInt64(durations, 0.50)
	out.DurationP95MS = percentileInt64(durations, 0.95)
	return out
}

func evalPromptBody(p evalPrompt, alias string) map[string]any {
	if p.parsed && p.body != nil {
		body := make(map[string]any, len(p.body)+1)
		for k, v := range p.body {
			body[k] = v
		}
		body["model"] = alias
		return body
	}
	return map[string]any{
		"model": alias,
		"messages": []any{
			map[string]any{"role": "user", "content": p.raw},
		},
	}
}

func percentileInt64(vals []int64, p float64) int64 {
	if len(vals) == 0 {
		return 0
	}
	sorted := append([]int64(nil), vals...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	idx := int(float64(len(sorted)-1) * p)
	if idx < 0 {
		idx = 0
	}
	if idx >= len(sorted) {
		idx = len(sorted) - 1
	}
	return sorted[idx]
}
