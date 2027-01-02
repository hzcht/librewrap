package proxy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/hzcht/librewrap/internal/config"
)

type chatPlan struct {
	aliasName     string
	alias         *config.Alias
	stream        bool
	sessionKey    string
	candidates    []candidate
	inputEstimate int
	maxOutput     int
	reserved      float64
	budget        string
	req           map[string]any
}

type requestLog struct {
	requestID          string
	alias              string
	stream             bool
	attempts           int
	chosen             candidate
	promptTokens       *int
	completionTokens   *int
	cachedPromptTokens int64
	cost               float64
	status             int
	errorCode          string
	ttftMS             int64
	badToolJSON        int
	badToolDelta       int
	route              string
	streamBreak        bool
	streamBreakCause   string
	lastErrorClass     string
	lastUpstreamStatus int
}

func (s *Server) handleChat(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	requestID := w.Header().Get("X-Request-ID")
	if requestID == "" {
		requestID = newRequestID()
		w.Header().Set("X-Request-ID", requestID)
	}
	setLibrewrapHeaders(w, candidate{}, 0, 0)
	st := s.currentState()
	logger := s.log.With("op", "chat")
	rawBody, req, ok := decodeChatRequest(w, r, logger, start, requestID, s)
	if !ok {
		return
	}
	s.dispatchChat(st, w, r, req, rawBody, logger, start, requestID)
}

// preflightFail logs and records every early chat exit so no rejection is silent.
func (s *Server) preflightFail(logger *slog.Logger, start time.Time, requestID, aliasName, errorCode string, status int, chosen candidate, attempts int) {
	s.stats.recordRequestDetail(aliasName, attempts, false, status, errorCode, 0, 0, 0, 0, 0)
	route := ""
	if chosen.provider != "" {
		route = routeLabel(s.currentCfg().ProxyFor(s.currentCfg().Providers[chosen.provider]))
	}
	s.stats.recordRecent(recentRequest{
		TS: time.Now().UTC().Format(time.RFC3339), RequestID: requestID,
		Alias: aliasName, Provider: chosen.provider, Model: chosen.model,
		Attempts: attempts, Status: status, ErrorCode: errorCode,
		DurationMS: time.Since(start).Milliseconds(), Route: route,
	})
	s.logRequest(s.currentState(), logger, start, requestLog{
		requestID: requestID, alias: aliasName, attempts: attempts,
		status: status, errorCode: errorCode, route: route,
	})
}

func decodeChatRequest(w http.ResponseWriter, r *http.Request, logger *slog.Logger, start time.Time, requestID string, s *Server) ([]byte, map[string]any, bool) {
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
	rawBody, err := io.ReadAll(r.Body)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_body", "failed to read request body")
		s.preflightFail(logger, start, requestID, "", "invalid_body", http.StatusBadRequest, candidate{}, 0)
		return nil, nil, false
	}
	var req map[string]any
	dec := json.NewDecoder(bytes.NewReader(rawBody))
	dec.UseNumber()
	if err := dec.Decode(&req); err != nil || req == nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_json", "request body must be a JSON object")
		s.preflightFail(logger, start, requestID, "", "invalid_json", http.StatusBadRequest, candidate{}, 0)
		return nil, nil, false
	}
	return rawBody, req, true
}

