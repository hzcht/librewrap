package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"sort"
	"time"

	"github.com/hzcht/librewrap/internal/config"
)

func serverStatsURL(cfg *config.Config) string {
	host, port, err := net.SplitHostPort(cfg.Server.Listen)
	if err != nil {
		return "http://127.0.0.1:18080/stats"
	}
	if host == "" || host == "0.0.0.0" || host == "::" || host == "[::]" {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port) + "/stats"
}

func fetchServerStats(cfg *config.Config) (map[string]any, error) {
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Get(serverStatsURL(cfg))
	if err != nil {
		return nil, fmt.Errorf("fetch /stats: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fetch /stats: HTTP %d", resp.StatusCode)
	}
	var out map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("decode /stats: %w", err)
	}
	return out, nil
}

func runQuotas(w io.Writer, cfg *config.Config) error {
	stats, err := fetchServerStats(cfg)
	if err != nil {
		return err
	}
	usage, _ := stats["provider_usage"].(map[string]any)
	if len(usage) == 0 {
		_, _ = fmt.Fprintln(w, "no provider quota data")
	}
	names := make([]string, 0, len(usage))
	for name := range usage {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		row, _ := usage[name].(map[string]any)
		_, _ = fmt.Fprintf(w, "%-18s minute=%v/%v day=%v/%v day_reset_sec=%v\n",
			name, intVal(row["requests_per_minute"]), intVal(row["max_requests_per_minute"]),
			intVal(row["requests_per_day"]), intVal(row["max_requests_per_day"]), intVal(row["day_resets_in_sec"]))
	}
	if cool, ok := stats["provider_cooldowns"].(map[string]any); ok {
		cnames := make([]string, 0, len(cool))
		for name := range cool {
			cnames = append(cnames, name)
		}
		sort.Strings(cnames)
		for _, name := range cnames {
			row, _ := cool[name].(map[string]any)
			_, _ = fmt.Fprintf(w, "cooldown %-12s reason=%v until=%v\n", name, row["reason"], row["cooling_until"])
		}
	}
	if named, ok := stats["named_budgets"].(map[string]any); ok && len(named) > 0 {
		bnames := make([]string, 0, len(named))
		for name := range named {
			bnames = append(bnames, name)
		}
		sort.Strings(bnames)
		warnAt := cfg.BudgetGuard.WarnRatio()
		for _, name := range bnames {
			row, _ := named[name].(map[string]any)
			suffix := ""
			if warnAt > 0 && budgetMapUsedRatio(row) >= warnAt {
				suffix = " WARN"
			}
			_, _ = fmt.Fprintf(w, "budget %-10s today=%.2f/%.2f month=%.2f/%.2f reserved=%.2f %s%s\n",
				name, floatVal(row["spent_today"]), floatVal(row["daily_limit"]),
				floatVal(row["spent_month"]), floatVal(row["monthly_limit"]),
				floatVal(row["reserved"]), fmt.Sprint(row["currency"]), suffix)
		}
		return nil
	}
	for name, b := range cfg.BudgetGuard.Budgets {
		if b == nil {
			continue
		}
		_, _ = fmt.Fprintf(w, "budget %-10s daily=%.2f monthly=%.2f day_boundary=%s\n", name, b.DailyLimit, b.MonthlyLimit, b.DayBoundary)
	}
	return nil
}

func floatVal(v any) float64 {
	if f, ok := v.(float64); ok {
		return f
	}
	return 0
}

func budgetMapUsedRatio(row map[string]any) float64 {
	reserved := floatVal(row["reserved"])
	ratio := 0.0
	if daily := floatVal(row["daily_limit"]); daily > 0 {
		if r := (floatVal(row["spent_today"]) + reserved) / daily; r > ratio {
			ratio = r
		}
	}
	if monthly := floatVal(row["monthly_limit"]); monthly > 0 {
		if r := (floatVal(row["spent_month"]) + reserved) / monthly; r > ratio {
			ratio = r
		}
	}
	return ratio
}

func intVal(v any) int {
	if f, ok := v.(float64); ok {
		return int(f)
	}
	return 0
}

