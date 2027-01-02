package proxy

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/hzcht/librewrap/internal/config"
)

const (
	tokenCharsDivisor      = 4
	inputEstimateOverheads = 16
	outputEstimateOverhead = 1
)

// conversationFingerprint hashes leading system/developer messages plus the
// first user message. That prefix is stable across turns of one chat, so
// sticky routing works without a client-supplied session header while new
// chats still rotate across the pool.
func conversationFingerprint(req map[string]any) string {
	msgs, ok := req["messages"].([]any)
	if !ok {
		return ""
	}
	parts := make([]string, 0, 3)
	haveUser := false
	for _, item := range msgs {
		msg, ok := item.(map[string]any)
		if !ok {
			continue
		}
		role, _ := msg["role"].(string)
		if role != "system" && role != "developer" && role != "user" {
			continue
		}
		content, err := json.Marshal(msg["content"])
		if err != nil {
			continue
		}
		parts = append(parts, role+":"+string(content))
		if role == "user" {
			haveUser = true
			break
		}
	}
	if !haveUser {
		return ""
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "\n")))
	return "f:" + hex.EncodeToString(sum[:8])
}

type usageInfo struct {
	PromptTokens         int      `json:"prompt_tokens"`
	CompletionTokens     int      `json:"completion_tokens"`
	Cost                 *float64 `json:"cost,omitempty"`
	CachedTokens         int      `json:"cached_tokens,omitempty"`
	CacheReadInputTokens int      `json:"cache_read_input_tokens,omitempty"`
	PromptTokensDetails  *struct {
		CachedTokens int `json:"cached_tokens"`
	} `json:"prompt_tokens_details,omitempty"`
}

func (u *usageInfo) cachedPromptTokens() int {
	if u == nil {
		return 0
	}
	if u.PromptTokensDetails != nil && u.PromptTokensDetails.CachedTokens > 0 {
		return u.PromptTokensDetails.CachedTokens
	}
	if u.CachedTokens > 0 {
		return u.CachedTokens
	}
	return u.CacheReadInputTokens
}

func estimateInputTokens(rawBody []byte) int {
	n := len(rawBody)/tokenCharsDivisor + inputEstimateOverheads
	if n < 1 {
		return 1
	}
	return n
}

// estimateInputTokensFor follows the LLM0 message-framing formula
// sum(len(role) + len(content) + 4) / 4 when messages are available, and falls
// back to the raw-body estimate otherwise.
func estimateInputTokensFor(req map[string]any, rawBody []byte) int {
	msgs, ok := req["messages"].([]any)
	if !ok || len(msgs) == 0 {
		return estimateInputTokens(rawBody)
	}
	total := 0
	for _, item := range msgs {
		msg, ok := item.(map[string]any)
		if !ok {
			continue
		}
		role, _ := msg["role"].(string)
		total += len(role) + messageContentLength(msg["content"]) + 4
	}
	if total <= 0 {
		return estimateInputTokens(rawBody)
	}
	n := total / tokenCharsDivisor
	if n < 1 {
		return 1
	}
	return n
}

func messageContentLength(v any) int {
	switch c := v.(type) {
	case string:
		return len(c)
	case nil:
		return 0
	default:
		b, err := json.Marshal(c)
		if err != nil {
			return 0
		}
		return len(b)
	}
}

func estimateOutputTokens(relayedBytes int) int {
	n := relayedBytes/tokenCharsDivisor + outputEstimateOverhead
	if n < 1 {
		return 1
	}
	return n
}

func estimateOutputTokensFromChars(chars int) int {
	n := chars/tokenCharsDivisor + outputEstimateOverhead
	if n < 1 {
		return 1
	}
	return n
}

func requestMaxOutputTokens(req map[string]any, fallback int) int {
	for _, key := range []string{"max_completion_tokens", "max_tokens"} {
		v, ok := req[key]
		if !ok || v == nil {
			continue
		}
		switch t := v.(type) {
		case json.Number:
			if n, err := strconv.Atoi(t.String()); err == nil && n > 0 {
				return n
			}
		case float64:
			if n := int(t); n > 0 {
				return n
			}
		}
	}
	return fallback
}

func costOf(m *config.Model, inputTokens, outputTokens int) float64 {
	return (float64(inputTokens)*m.CostPer1MInput + float64(outputTokens)*m.CostPer1MOutput) / 1_000_000
}