func (s *Server) planChat(st *serverState, w http.ResponseWriter, r *http.Request, req map[string]any, rawBody []byte, logger *slog.Logger, start time.Time, requestID, modelName string, alias *config.Alias) (chatPlan, string, bool) {
	stream, _ := req["stream"].(bool)
	sessionKey, source := s.stickySessionKey(alias, r, req)
	s.stats.recordStickySource(source)
	if source != "disabled" && source != "none" {
		if _, loaded := s.stickySources.LoadOrStore(modelName, true); !loaded {
			logger.Info("sticky session key source", "request_id", requestID, "alias", modelName, "source", source)
		}
	}
	filter := parseRouteHeaders(r)
	cands, cooling, allCooling := s.selectCandidatesFiltered(st, modelName, alias, sessionKey, req, filter)
	if allCooling {
		fail := upstreamFailure{status: http.StatusBadGateway}
		if cooling.saw429 {
			fail.status = http.StatusTooManyRequests
		}
		if cooling.retryAfterSec > 0 {
			fail.retryAfter = strconv.Itoa(cooling.retryAfterSec)
			setNextResetHeader(w, cooling.retryAfterSec)
		}
		res := writeExhausted(w, modelName, cooling.saw429, fail, 0)
		s.preflightFail(logger, start, requestID, modelName, res.errorCode, res.status, candidate{}, 0)
		return chatPlan{}, "", false
	}
	if len(cands) == 0 {
		if !filter.empty() {
			writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "provider_filtered_out",
				fmt.Sprintf("provider filter excluded all candidates for %q", modelName))
			s.preflightFail(logger, start, requestID, modelName, "provider_filtered_out", http.StatusBadRequest, candidate{}, 0)
			return chatPlan{}, "", false
		}
		writeAPIError(w, http.StatusInternalServerError, "internal_error", "no_candidates", "no upstream candidates configured")
		s.preflightFail(logger, start, requestID, modelName, "no_candidates", http.StatusInternalServerError, candidate{}, 0)
		return chatPlan{}, "", false
	}
	cands, capErr := filterByCapabilities(st.cfg, alias, cands, req, rawBody)
	if capErr != "" {
		msg := fmt.Sprintf("model %q cannot serve this request: %s", modelName, capErr)
		writeAPIError(w, http.StatusBadRequest, "invalid_request_error", capErr, msg)
		s.preflightFail(logger, start, requestID, modelName, capErr, http.StatusBadRequest, candidate{}, 0)
		return chatPlan{}, "", false
	}
	w.Header().Set("X-Librewrap-Tier", tierLabel(alias))
	plan := chatPlan{
		aliasName:     modelName,
		alias:         alias,
		stream:        stream,
		sessionKey:    sessionKey,
		candidates:    cands,
		inputEstimate: estimateInputTokensFor(req, rawBody),
		maxOutput:     requestMaxOutputTokens(req, st.cfg.BudgetGuard.AssumedMaxOutputTokens),
	}
	res := s.reserveBudget(st, w, alias, cands, plan.inputEstimate, req, requestID)
	if res.downgradeTo != "" {
		return chatPlan{}, res.downgradeTo, false
	}
	if !res.ok {
		lim := st.cfg.BudgetGuard.OnLimitExceeded
		code := "payment_required"
		if alias.Budget != "" {
			code = "budget_exhausted"
		}
		s.preflightFail(logger, start, requestID, modelName, code, lim.HTTPStatus, candidate{}, 0)
		return chatPlan{}, "", false
	}
	plan.reserved = res.reserved
	plan.budget = res.budget
	plan.req = req
	return plan, "", true
}

type reserveResult struct {
	reserved    float64
	budget      string
	ok          bool
	downgradeTo string
}

func (s *Server) reserveBudget(st *serverState, w http.ResponseWriter, alias *config.Alias, cands []candidate, inputEstimate int, req map[string]any, requestID string) reserveResult {
	if alias.Budget != "" {
		est := reserveEstimate(st, alias, cands, inputEstimate, req)
		if est <= 0 {
			return reserveResult{budget: alias.Budget, ok: true}
		}
		bcfg := st.cfg.BudgetGuard.Budgets[alias.Budget]
		onCap := config.BudgetOnCapBlock
		downgradeTo := ""
		if bcfg != nil {
			onCap = bcfg.OnCapMode()
			downgradeTo = bcfg.DowngradeTo
		}
		ok, err := s.guard.ReserveNamed(alias.Budget, requestID, est)
		if err != nil {
			s.log.Error("budget reserve failed", "op", "chat", "request_id", requestID, "budget", alias.Budget, "err", err)
		}
		s.setBudgetWarningHeader(w, alias.Budget)
		if !ok {
			if err == nil {
				switch onCap {
				case config.BudgetOnCapWarn:
					s.setBudgetOverflowWarning(w, alias.Budget)
					return reserveResult{budget: alias.Budget, ok: true}
				case config.BudgetOnCapDowngrade:
					if downgradeTo != "" {
						return reserveResult{budget: alias.Budget, downgradeTo: downgradeTo}
					}
				}
			}
			s.writeNamedBudgetDenied(w, st, alias.Budget, est)
			return reserveResult{budget: alias.Budget}
		}
		if onCap == config.BudgetOnCapWarn {
			if rem, limited := s.guard.RemainingNamed(alias.Budget); limited && rem <= 0 {
				s.setBudgetOverflowWarning(w, alias.Budget)
			}
		}
		if rem, limited := s.guard.RemainingNamed(alias.Budget); limited {
			w.Header().Set("X-Librewrap-Budget-Remaining", strconv.FormatFloat(rem, 'f', 2, 64))
		}
		return reserveResult{reserved: est, budget: alias.Budget, ok: true}
	}
	if !alias.BudgetGuardEnforced {
		return reserveResult{ok: true}
	}
	est := reserveEstimate(st, alias, cands, inputEstimate, req)
	if est <= 0 {
		return reserveResult{ok: true}
	}
	allowed := s.guard.Reserve(est)
	s.setBudgetWarningHeader(w, "")
	if !allowed {
		lim := st.cfg.BudgetGuard.OnLimitExceeded
		writeAPIError(w, lim.HTTPStatus, lim.ErrorType, "payment_required", lim.Message)
		return reserveResult{}
	}
	return reserveResult{reserved: est, ok: true}
}

