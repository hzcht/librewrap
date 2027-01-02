package proxy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/hzcht/librewrap/internal/config"
)

var capabilityTokens = []string{
	"context_length_exceeded", "context length", "maximum context", "context window",
	"input too long", "too many tokens", "model_not_found", "unknown model",
	"does not exist", "no such model", "unsupported_parameter", "unsupported_value",
	"tool_choice", "function_call", "tools", "response_format", "reasoning",
	"max_completion_tokens", "max_tokens",
	"request too large", "reduce your message size",
	"tokens per minute (tpm)", "tokens per min (tpm)",
	"tokens per day (tpd)", "tokens per minute", "tokens per day",
}

var quotaTokens = []string{
	"free_tier_limit_reached", "insufficient_quota", "quota_exceeded", "quota exceeded",
	"quota_exhausted", "free_quota_exhausted",
	"free-models-per-day", "free allowance", "daily limit", "monthly limit",
	"out of credits", "no credits", "credits exhausted", "credit insufficient", "credits insufficient",
	"insufficient_credits", "insufficient credits", "insufficient credit",
	"insufficient balance", "insufficient_balance", "not enough balance", "balance is insufficient",
	"balance too low", "low balance", "add credits", "add usage credits", "add a card",
	"no_api_budget", "billing_no_api_budget", "payment required", "subscription required",
	"free tier limit", "usage limit reached", "limit reached", "rate limit exceeded",
}

var billingTokens = []string{
	"insufficient_credits", "insufficient credits", "insufficient_credit",
	"insufficient balance", "insufficient_balance", "not enough balance", "balance is insufficient",
	"balance too low", "low balance", "out of credits", "no credits", "credits exhausted",
	"credit insufficient", "credits insufficient", "add credits", "add usage credits",
	"billing account", "billing_error", "billing issue", "payment required", "payment_required",
}

var (
	quotaDatePattern = regexp.MustCompile(`\b(\d{1,2} [A-Za-z]{3} 20\d{2} at \d{2}:\d{2} UTC)\b`)
	quotaRFC3339     = regexp.MustCompile(`\b(20\d{2}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:Z|[+-]\d{2}:\d{2}))\b`)
	quotaSecondsPatt = regexp.MustCompile(`(?i)(?:reset|retry|available)\s+(?:in|after)\s+(\d+)\s*(?:s|sec|seconds?)?`)
)

// isModelCapabilityError detects model-level 4xx failures that another candidate
// may not hit. Generic client errors ("bad request") never match.
func isModelCapabilityError(body []byte) bool {
	lower := strings.ToLower(string(body))
	for _, token := range capabilityTokens {
		if strings.Contains(lower, token) {
			return true
		}
	}
	return false
}

// isQuotaError detects provider-wide free-tier/quota exhaustion, distinct from
// short transient rate limits. Only 402/403/429 bodies are inspected.
func isQuotaError(body []byte) bool {
	lower := strings.ToLower(string(body))
	for _, token := range quotaTokens {
		if strings.Contains(lower, token) {
			return true
		}
	}
	return false
}

// isBillingError distinguishes an account/billing block (402 insufficient
// credits/balance) from a free-tier quota exhaustion or an invalid API key.
func isBillingError(body []byte) bool {
	lower := strings.ToLower(string(body))
	for _, token := range billingTokens {
		if strings.Contains(lower, token) {
			return true
		}
	}
	return false
}

// classifyFailure decides whether to retry another candidate, skip the rest of
// the failing provider in this request, and whether the failure is quota-driven.
func classifyFailure(status int, body []byte, retryAfter string, retryList []int, now time.Time) (retry, skipProvider, quota bool, resetDelay time.Duration) {
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return true, true, false, 0
	}
	if status == http.StatusTooManyRequests || status == http.StatusPaymentRequired {
		if isQuotaError(body) {
			return true, true, true, extractQuotaReset(body, retryAfter, now)
		}
		if status == http.StatusTooManyRequests {
			return true, false, false, 0
		}
	}
	retry = isRetryableStatus(status, retryList) ||
		status == http.StatusRequestTimeout ||
		(status >= 500 && status <= 599) ||
		((status == http.StatusBadRequest || status == http.StatusNotFound || status == http.StatusRequestEntityTooLarge || status == http.StatusUnprocessableEntity) && isModelCapabilityError(body))
	return retry, false, false, 0
}