func runSavings(w io.Writer, cfg *config.Config) error {
	stats, err := fetchServerStats(cfg)
	if err != nil {
		return err
	}
	minIn, minOut := 0.0, 0.0
	for _, p := range cfg.Providers {
		if p == nil {
			continue
		}
		for _, m := range p.Models {
			if m == nil || !m.Paid() {
				continue
			}
			if minIn == 0 || m.CostPer1MInput < minIn {
				minIn = m.CostPer1MInput
			}
			if minOut == 0 || m.CostPer1MOutput < minOut {
				minOut = m.CostPer1MOutput
			}
		}
	}
	aliases, _ := stats["aliases"].(map[string]any)
	names := make([]string, 0, len(aliases))
	for name := range aliases {
		names = append(names, name)
	}
	sort.Strings(names)
	var totalSaved float64
	for _, name := range names {
		row, _ := aliases[name].(map[string]any)
		if cost, _ := row["cost"].(float64); cost > 0 {
			continue
		}
		inTok := float64(intVal(row["prompt_tokens"]))
		outTok := float64(intVal(row["completion_tokens"]))
		saved := (inTok*minIn + outTok*minOut) / 1_000_000
		totalSaved += saved
		_, _ = fmt.Fprintf(w, "%-22s free_tokens_in=%.0f free_tokens_out=%.0f saved_%s=%.4f\n", name, inTok, outTok, cfg.BudgetGuard.Currency, saved)
	}
	_, _ = fmt.Fprintf(w, "total saved_%s=%.4f (reference: cheapest paid model)\n", cfg.BudgetGuard.Currency, totalSaved)
	return nil
}

func runEstimateWithOptions(w io.Writer, cfg *config.Config, file, aliasName string, allTiers bool) error {
	var body []byte
	var err error
	if file == "" {
		return fmt.Errorf("estimate requires --file request.json")
	}
	body, err = os.ReadFile(file) // #nosec G304 -- operator-selected request file.
	if err != nil {
		return fmt.Errorf("read request file: %w", err)
	}
	body = bytes.TrimPrefix(body, []byte{0xEF, 0xBB, 0xBF}) // tolerate Windows UTF-8 BOM
	var req map[string]any
	if err := json.Unmarshal(body, &req); err != nil {
		return fmt.Errorf("parse request file: %w", err)
	}
	inputTokens := len(body)/4 + 1
	explicitOut := 0
	for _, k := range []string{"max_completion_tokens", "max_tokens"} {
		if f, ok := req[k].(float64); ok && f > 0 {
			explicitOut = int(f)
			break
		}
	}
	names := cfg.AliasNames()
	if aliasName != "" && !allTiers {
		names = []string{aliasName}
	}
	for _, name := range names {
		a := cfg.Aliases[name]
		if a == nil {
			return fmt.Errorf("unknown alias %q", name)
		}
		_, _ = fmt.Fprintf(w, "%s:\n", name)
		estimateAlias(w, cfg, a, 0, inputTokens, explicitOut)
	}
	return nil
}

func estimateAlias(w io.Writer, cfg *config.Config, a *config.Alias, depth, inputTokens, explicitOut int) {
	if a.Type == "ladder" {
		for _, tier := range a.Tiers {
			if ta := cfg.Aliases[tier]; ta != nil {
				_, _ = fmt.Fprintf(w, "%s[tier %s]\n", indent(depth+1), tier)
				estimateAlias(w, cfg, ta, depth+1, inputTokens, explicitOut)
			}
		}
		return
	}
	type cand struct{ p, m string }
	var list []cand
	if a.Type == "direct" {
		list = append(list, cand{a.Provider, a.Model})
	} else {
		for _, e := range a.Pool {
			list = append(list, cand{e.Provider, e.Model})
		}
	}
	for _, c := range list {
		p := cfg.Providers[c.p]
		if p == nil {
			continue
		}
		m := p.Models[c.m]
		if m == nil {
			continue
		}
		out := explicitOut
		if out <= 0 {
			out = cfg.BudgetGuard.AssumedMaxOutputTokens
			if a.ReserveMaxOutputTokens > 0 && a.ReserveMaxOutputTokens < out {
				out = a.ReserveMaxOutputTokens
			}
			if m.MaxOutputTokens > 0 && m.MaxOutputTokens < out {
				out = m.MaxOutputTokens
			}
		}
		cost := (float64(inputTokens)*m.CostPer1MInput + float64(out)*m.CostPer1MOutput) / 1_000_000
		_, _ = fmt.Fprintf(w, "%s%s/%s max_output=%d cost=%.4f %s\n", indent(depth+1), c.p, c.m, out, cost, cfg.BudgetGuard.Currency)
	}
}

func indent(n int) string {
	out := ""
	for i := 0; i < n; i++ {
		out += "  "
	}
	return out
}