func (s *Server) writeNamedBudgetDenied(w http.ResponseWriter, st *serverState, budgetName string, estimate float64) {
	lim := st.cfg.BudgetGuard.OnLimitExceeded
	msg := fmt.Sprintf("Budget %q: daily/monthly limit reached. Switch to a lower tier or wait for reset.", budgetName)
	if lim.Message != "" && !strings.Contains(lim.Message, "Budget Guard") {
		msg = lim.Message
	}
	if status, ok := s.guard.NamedStatus(budgetName); ok {
		msg += fmt.Sprintf(" spent %.2f/%.2f daily, %.2f/%.2f monthly %s",
			status.SpentToday, status.DailyLimit, status.SpentMonth, status.MonthlyLimit, status.Currency)
	}
	if reset, ok := s.guard.ResetAfterNamed(budgetName, estimate); ok && reset > 0 {
		sec := int(math.Ceil(reset.Seconds()))
		if sec < 1 {
			sec = 1
		}
		w.Header().Set("Retry-After", strconv.Itoa(sec))
		setNextResetHeader(w, sec)
		msg += fmt.Sprintf("; resets at %s", time.Now().Add(reset).Format(time.RFC3339))
	}
	writeAPIError(w, lim.HTTPStatus, lim.ErrorType, "budget_exhausted", msg)
}

func reserveEstimate(st *serverState, alias *config.Alias, cands []candidate, inputEstimate int, req map[string]any) float64 {
	assumed := st.cfg.BudgetGuard.AssumedMaxOutputTokens
	var best float64
	for _, c := range cands {
		prov := st.cfg.Providers[c.provider]
		if prov == nil {
			continue
		}
		mdl := prov.Models[c.model]
		if mdl == nil {
			continue
		}
		out := requestMaxOutputTokens(req, reserveOutputCap(mdl, alias, assumed))
		if est := costOf(mdl, inputEstimate, out); est > best {
			best = est
		}
	}
	return best
}

func reserveOutputCap(mdl *config.Model, alias *config.Alias, assumed int) int {
	cap := assumed
	if alias != nil && alias.ReserveMaxOutputTokens > 0 && alias.ReserveMaxOutputTokens < cap {
		cap = alias.ReserveMaxOutputTokens
	}
	if mdl != nil && mdl.MaxOutputTokens > 0 && mdl.MaxOutputTokens < cap {
		cap = mdl.MaxOutputTokens
	}
	return cap
}

func tierLabel(alias *config.Alias) string {
	if alias == nil {
		return "unknown"
	}
	if alias.Budget != "" {
		return alias.Budget
	}
	switch alias.Type {
	case "ladder":
		return "auto"
	case "direct":
		if p := alias.Provider; p != "" {
			return "direct"
		}
		return "direct"
	default:
		return "free"
	}
}

