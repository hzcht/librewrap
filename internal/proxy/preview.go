package proxy

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/hzcht/librewrap/internal/budget"
	"github.com/hzcht/librewrap/internal/config"
)

// RouteCandidate describes one candidate in a routing preview.
type RouteCandidate struct {
	Provider  string  `json:"provider"`
	Model     string  `json:"model"`
	Estimate  float64 `json:"estimate"`
	MaxOutput int     `json:"max_output_tokens"`
}

// RouteTier describes the preview for one pool/direct tier of an alias.
type RouteTier struct {
	Name              string           `json:"name"`
	Kind              string           `json:"kind"`
	Status            string           `json:"status"`
	Reason            string           `json:"reason,omitempty"`
	CapabilityError   string           `json:"capability_error,omitempty"`
	Budget            string           `json:"budget,omitempty"`
	ReserveEstimate   float64          `json:"reserve_estimate,omitempty"`
	BudgetRemaining   float64          `json:"budget_remaining,omitempty"`
	BudgetLimited     bool             `json:"budget_limited,omitempty"`
	ColdPrefixPenalty float64          `json:"cold_prefix_penalty,omitempty"`
	RetryAfterSec     int              `json:"retry_after_sec,omitempty"`
	Candidates        []RouteCandidate `json:"candidates,omitempty"`
	Selected          *RouteCandidate  `json:"selected,omitempty"`
}

// RoutePreview is a read-only simulation of candidate selection, capability
// filtering and budget checks for one request. It never calls upstreams or
// mutates budget, cooldown, rotation or sticky state.
type RoutePreview struct {
	Alias        string          `json:"alias"`
	Kind         string          `json:"kind"`
	Status       string          `json:"status"`
	ErrorCode    string          `json:"error_code,omitempty"`
	Message      string          `json:"message,omitempty"`
	StickySource string          `json:"sticky_source,omitempty"`
	SelectedTier string          `json:"selected_tier,omitempty"`
	Selected     *RouteCandidate `json:"selected,omitempty"`
	Tiers        []RouteTier     `json:"tiers"`
}

// PreviewRoute simulates how a chat request would be routed without network
// calls or state changes.
func (s *Server) PreviewRoute(req map[string]any, rawBody []byte) RoutePreview {
	modelName, _ := req["model"].(string)
	st := s.currentState()
	preview := RoutePreview{Alias: modelName, Tiers: []RouteTier{}}
	if modelName == "" {
		preview.Status = "error"
		preview.ErrorCode = "model_not_found"
		preview.Message = "request has no model"
		return preview
	}
	alias := st.cfg.Aliases[modelName]
	if alias == nil {
		preview.Status = "error"
		preview.ErrorCode = "model_not_found"
		preview.Message = fmt.Sprintf("model %q is not configured", modelName)
		return preview
	}
	preview.Kind = tierLabel(alias)
	r := &http.Request{Header: http.Header{}, RemoteAddr: "127.0.0.1:0"}
	sessionKey, source := s.stickySessionKey(alias, r, req)
	preview.StickySource = source

	if alias.Type != "ladder" {
		tier := s.previewTier(st, modelName, alias, sessionKey, req, rawBody)
		preview.Tiers = append(preview.Tiers, tier)
		preview.Status = tier.Status
		preview.ErrorCode = tier.Reason
		if tier.CapabilityError != "" {
			preview.ErrorCode = tier.CapabilityError
		}
		preview.Message = tier.Status
		preview.Selected = tier.Selected
		return preview
	}

	tiers := s.orderedLadderTiers(st, modelName, alias, sessionKey, req)
	for i, tierName := range tiers {
		ta := st.cfg.Aliases[tierName]
		if ta == nil || ta.Type == "ladder" {
			continue
		}
		tier := s.previewTier(st, modelName, ta, sessionKey, req, rawBody)
		tier.Name = tierName
		preview.Tiers = append(preview.Tiers, tier)
		if tier.Status == "ok" {
			preview.Status = "ok"
			preview.SelectedTier = tierName
			preview.Selected = tier.Selected
			return preview
		}
		if tier.Status == "budget_exhausted" || tier.Status == "error" {
			preview.Status = tier.Status
			preview.ErrorCode = tier.Reason
			if tier.CapabilityError != "" {
				preview.ErrorCode = tier.CapabilityError
			}
			preview.Message = tier.Status
			return preview
		}
		reason := tier.Reason
		if tier.Status == "capability" {
			if tier.CapabilityError == "context_length_exceeded" {
				reason = "context_gap"
			} else {
				reason = "capability_gap"
			}
		}
		if i == len(tiers)-1 || !escalationAllowed(alias, reason) {
			preview.Status = tier.Status
			preview.ErrorCode = tier.Reason
			if tier.CapabilityError != "" {
				preview.ErrorCode = tier.CapabilityError
			}
			preview.Message = "ladder stopped at tier " + tierName
			return preview
		}
	}
	preview.Status = "unavailable"
	preview.ErrorCode = "free_pool_exhausted"
	preview.Message = "no ladder tier could serve the request"
	return preview
}

