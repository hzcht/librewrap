package proxy

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/hzcht/librewrap/internal/config"
)

// handleLadderChat runs an ordered free -> cheap tier ladder before the first
// client byte. Failures inside a tier stay inside that tier; escalation to the
// next (explicitly configured, budget-capped) tier happens only when the tier
// is unavailable, exhausted or cannot serve the request technically.
func (s *Server) handleLadderChat(st *serverState, w http.ResponseWriter, r *http.Request, req map[string]any, rawBody []byte, logger *slog.Logger, start time.Time, requestID, ladderName string, ladder *config.Alias, depth int) {
	stream, _ := req["stream"].(bool)
	filter := parseRouteHeaders(r)
	sessionKey, source := s.stickySessionKey(ladder, r, req)
	s.stats.recordStickySource(source)
	if source != "disabled" && source != "none" {
		if _, loaded := s.stickySources.LoadOrStore(ladderName, true); !loaded {
			logger.Info("sticky session key source", "request_id", requestID, "alias", ladderName, "source", source)
		}
	}
	tiers := s.orderedLadderTiers(st, ladderName, ladder, sessionKey, req)
	if len(tiers) == 0 {
		writeAPIError(w, http.StatusInternalServerError, "internal_error", "no_candidates", "ladder has no configured tiers")
		s.preflightFail(logger, start, requestID, ladderName, "no_candidates", http.StatusInternalServerError, candidate{}, 0)
		return
	}
	inputEstimate := estimateInputTokensFor(req, rawBody)
	deadline := time.Duration(st.cfg.Server.FailoverDeadlineSec) * time.Second
	totalAttempts := 0
	saw429 := false
	var lastFailure upstreamFailure
	var cooling cooldownStatus
	lastCapErr := ""
	escalated := false
	reason := ""
	for i, tierName := range tiers {
		remaining := deadline - time.Since(start)
		if remaining <= 0 {
			break
		}
		if i > 0 && ladder.EscalationMinReserveSec > 0 && remaining < time.Duration(ladder.EscalationMinReserveSec)*time.Second {
			break
		}
		ta := st.cfg.Aliases[tierName]
		if ta == nil || ta.Type == "ladder" {
			continue
		}
		if escalated {
			w.Header().Set("X-Librewrap-Escalated", "true")
			w.Header().Set("X-Librewrap-Escalation-Reason", reason)
		}
		w.Header().Set("X-Librewrap-Tier", tierLabel(ta))
		cands, cs, allCooling := s.selectCandidatesFiltered(st, ladderName, ta, sessionKey, req, filter)
		if allCooling || len(cands) == 0 {
			reason = "pool_exhausted"
			if allCooling {
				cooling = cs
				saw429 = saw429 || cs.saw429
				if cs.retryAfterSec > 0 {
					setNextResetHeader(w, cs.retryAfterSec)
				}
			}
			if filter.fallbackNone || i == len(tiers)-1 || !escalationAllowed(ladder, reason) {
				break
			}
			escalated = true
			continue
		}
		cands, capErr := filterByCapabilities(st.cfg, ta, cands, req, rawBody)
		if capErr != "" {
			if capErr == "context_length_exceeded" {
				reason = "context_gap"
			} else {
				reason = "capability_gap"
			}
			lastCapErr = capErr
			if filter.fallbackNone || i == len(tiers)-1 || !escalationAllowed(ladder, reason) {
				break
			}
			escalated = true
			continue
		}
		reserved := 0.0
		currBudget := ""
		if ta.Budget != "" || ta.BudgetGuardEnforced {
			resv := s.reserveBudget(st, w, ta, cands, inputEstimate, req, requestID)
			if resv.downgradeTo != "" {
				s.downgradeChat(st, w, r, req, rawBody, logger, start, requestID, tierName, resv.downgradeTo, depth)
				return
			}
			if !resv.ok {
				res := attemptResult{status: st.cfg.BudgetGuard.OnLimitExceeded.HTTPStatus, errorCode: "budget_exhausted", attempts: totalAttempts, written: true}
				s.finishChat(st, logger, start, requestID, chatPlan{aliasName: ladderName, alias: ladder, stream: stream}, res)
				return
			}
			reserved, currBudget = resv.reserved, resv.budget
		}
		res := s.attemptCandidatesOpt(st, r.Context(), w, req, ladderName, ta, cands, stream, reserved, start, requestID, logger, false)
		totalAttempts += res.attempts
		if res.success {
			pinAlias := ladder
			if escalated && !ladder.RestickAfterEscalation {
				copyAlias := *ladder
				copyAlias.Sticky.Enabled = false
				pinAlias = &copyAlias
			}
			plan := chatPlan{
				aliasName: ladderName, alias: pinAlias, stream: stream,
				sessionKey: sessionKey, req: req, reserved: reserved,
				budget: currBudget, inputEstimate: inputEstimate,
			}
			res.attempts = totalAttempts
			s.finishChat(st, logger, start, requestID, plan, res)
			return
		}
		if res.written {
			res.attempts = totalAttempts
			plan := chatPlan{
				aliasName: ladderName, alias: ladder, stream: stream,
				sessionKey: sessionKey, req: req, reserved: reserved,
				budget: currBudget, inputEstimate: inputEstimate,
			}
			s.finishChat(st, logger, start, requestID, plan, res)
			return
		}
		if reserved > 0 || currBudget != "" {
			s.commitChatBudget(chatPlan{budget: currBudget, reserved: reserved}, requestID, 0, logger)
		}
		reason = "candidates_exhausted"
		if res.status == http.StatusTooManyRequests {
			saw429 = true
			lastFailure.status = http.StatusTooManyRequests
			if res.retryAfter != "" {
				lastFailure.retryAfter = res.retryAfter
				if sec, err := strconv.Atoi(res.retryAfter); err == nil && sec > 0 {
					cooling.retryAfterSec = sec
					setNextResetHeader(w, sec)
				}
			}
		} else if res.status >= 500 || res.status == 0 {
			lastFailure.status = res.status
		}
		if filter.fallbackNone || i == len(tiers)-1 || !escalationAllowed(ladder, reason) {
			lastFailure.err = errors.New("all ladder tiers exhausted")
			break
		}
		escalated = true
	}
	// Determine the honest terminal response.
	if lastCapErr != "" && !saw429 && lastFailure.status == 0 && cooling.retryAfterSec == 0 {
		code := lastCapErr
		msg := fmt.Sprintf("model %q cannot serve this request: %s", ladderName, code)
		writeAPIError(w, http.StatusBadRequest, "invalid_request_error", code, msg)
		res := attemptResult{status: http.StatusBadRequest, errorCode: code, attempts: totalAttempts, written: true}
		s.finishChat(st, logger, start, requestID, chatPlan{aliasName: ladderName, alias: ladder, stream: stream}, res)
		return
	}
	res := exhaustedResult(ladderName, saw429 || cooling.saw429, lastFailure, totalAttempts)
	if cooling.retryAfterSec > 0 {
		res.retryAfter = strconv.Itoa(cooling.retryAfterSec)
		lastFailure.retryAfter = res.retryAfter
	}
	if res.retryAfter != "" {
		if sec, err := strconv.Atoi(res.retryAfter); err == nil && sec > 0 {
			w.Header().Set("Retry-After", res.retryAfter)
			setNextResetHeader(w, sec)
		}
	}
	msg := fmt.Sprintf("all tiers for %q are exhausted; retry after Retry-After or explicitly switch to a paid profile (no automatic fallback)", ladderName)
	errType := "upstream_error"
	if res.status == http.StatusTooManyRequests {
		errType = "rate_limit_exceeded"
	}
	writeAPIError(w, res.status, errType, res.errorCode, msg)
	res.written = true
	s.finishChat(st, logger, start, requestID, chatPlan{aliasName: ladderName, alias: ladder, stream: stream}, res)
}