func (s *Server) finishChat(st *serverState, logger *slog.Logger, start time.Time, requestID string, plan chatPlan, res attemptResult) {
	if !res.success {
		s.commitChatBudget(plan, requestID, 0, logger)
		s.recordOutcome(st, start, requestID, plan, res, 0, 0, 0)
		s.logRequest(st, logger, start, requestLog{
			requestID: requestID, alias: plan.aliasName, stream: plan.stream,
			attempts: res.attempts, status: res.status, errorCode: res.errorCode,
			ttftMS: res.ttftMS, route: res.route, lastErrorClass: res.lastErrorClass,
			lastUpstreamStatus: res.lastUpstreamStatus,
		})
		return
	}
	prov := st.cfg.Providers[res.chosen.provider]
	mdl := prov.Models[res.chosen.model]
	promptToks, completionToks := resolveTokens(res, plan.inputEstimate)
	actual := actualCost(prov, res, mdl, promptToks, completionToks)
	s.commitChatBudget(plan, requestID, actual, logger)
	s.recordOutcome(st, start, requestID, plan, res, promptToks, completionToks, actual)
	cachedToks := res.usage.cachedPromptTokens()
	if res.streamBreakCause == "client_cancel" {
		s.stats.recordCancelledCost(plan.aliasName, res.chosen.provider, actual)
	}
	s.stats.recordProviderUsage(res.chosen.provider, promptToks, completionToks, actual)
	s.stats.recordKeyUsage(res.chosen.provider, res.keyIdx, promptToks, completionToks, actual)
	s.stats.recordProviderTTFT(res.chosen.provider, res.ttftMS)
	s.stats.recordCachedTokens(plan.aliasName, res.chosen.provider, cachedToks)

	if plan.alias.Type == "pool" && mdl != nil && !mdl.Paid() && res.usage != nil && res.usage.Cost != nil && *res.usage.Cost > 0 {
		amount := *res.usage.Cost
		s.stats.recordUnexpectedCost(plan.aliasName, res.chosen.provider, amount)
		logger.Warn("unexpected cost on zero-cost pool model", "request_id", requestID,
			"provider", res.chosen.provider, "model", res.chosen.model, "reported_cost", amount)
		if st.cfg.PoolHealth.ShouldEjectOnPaidUsage() {
			if h := s.getHealth(); h != nil {
				h.fail(res.chosen, http.StatusPaymentRequired, "")
				s.markStateDirty()
			}
		}
	}
	if res.badToolCalls > 0 {
		s.stats.recordBadToolJSON(plan.aliasName, res.chosen.provider, res.badToolCalls)
	}
	if res.badToolDeltas > 0 {
		s.stats.recordBadToolDelta(plan.aliasName, res.chosen.provider, res.badToolDeltas)
		logger.Warn("streamed tool call delta missing id or name",
			"request_id", requestID, "alias", plan.aliasName,
			"provider", res.chosen.provider, "model", res.chosen.model,
			"bad_tool_delta", res.badToolDeltas)
	}
	if res.quota {
		s.stats.recordQuotaExhausted(res.chosen.provider)
	}
	if plan.alias.Sticky.Enabled && plan.alias.Sticky.Mode != "rendezvous" && plan.sessionKey != "" {
		s.pinWithLineage(plan.aliasName, plan.sessionKey, res.chosen.provider, res.chosen.model,
			time.Duration(plan.alias.Sticky.TTLSec)*time.Second, plan.req)
	}
	s.logRequest(st, logger, start, requestLog{
		requestID: requestID, alias: plan.aliasName, stream: plan.stream,
		attempts: res.attempts, chosen: res.chosen,
		promptTokens: &promptToks, completionTokens: &completionToks, cachedPromptTokens: int64(cachedToks), cost: actual, status: res.status,
		ttftMS: res.ttftMS, badToolJSON: res.badToolCalls, badToolDelta: res.badToolDeltas, route: res.route,
		streamBreak: res.streamBreak, streamBreakCause: res.streamBreakCause,
		lastErrorClass: res.lastErrorClass, lastUpstreamStatus: res.lastUpstreamStatus,
	})
}