func (s *Server) previewTier(st *serverState, aliasName string, alias *config.Alias, sessionKey string, req map[string]any, rawBody []byte) RouteTier {
	out := RouteTier{Kind: tierLabel(alias), Budget: alias.Budget}
	cands, cooling, allCooling := s.selectCandidatesMode(st, aliasName, alias, sessionKey, req, false)
	if len(cands) == 0 || allCooling {
		out.Status = "exhausted"
		out.Reason = "pool_exhausted"
		out.RetryAfterSec = cooling.retryAfterSec
		return out
	}
	filtered, capErr := filterByCapabilities(st.cfg, alias, cands, req, rawBody)
	if capErr != "" {
		out.Status = "capability"
		out.Reason = capErr
		out.CapabilityError = capErr
		return out
	}
	inputEstimate := estimateInputTokensFor(req, rawBody)
	assumedOut := st.cfg.BudgetGuard.AssumedMaxOutputTokens
	for _, c := range filtered {
		prov := st.cfg.Providers[c.provider]
		if prov == nil {
			continue
		}
		mdl := prov.Models[c.model]
		if mdl == nil {
			continue
		}
		outCandidates := requestMaxOutputTokens(req, reserveOutputCap(mdl, alias, assumedOut))
		out.Candidates = append(out.Candidates, RouteCandidate{
			Provider: c.provider, Model: c.model,
			Estimate: costOf(mdl, inputEstimate, outCandidates), MaxOutput: outCandidates,
		})
	}
	allowed, remaining, limited, est, err := s.previewBudget(st, alias, filtered, inputEstimate, req)
	if err != nil {
		out.Status = "error"
		out.Reason = "budget_error"
		out.CapabilityError = err.Error()
		return out
	}
	out.ReserveEstimate = est
	out.BudgetRemaining = remaining
	out.BudgetLimited = limited
	if !allowed {
		out.Status = "budget_exhausted"
		out.Reason = "budget_exhausted"
		return out
	}
	out.Status = "ok"
	if len(out.Candidates) > 0 {
		selected := out.Candidates[0]
		out.Selected = &selected
		out.ColdPrefixPenalty = coldPrefixPenalty(st.cfg, selected.Provider, selected.Model, inputEstimate)
	}
	return out
}

// coldPrefixPenalty is the maximum input-price discount forgone when a route
// starts with a cold provider cache (full input price minus cached-input price).
// It is zero unless the model configures a discounted cached input price.
func coldPrefixPenalty(cfg *config.Config, provider, model string, inputTokens int) float64 {
	if cfg == nil || inputTokens <= 0 {
		return 0
	}
	prov := cfg.Providers[provider]
	if prov == nil {
		return 0
	}
	mdl := prov.Models[model]
	if mdl == nil || mdl.CostPer1MCachedInput <= 0 || mdl.CostPer1MCachedInput >= mdl.CostPer1MInput {
		return 0
	}
	return float64(inputTokens) * (mdl.CostPer1MInput - mdl.CostPer1MCachedInput) / 1_000_000
}

func (s *Server) previewBudget(st *serverState, alias *config.Alias, cands []candidate, inputEstimate int, req map[string]any) (allowed bool, remaining float64, limited bool, est float64, err error) {
	if alias.Budget == "" && !alias.BudgetGuardEnforced {
		return true, 0, false, 0, nil
	}
	if s.guard == nil {
		return false, 0, false, 0, errors.New("budget guard is not configured")
	}
	est = reserveEstimate(st, alias, cands, inputEstimate, req)
	if est <= 0 {
		est = 0
	}
	if alias.Budget != "" {
		bcfg := st.cfg.BudgetGuard.Budgets[alias.Budget]
		if bcfg == nil {
			return false, 0, false, est, fmt.Errorf("unknown named budget %q", alias.Budget)
		}
		status, ok := s.guard.NamedStatus(alias.Budget)
		if !ok {
			return false, 0, false, est, fmt.Errorf("unknown named budget %q", alias.Budget)
		}
		allowed, remaining, limited = budgetAllows(status, est, bcfg.HardStopEnabled() && bcfg.OnCapMode() != config.BudgetOnCapWarn)
		return allowed, remaining, limited, est, nil
	}
	status := s.guard.Status()
	allowed, remaining, limited = budgetAllows(status, est, true)
	return allowed, remaining, limited, est, nil
}

func budgetAllows(st budget.Status, est float64, hardStop bool) (allowed bool, remaining float64, limited bool) {
	const epsilon = 1e-9
	allowed = true
	have := false
	check := func(limit, spent float64) {
		if limit <= 0 {
			return
		}
		used := spent + st.Reserved
		rem := limit - used
		if !have || rem < remaining {
			remaining = rem
		}
		have = true
		if hardStop && est > 0 && used+est > limit+epsilon {
			allowed = false
		}
	}
	check(st.DailyLimit, st.SpentToday)
	check(st.MonthlyLimit, st.SpentMonth)
	if !have {
		return true, 0, false
	}
	if remaining < 0 {
		remaining = 0
	}
	return allowed, remaining, true
}