func (s *Server) orderedLadderTiers(st *serverState, ladderName string, ladder *config.Alias, sessionKey string, req map[string]any) []string {
	tiers := append([]string{}, ladder.Tiers...)
	if sessionKey == "" || len(tiers) < 2 {
		return tiers
	}
	ref := s.pinnedRefFor(ladderName, sessionKey, req)
	if ref == "" {
		return tiers
	}
	parts := strings.SplitN(ref, "\x00", 2)
	if len(parts) != 2 {
		return tiers
	}
	for i, name := range tiers {
		ta := st.cfg.Aliases[name]
		if ta == nil {
			continue
		}
		if aliasContains(ta, parts[0], parts[1]) {
			if i > 0 {
				chosen := tiers[i]
				copy(tiers[1:i+1], tiers[0:i])
				tiers[0] = chosen
			}
			break
		}
	}
	return tiers
}

func aliasContains(a *config.Alias, provider, model string) bool {
	if a.Type == "direct" {
		return a.Provider == provider && a.Model == model
	}
	for _, e := range a.Pool {
		if e.Provider == provider && e.Model == model {
			return true
		}
	}
	return false
}

// escalationAllowed reports whether a ladder may move on for the given reason.
// An empty list uses the default reasons; client_error and budget_exhausted are
// never in the list (validation rejects them).
func escalationAllowed(ladder *config.Alias, reason string) bool {
	if len(ladder.EscalateOn) == 0 {
		switch reason {
		case "pool_exhausted", "candidates_exhausted", "capability_gap", "context_gap":
			return true
		}
		return false
	}
	for _, r := range ladder.EscalateOn {
		if r == reason {
			return true
		}
	}
	return false
}

