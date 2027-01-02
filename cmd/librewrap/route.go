package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"

	"github.com/hzcht/librewrap/internal/budget"
	"github.com/hzcht/librewrap/internal/config"
	"github.com/hzcht/librewrap/internal/proxy"
)

func runRoute(w io.Writer, cfg *config.Config, guard *budget.Guard, file string, asJSON bool) error {
	if file == "" {
		return fmt.Errorf("route requires --file request.json")
	}
	body, err := os.ReadFile(file) // #nosec G304 -- operator-selected request file.
	if err != nil {
		return fmt.Errorf("read request file: %w", err)
	}
	body = bytes.TrimPrefix(body, []byte{0xEF, 0xBB, 0xBF})
	var req map[string]any
	if err := json.Unmarshal(body, &req); err != nil {
		return fmt.Errorf("parse request file: %w", err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	preview := proxy.New(cfg, guard, logger).PreviewRoute(req, body)
	if asJSON {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(preview)
	}
	if _, err := fmt.Fprintf(w, "%s (%s): %s\n", preview.Alias, preview.Kind, preview.Status); err != nil {
		return err
	}
	if preview.ErrorCode != "" {
		if _, err := fmt.Fprintf(w, "  error: %s\n", preview.ErrorCode); err != nil {
			return err
		}
	}
	if preview.StickySource != "" && preview.StickySource != "disabled" && preview.StickySource != "none" {
		if _, err := fmt.Fprintf(w, "  sticky source: %s\n", preview.StickySource); err != nil {
			return err
		}
	}
	for _, tier := range preview.Tiers {
		name := tier.Name
		if name == "" {
			name = preview.Alias
		}
		if _, err := fmt.Fprintf(w, "  tier %s [%s] -> %s", name, tier.Kind, tier.Status); err != nil {
			return err
		}
		if tier.Reason != "" {
			if _, err := fmt.Fprintf(w, " (%s)", tier.Reason); err != nil {
				return err
			}
		}
		if tier.Budget != "" {
			if _, err := fmt.Fprintf(w, " budget=%s reserve=%.4f remaining=%.4f %s",
				tier.Budget, tier.ReserveEstimate, tier.BudgetRemaining, cfg.BudgetGuard.Currency); err != nil {
				return err
			}
		}
		if tier.ColdPrefixPenalty > 0 {
			if _, err := fmt.Fprintf(w, " cold_prefix_penalty=%.4f %s", tier.ColdPrefixPenalty, cfg.BudgetGuard.Currency); err != nil {
				return err
			}
		}
		if _, err := fmt.Fprintln(w); err != nil {
			return err
		}
		for _, c := range tier.Candidates {
			mark := " "
			if tier.Selected != nil && tier.Selected.Provider == c.Provider && tier.Selected.Model == c.Model {
				mark = "*"
			}
			if _, err := fmt.Fprintf(w, "    %s %s/%s reserve=%.4f max_output=%d\n",
				mark, c.Provider, c.Model, c.Estimate, c.MaxOutput); err != nil {
				return err
			}
		}
	}
	if preview.Selected != nil {
		if _, err := fmt.Fprintf(w, "selected: %s/%s", preview.Selected.Provider, preview.Selected.Model); err != nil {
			return err
		}
		if preview.SelectedTier != "" {
			if _, err := fmt.Fprintf(w, " via tier %s", preview.SelectedTier); err != nil {
				return err
			}
		}
		if _, err := fmt.Fprintf(w, " reserve=%.4f %s\n", preview.Selected.Estimate, cfg.BudgetGuard.Currency); err != nil {
			return err
		}
	}
	return nil
}