// costOfUsage splits prompt tokens into fresh input and cache hits using the
// optional cached-input price (falling back to the normal input price). Cache
// hits are a subset of inputTokens, never additive.
func costOfUsage(m *config.Model, inputTokens, outputTokens, cachedTokens int) float64 {
	if cachedTokens < 0 {
		cachedTokens = 0
	}
	if cachedTokens > inputTokens {
		cachedTokens = inputTokens
	}
	fresh := inputTokens - cachedTokens
	cachedPrice := m.CostPer1MCachedInput
	if cachedPrice <= 0 {
		cachedPrice = m.CostPer1MInput
	}
	return (float64(fresh)*m.CostPer1MInput + float64(cachedTokens)*cachedPrice + float64(outputTokens)*m.CostPer1MOutput) / 1_000_000
}

// actualCost trusts provider-reported cost only when explicitly configured,
// because the reported currency/value semantics differ across aggregators.
func actualCost(prov *config.Provider, res attemptResult, mdl *config.Model, inputTokens, outputTokens int) float64 {
	if prov != nil && prov.TrustUsageCost && res.usage != nil && res.usage.Cost != nil && *res.usage.Cost >= 0 {
		return *res.usage.Cost
	}
	return costOfUsage(mdl, inputTokens, outputTokens, res.usage.cachedPromptTokens())
}

func prepareUpstreamBody(req map[string]any, upstreamModel string, stream, injectStreamUsage bool) ([]byte, error) {
	req["model"] = upstreamModel
	if stream && injectStreamUsage {
		if existing, ok := req["stream_options"].(map[string]any); ok {
			existing["include_usage"] = true
		} else if _, exists := req["stream_options"]; !exists {
			req["stream_options"] = map[string]any{"include_usage": true}
		}
	}
	return json.Marshal(req)
}

func isRetryableStatus(status int, list []int) bool {
	for _, s := range list {
		if status == s {
			return true
		}
	}
	return false
}