// extractQuotaReset returns the duration until quota resets, from Retry-After,
// the provider's JSON error metadata, or a reset timestamp in the message.
func extractQuotaReset(body []byte, retryAfter string, now time.Time) time.Duration {
	if d := parseRetryAfter(retryAfter, now); d > 0 {
		return d
	}
	var envelope struct {
		Error struct {
			Message  string         `json:"message"`
			Metadata map[string]any `json:"metadata"`
		} `json:"error"`
		ResetAt  string `json:"reset_at"`
		ResetsAt string `json:"resets_at"`
	}
	if err := json.Unmarshal(body, &envelope); err == nil {
		if headers, ok := envelope.Error.Metadata["headers"].(map[string]any); ok {
			if raw, ok := headers["Retry-After"]; ok {
				if d := parseRetryAfter(toString(raw), now); d > 0 {
					return d
				}
			}
			for _, name := range []string{"X-RateLimit-Reset", "x-ratelimit-reset"} {
				if raw, ok := headers[name]; ok {
					if d := parseResetValue(toString(raw), now); d > 0 {
						return d
					}
				}
			}
		}
		for _, raw := range []string{envelope.ResetAt, envelope.ResetsAt} {
			if d := parseResetValue(raw, now); d > 0 {
				return d
			}
		}
		if d := quotaDurationFromText(envelope.Error.Message, now); d > 0 {
			return d
		}
	}
	return quotaDurationFromText(string(body), now)
}

func toString(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case float64:
		return strconv.FormatInt(int64(t), 10)
	default:
		return ""
	}
}

func parseResetValue(raw string, now time.Time) time.Duration {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0
	}
	if sec, err := strconv.ParseInt(raw, 10, 64); err == nil && sec > 0 {
		if sec > 1_000_000_000_000 { // milliseconds since Unix epoch
			sec /= 1000
		}
		if d := time.Unix(sec, 0).Sub(now); d > 0 {
			return d
		}
		return 0
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		if d := t.Sub(now); d > 0 {
			return d
		}
	}
	return parseRetryAfter(raw, now)
}

func quotaDurationFromText(text string, now time.Time) time.Duration {
	if m := quotaDatePattern.FindStringSubmatch(text); len(m) == 2 {
		if t, err := time.ParseInLocation("2 Jan 2006 at 15:04 UTC", m[1], time.UTC); err == nil {
			if d := t.Sub(now); d > 0 {
				return d
			}
		}
	}
	if m := quotaRFC3339.FindStringSubmatch(text); len(m) == 2 {
		if t, err := time.Parse(time.RFC3339, m[1]); err == nil {
			if d := t.Sub(now); d > 0 {
				return d
			}
		}
	}
	if m := quotaSecondsPatt.FindStringSubmatch(text); len(m) == 2 {
		if sec, err := strconv.Atoi(m[1]); err == nil && sec > 0 {
			return time.Duration(sec) * time.Second
		}
	}
	return 0
}

const failureClassCanceled = "canceled"

// failureClassForStatus maps an upstream HTTP failure to the log/health
// taxonomy. quota is set when classifyFailure detected a quota error.
func failureClassForStatus(status int, quota bool, body []byte) string {
	switch {
	case quota && isBillingError(body):
		return billingBlockedReason
	case quota:
		return quotaExhaustedReason
	case status == http.StatusTooManyRequests:
		return rateLimitedReason
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return keyInvalidReason
	case status == http.StatusRequestTimeout || status == http.StatusGatewayTimeout:
		return timeoutReason
	case isModelCapabilityStatus(status) && isModelCapabilityError(body):
		return capabilityReason
	default:
		return upstreamErrorReason
	}
}

// retryableFailureClass maps pre-first-byte transport/timeout errors to the
// failure taxonomy.
func retryableFailureClass(err error) string {
	if err == nil {
		return upstreamErrorReason
	}
	if errors.Is(err, context.Canceled) {
		return failureClassCanceled
	}
	lower := strings.ToLower(err.Error())
	switch {
	case errors.Is(err, context.DeadlineExceeded),
		strings.Contains(lower, "timeout"),
		strings.Contains(lower, "deadline"):
		return timeoutReason
	case strings.Contains(lower, "context canceled"):
		return failureClassCanceled
	default:
		return upstreamErrorReason
	}
}

func hasTools(req map[string]any) bool {
	tools, ok := req["tools"].([]any)
	return ok && len(tools) > 0
}