func setNextResetHeader(w http.ResponseWriter, seconds int) {
	if seconds <= 0 {
		return
	}
	w.Header().Set("X-Librewrap-Next-Reset", time.Now().Add(time.Duration(seconds)*time.Second).UTC().Format(time.RFC3339))
}

// handleLadder is kept separate from handleChat so the regular single-alias
// path stays unchanged.
const maxDowngradeHops = 8

func (s *Server) dispatchChat(st *serverState, w http.ResponseWriter, r *http.Request, req map[string]any, rawBody []byte, logger *slog.Logger, start time.Time, requestID string) {
	modelName, _ := req["model"].(string)
	s.dispatchAlias(st, w, r, req, rawBody, logger, start, requestID, modelName, 0)
}

func (s *Server) dispatchAlias(st *serverState, w http.ResponseWriter, r *http.Request, req map[string]any, rawBody []byte, logger *slog.Logger, start time.Time, requestID, modelName string, depth int) {
	alias := st.cfg.Aliases[modelName]
	if alias == nil {
		writeAPIError(w, http.StatusNotFound, "invalid_request_error", "model_not_found", fmt.Sprintf("model %q is not configured", modelName))
		s.preflightFail(logger, start, requestID, modelName, "model_not_found", http.StatusNotFound, candidate{}, 0)
		return
	}
	if alias.Type == "ladder" {
		s.handleLadderChat(st, w, r, req, rawBody, logger, start, requestID, modelName, alias, depth)
		return
	}
	plan, downgradeTo, ok := s.planChat(st, w, r, req, rawBody, logger, start, requestID, modelName, alias)
	if downgradeTo != "" {
		s.downgradeChat(st, w, r, req, rawBody, logger, start, requestID, modelName, downgradeTo, depth)
		return
	}
	if !ok {
		return
	}
	res := s.attemptCandidates(st, r.Context(), w, req, plan.aliasName, plan.alias, plan.candidates, plan.stream, plan.reserved, start, requestID, logger)
	s.finishChat(st, logger, start, requestID, plan, res)
}

// downgradeChat routes a cap-exhausted alias to its configured cheaper alias.
// Depth is bounded so a misconfigured graph can never recurse forever; config
// validation also rejects cycles and upward targets.
func (s *Server) downgradeChat(st *serverState, w http.ResponseWriter, r *http.Request, req map[string]any, rawBody []byte, logger *slog.Logger, start time.Time, requestID, from, to string, depth int) {
	if depth >= maxDowngradeHops || st.cfg.Aliases[to] == nil {
		lim := st.cfg.BudgetGuard.OnLimitExceeded
		msg := fmt.Sprintf("Budget downgrade target %q is unavailable", to)
		if depth >= maxDowngradeHops {
			msg = "Budget downgrade depth exceeded"
		}
		writeAPIError(w, lim.HTTPStatus, lim.ErrorType, "budget_exhausted", msg)
		s.preflightFail(logger, start, requestID, from, "budget_exhausted", lim.HTTPStatus, candidate{}, 0)
		return
	}
	w.Header().Set("X-Librewrap-Downgraded-From", from)
	w.Header().Set("X-Librewrap-Downgraded-To", to)
	logger.Info("budget cap reached; downgrading", "op", "chat", "request_id", requestID, "from", from, "to", to)
	s.dispatchAlias(st, w, r, req, rawBody, logger, start, requestID, to, depth+1)
}