func parseUsageFromJSON(body []byte) *usageInfo {
	var envelope struct {
		Usage *usageInfo `json:"usage"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return nil
	}
	return envelope.Usage
}

type sseUsageChunk struct {
	Usage *usageInfo `json:"usage"`
}

type sseOutputChunk struct {
	Choices []struct {
		Delta struct {
			Content          string `json:"content"`
			ReasoningContent string `json:"reasoning_content"`
			Refusal          string `json:"refusal"`
			ToolCalls        []struct {
				Index    *int   `json:"index"`
				ID       string `json:"id"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"delta"`
	} `json:"choices"`
}

// sseOutputChars counts generated text carried by one SSE delta line:
// content, reasoning, refusal and tool-call names/arguments.
func sseOutputChars(line []byte) int {
	trimmed := strings.TrimSpace(string(line))
	if !strings.HasPrefix(trimmed, "data:") {
		return 0
	}
	payload := strings.TrimSpace(strings.TrimPrefix(trimmed, "data:"))
	if payload == "" || payload == "[DONE]" {
		return 0
	}
	var chunk sseOutputChunk
	if err := json.Unmarshal([]byte(payload), &chunk); err != nil {
		return 0
	}
	chars := 0
	for _, choice := range chunk.Choices {
		d := choice.Delta
		chars += len(d.Content) + len(d.ReasoningContent) + len(d.Refusal)
		for _, tc := range d.ToolCalls {
			chars += len(tc.Function.Name) + len(tc.Function.Arguments)
		}
	}
	return chars
}

func parseUsageFromSSELine(line []byte) *usageInfo {
	trimmed := strings.TrimSpace(string(line))
	if !strings.HasPrefix(trimmed, "data:") {
		return nil
	}
	payload := strings.TrimSpace(strings.TrimPrefix(trimmed, "data:"))
	if payload == "" || payload == "[DONE]" {
		return nil
	}
	var chunk sseUsageChunk
	if err := json.Unmarshal([]byte(payload), &chunk); err != nil {
		return nil
	}
	if chunk.Usage == nil || (chunk.Usage.PromptTokens == 0 && chunk.Usage.CompletionTokens == 0 && chunk.Usage.Cost == nil) {
		return nil
	}
	return chunk.Usage
}

func poolCandidates(alias *config.Alias) []candidate {
	cands := make([]candidate, 0, len(alias.Pool))
	for _, e := range alias.Pool {
		cands = append(cands, candidate{provider: e.Provider, model: e.Model})
	}
	return cands
}

func (s *Server) selectCandidatesFiltered(st *serverState, aliasName string, alias *config.Alias, sessionKey string, req map[string]any, filter routeFilter) ([]candidate, cooldownStatus, bool) {
	return s.selectCandidatesModeFiltered(st, aliasName, alias, sessionKey, req, true, filter)
}

func (s *Server) selectCandidatesMode(st *serverState, aliasName string, alias *config.Alias, sessionKey string, req map[string]any, advanceRR bool) ([]candidate, cooldownStatus, bool) {
	return s.selectCandidatesModeFiltered(st, aliasName, alias, sessionKey, req, advanceRR, routeFilter{})
}

func (s *Server) selectCandidatesModeFiltered(st *serverState, aliasName string, alias *config.Alias, sessionKey string, req map[string]any, advanceRR bool, filter routeFilter) ([]candidate, cooldownStatus, bool) {
	if alias.Type == "direct" {
		if !filter.allows(alias.Provider) {
			return nil, cooldownStatus{}, false
		}
		return []candidate{{provider: alias.Provider, model: alias.Model}}, cooldownStatus{}, false
	}
	cands := filterCandidatesByProvider(poolCandidates(alias), filter)
	if len(cands) == 0 {
		return nil, cooldownStatus{}, false
	}
	rendezvous := alias.Sticky.Enabled && alias.Sticky.Mode == "rendezvous" && sessionKey != ""
	pinned := ""
	pinnedFound := false
	if !rendezvous {
		pinned = s.pinnedRefFor(aliasName, sessionKey, req)
		pinnedFound = movePinnedToFront(cands, pinned)
		if !pinnedFound {
			pinned = ""
		}
	}
	if !rendezvous && !pinnedFound && alias.Strategy == "round_robin" {
		start := 0
		if advanceRR {
			start = s.nextRotation(aliasName, len(cands))
		} else {
			s.rrMu.Lock()
			start = s.rr[aliasName] % len(cands)
			s.rrMu.Unlock()
		}
		cands = rotateCandidates(cands, start)
	}
	if h := s.getHealth(); h != nil {
		available := h.filter(cands)
		if len(available) == 0 {
			return nil, h.allCooling(cands), true
		}
		cands = available
	}
	quotaCands, quotaCooling, allBlocked := s.filterByProviderQuota(st.cfg, cands)
	if allBlocked {
		return nil, quotaCooling, true
	}
	cands = quotaCands
	if rendezvous && len(cands) > 1 {
		sortRendezvous(cands, sessionKey)
	} else if (alias.Strategy == "balanced" || alias.Strategy == "latency" || alias.Strategy == "cost" || alias.Strategy == "headroom" || alias.Strategy == "p2c" || alias.Strategy == "reset-aware") && len(cands) > 1 {
		keepFirst := 0
		if pinnedFound && pinned != "" && (cands[0].provider+"\x00"+cands[0].model) == pinned {
			keepFirst = 1
		}
		switch alias.Strategy {
		case "balanced":
			s.sortBalanced(cands[keepFirst:], alias, st.cfg)
		case "cost":
			s.sortCost(cands[keepFirst:], alias, st.cfg)
		case "headroom":
			s.sortHeadroom(cands[keepFirst:], alias, st.cfg)
		case "reset-aware":
			s.sortResetAware(cands[keepFirst:], alias, st.cfg)
		case "p2c":
			s.sortP2C(cands[keepFirst:])
		default:
			s.sortLatency(cands[keepFirst:])
		}
	}
	cands = limitAttempts(cands, alias.FallbackPolicy)
	if filter.fallbackNone && len(cands) > 1 {
		cands = cands[:1]
	}
	return s.deprioritizeRecent429(cands, pinned != ""), cooldownStatus{}, false
}

func movePinnedToFront(cands []candidate, pinned string) bool {
	if pinned == "" {
		return false
	}
	for i, c := range cands {
		if c.provider+"\x00"+c.model != pinned {
			continue
		}
		if i > 0 {
			copy(cands[1:i+1], cands[0:i])
			cands[0] = c
		}
		return true
	}
	return false
}

func rotateCandidates(cands []candidate, start int) []candidate {
	if start <= 0 || start >= len(cands) {
		return cands
	}
	rotated := make([]candidate, 0, len(cands))
	rotated = append(rotated, cands[start:]...)
	rotated = append(rotated, cands[:start]...)
	return rotated
}

func limitAttempts(cands []candidate, policy config.FallbackPolicy) []candidate {
	if !policy.EnabledFor("pool") {
		return cands[:1]
	}
	if policy.MaxRetries == nil {
		return cands
	}
	maxAttempts := *policy.MaxRetries + 1
	if maxAttempts < 1 {
		maxAttempts = 1
	}
	if maxAttempts < len(cands) {
		return cands[:maxAttempts]
	}
	return cands
}