// estimateContextTokens is a conservative upper bound for context-window fit
// checks (dense JSON tool schemas compress better than bytes/4).
func estimateContextTokens(rawBody []byte) int {
	return len(rawBody)/3 + 32
}

// filterByCapabilities applies technical compatibility filtering only; messages
// are never trimmed or rewritten. Returns an error code when no candidate fits.
func filterByCapabilities(cfg *config.Config, alias *config.Alias, cands []candidate, req map[string]any, rawBody []byte) ([]candidate, string) {
	needTools := hasTools(req)
	estimate := estimateContextTokens(rawBody)
	var out []candidate
	excludedByContext := false
	excludedByTools := false
	for _, c := range cands {
		prov := cfg.Providers[c.provider]
		if prov == nil {
			continue
		}
		mdl := prov.Models[c.model]
		if mdl == nil {
			continue
		}
		if needTools && !mdl.ToolsSupported() {
			excludedByTools = true
			continue
		}
		if mdl.ContextWindow > 0 && estimate > mdl.ContextWindow {
			excludedByContext = true
			continue
		}
		out = append(out, c)
	}
	if len(out) == 0 {
		if excludedByContext {
			return nil, "context_length_exceeded"
		}
		if excludedByTools {
			return nil, "no_tools_capable_model"
		}
	}
	return out, ""
}

// aliasLimits computes reported context_length and max_output_tokens for
// /v1/models and opencode-config. Alias overrides win per field; otherwise a
// pool reports the minimum positive value across its candidates so clients do
// not assume capacity that some candidates lack.
func aliasLimits(cfg *config.Config, alias *config.Alias) (int, int) {
	ctxLen, maxOut := alias.ContextWindow, alias.MaxOutputTokens
	if alias.Type == "direct" {
		if p := cfg.Providers[alias.Provider]; p != nil {
			if m := p.Models[alias.Model]; m != nil {
				if ctxLen == 0 {
					ctxLen = m.ContextWindow
				}
				if maxOut == 0 {
					maxOut = m.MaxOutputTokens
				}
			}
		}
		return ctxLen, maxOut
	}
	minCtx, minOut := 0, 0
	for _, e := range alias.Pool {
		p := cfg.Providers[e.Provider]
		if p == nil {
			continue
		}
		m := p.Models[e.Model]
		if m == nil {
			continue
		}
		if m.ContextWindow > 0 && (minCtx == 0 || m.ContextWindow < minCtx) {
			minCtx = m.ContextWindow
		}
		if m.MaxOutputTokens > 0 && (minOut == 0 || m.MaxOutputTokens < minOut) {
			minOut = m.MaxOutputTokens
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

func routeLabel(route string) string {
	switch route {
	case "":
		return "env"
	case "direct":
		return "direct"
	default:
		return "proxy"
	}
}

const maxLineageHashes = 128

// messageHashes returns stable hashes of conversation messages for sticky
// lineage matching across compaction.
func messageHashes(req map[string]any) (map[string]struct{}, string) {
	msgs, ok := req["messages"].([]any)
	if !ok {
		return nil, ""
	}
	out := make(map[string]struct{}, min(len(msgs), maxLineageHashes))
	lastUser := ""
	for _, item := range msgs {
		msg, ok := item.(map[string]any)
		if !ok {
			continue
		}
		role, _ := msg["role"].(string)
		if role == "" {
			continue
		}
		content, err := json.Marshal(msg["content"])
		if err != nil {
			continue
		}
		sum := sha256.Sum256([]byte(role + ":" + string(content)))
		h := hex.EncodeToString(sum[:12])
		if len(out) < maxLineageHashes {
			out[h] = struct{}{}
		}
		if role == "user" {
			lastUser = h
		}
	}
	return out, lastUser
}

func lineageMatch(a map[string]struct{}, lastA string, b map[string]struct{}, lastB string) bool {
	// Only conversations with multiple turns can establish lineage; otherwise
	// distinct short chats with identical prompts would be pinned together.
	if len(b) < 3 {
		return false
	}
	if lastA != "" && (lastA == lastB || hasHash(b, lastA) || hasHash(a, lastB)) {
		return true
	}
	common := 0
	for h := range a {
		if hasHash(b, h) {
			common++
			if common >= 4 {
				return true
			}
		}
	}
	return false
}

func hasHash(set map[string]struct{}, h string) bool {
	_, ok := set[h]
	return ok
}