func (s *Server) recordOutcome(st *serverState, start time.Time, requestID string, plan chatPlan, res attemptResult, promptToks, completionToks int, cost float64) {
	s.stats.recordRequestDetail(plan.aliasName, res.attempts, res.success, res.status, res.errorCode,
		promptToks, completionToks, cost, res.ttftMS, 0)
	cached := int64(res.usage.cachedPromptTokens())
	fresh := int64(promptToks) - cached
	if fresh < 0 {
		fresh = 0
	}
	s.stats.recordRecent(recentRequest{
		TS: time.Now().UTC().Format(time.RFC3339), RequestID: requestID,
		Alias: plan.aliasName, Provider: res.chosen.provider, Model: res.chosen.model,
		Attempts: res.attempts, Status: res.status, ErrorCode: res.errorCode,
		TTFTMS: res.ttftMS, DurationMS: time.Since(start).Milliseconds(),
		PromptTokens: int64(promptToks), CompletionTokens: int64(completionToks),
		CachedPromptTokens: cached, FreshPromptTokens: fresh,
		Cost: cost, Route: res.route, StreamBreak: res.streamBreak,
		StreamBreakCause: res.streamBreakCause, BadToolDelta: res.badToolDeltas,
	})
}

func (s *Server) commitChatBudget(plan chatPlan, requestID string, actual float64, logger *slog.Logger) {
	if plan.budget != "" {
		if err := s.guard.CommitNamed(plan.budget, requestID, plan.reserved, actual); err != nil {
			logger.Error("budget commit failed", "budget", plan.budget, "err", err)
		}
		return
	}
	if plan.reserved == 0 && actual == 0 {
		return
	}
	if err := s.guard.Commit(plan.reserved, actual); err != nil {
		logger.Error("budget commit failed", "err", err)
	}
}

func resolveTokens(res attemptResult, inputEstimate int) (int, int) {
	if res.usage != nil && (res.usage.PromptTokens > 0 || res.usage.CompletionTokens > 0 || res.usage.Cost != nil) {
		prompt := res.usage.PromptTokens
		if prompt == 0 {
			prompt = inputEstimate
		}
		return prompt, res.usage.CompletionTokens
	}
	if res.stream {
		return inputEstimate, estimateOutputTokensFromChars(res.outputChars)
	}
	return inputEstimate, estimateOutputTokens(res.relayedBytes)
}

func (s *Server) logRequest(st *serverState, logger *slog.Logger, start time.Time, entry requestLog) {
	attrs := []any{
		"alias", entry.alias,
		"request_id", entry.requestID,
		"stream", entry.stream,
		"attempts", entry.attempts,
		"status", entry.status,
		"duration_ms", time.Since(start).Milliseconds(),
	}
	if entry.chosen.provider != "" {
		attrs = append(attrs, "provider", entry.chosen.provider, "model", entry.chosen.model)
	}
	if entry.route != "" {
		attrs = append(attrs, "route", entry.route)
	}
	if entry.ttftMS > 0 {
		attrs = append(attrs, "ttft_ms", entry.ttftMS)
	}
	if st.cfg.Logging.LogTokensCount && entry.promptTokens != nil && entry.completionTokens != nil {
		fresh := int64(*entry.promptTokens) - entry.cachedPromptTokens
		if fresh < 0 {
			fresh = 0
		}
		attrs = append(attrs, "prompt_tokens", *entry.promptTokens, "completion_tokens", *entry.completionTokens,
			"cached_prompt_tokens", entry.cachedPromptTokens, "fresh_prompt_tokens", fresh)
	}
	if st.cfg.Logging.LogSpending && entry.cost > 0 {
		attrs = append(attrs, "cost", entry.cost, "currency", st.cfg.BudgetGuard.Currency)
	}
	if entry.errorCode != "" {
		attrs = append(attrs, "error_code", entry.errorCode)
	}
	if entry.badToolJSON > 0 {
		attrs = append(attrs, "bad_tool_json", entry.badToolJSON)
	}
	if entry.badToolDelta > 0 {
		attrs = append(attrs, "bad_tool_delta", entry.badToolDelta)
	}
	if entry.streamBreak {
		attrs = append(attrs, "stream_break", true)
	}
	if entry.streamBreakCause != "" {
		attrs = append(attrs, "stream_break_cause", entry.streamBreakCause)
	}
	if entry.lastErrorClass != "" {
		attrs = append(attrs, "last_error_class", entry.lastErrorClass)
	}
	if entry.lastUpstreamStatus > 0 {
		attrs = append(attrs, "last_upstream_status", entry.lastUpstreamStatus)
	}
	logger.Info("request completed", attrs...)
}
