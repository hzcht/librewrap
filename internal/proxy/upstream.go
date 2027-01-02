package proxy

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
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

const (
	maxUpstreamErrorBytes = 1 << 20
	sseReadBufferBytes    = 32 * 1024
	defaultFirstTokenWait = 15 * time.Second
)

type attemptResult struct {
	success            bool
	status             int
	chosen             candidate
	attempts           int
	stream             bool
	usage              *usageInfo
	relayedBytes       int
	outputChars        int
	err                error
	errorCode          string
	ttftMS             int64
	badToolCalls       int
	badToolDeltas      int
	quota              bool
	route              string
	streamBreak        bool
	streamBreakCause   string
	lastErrorClass     string
	lastUpstreamStatus int
	retryAfter         string
	written            bool
	keyIdx             int
}

type responseMeta struct {
	chosen    candidate
	attempts  int
	cost      float64
	budget    string
	requestID string
	startedAt time.Time
	maxTTFT   time.Duration
}

type outcomeKind int

const (
	outcomeSuccess outcomeKind = iota
	outcomeUpstreamError
	outcomeRetryable
)

type candidateOutcome struct {
	kind          outcomeKind
	status        int
	body          []byte
	contentType   string
	retryAfter    string
	err           error
	usage         *usageInfo
	relayedBytes  int
	outputChars   int
	ttftMS        int64
	badToolCalls  int
	badToolDeltas int
	clientAbort   bool
	rateRemaining string
	rateReset     string
}

type upstreamFailure struct {
	status     int
	retryAfter string
	err        error
}

func (s *Server) attemptCandidates(st *serverState, ctx context.Context, w http.ResponseWriter, req map[string]any, aliasName string, alias *config.Alias, cands []candidate, stream bool, reserved float64, startedAt time.Time, requestID string, logger *slog.Logger) attemptResult {
	return s.attemptCandidatesOpt(st, ctx, w, req, aliasName, alias, cands, stream, reserved, startedAt, requestID, logger, true)
}

func (s *Server) attemptCandidatesOpt(st *serverState, ctx context.Context, w http.ResponseWriter, req map[string]any, aliasName string, alias *config.Alias, cands []candidate, stream bool, reserved float64, startedAt time.Time, requestID string, logger *slog.Logger, writeErrors bool) attemptResult {
	var last upstreamFailure
	var lastCand candidate
	lastErrorClass := ""
	lastUpstreamStatus := 0
	pending := append([]candidate{}, cands...)
	maxAttempts := len(cands)
	skipProviders := map[string]bool{}
	saw429 := false
	sawQuota := false
	attempts := 0
	deadline := time.Duration(st.cfg.Server.FailoverDeadlineSec) * time.Second
	baseCooldown := time.Duration(st.cfg.PoolHealth.BaseCooldownSec) * time.Second
	maxCooldown := time.Duration(st.cfg.PoolHealth.MaxCooldownSec) * time.Second

	for len(pending) > 0 {
		remaining := deadline - time.Since(startedAt)
		if deadline > 0 && remaining <= 0 {
			res := exhaustedResult(aliasName, saw429, last, attempts)
			if writeErrors {
				writeExhaustedResult(w, res, aliasName, saw429, last)
			}
			res.quota = sawQuota
			res.route = routeLabel(st.cfg.ProxyFor(providerOf(st, lastCand.provider)))
			res.lastErrorClass = lastErrorClass
			res.lastUpstreamStatus = lastUpstreamStatus
			return res
		}
		if attempts >= maxAttempts {
			break
		}
		cand := pending[0]
		pending = pending[1:]
		if skipProviders[cand.provider] {
			continue
		}
		prov := st.cfg.Providers[cand.provider]
		if prov == nil {
			continue
		}
		mdl := prov.Models[cand.model]
		if mdl == nil {
			continue
		}
		keys := prov.EffectiveAPIKeys()
		key := prov.APIKey
		keyIdx := -1
		switch len(keys) {
		case 0:
		case 1:
			key = keys[0]
			keyIdx = 0
		default:
			idx, chosenKey, ok := s.pickKey(cand.provider, keys)
			if !ok {
				skipProviders[cand.provider] = true
				saw429 = true
				continue
			}
			keyIdx, key = idx, chosenKey
		}
		if ok, wait := s.takeProviderQuota(cand.provider, prov, s.now()); !ok {
			skipProviders[cand.provider] = true
			saw429 = true
			retrySec := int(math.Ceil(wait.Seconds()))
			if retrySec < 1 {
				retrySec = 1
			}
			last = upstreamFailure{status: http.StatusTooManyRequests, retryAfter: strconv.Itoa(retrySec)}
			lastErrorClass = rateLimitedReason
			lastUpstreamStatus = http.StatusTooManyRequests
			logger.Info("provider quota guard skipped candidate", "request_id", requestID, "alias", aliasName,
				"provider", cand.provider, "model", cand.model, "retry_after_sec", retrySec)
			continue
		}
		s.recordAttemptLoad(cand.provider, cand.model, s.now())
		attempts++
		lastCand = cand
		attemptStart := time.Now()
		meta := responseMeta{chosen: cand, attempts: attempts, cost: reserved, budget: alias.Budget, requestID: requestID, startedAt: startedAt, maxTTFT: maxTTFTFor(alias, cand)}
		out := s.runCandidate(st, ctx, w, prov, key, mdl, req, stream, meta, remaining)
		route := routeLabel(st.cfg.ProxyFor(prov))
		attemptDurationMS := time.Since(attemptStart).Milliseconds()

		switch out.kind {
		case outcomeSuccess:
			s.stats.recordAttempt(cand.provider, true)
			s.stats.recordKeyAttempt(cand.provider, keyIdx, true)
			s.recordRateHint(cand.provider, out.rateRemaining, out.rateReset)
			s.noteCandidateSuccess(alias, cand)
			streamBreak := false
			breakClass := ""
			breakCause := ""
			if out.err != nil {
				breakCause = classifyStreamBreakCause(out.err, out.clientAbort, ctx.Err())
				if breakCause == "client_cancel" {
					s.stats.recordClientCancel(aliasName, cand.provider)
				} else {
					streamBreak = true
					breakClass = retryableFailureClass(out.err)
					if breakClass == failureClassCanceled {
						breakClass = upstreamErrorReason
					}
					s.stats.recordStreamBreak(aliasName, cand.provider, breakCause)
					s.noteStreamBreak(alias, cand, breakClass)
				}
				msg := "response write failed"
				if stream {
					msg = "stream ended with error after first byte"
				}
				logger.Warn(msg,
					"request_id", requestID, "alias", aliasName,
					"provider", cand.provider, "model", cand.model,
					"stream_break", streamBreak, "stream_break_cause", breakCause,
					"class", breakClass, "err", out.err.Error())
			}
			return attemptResult{
				success: true, status: http.StatusOK, chosen: cand, attempts: attempts,
				stream: stream, usage: out.usage, relayedBytes: out.relayedBytes,
				outputChars: out.outputChars, err: out.err, ttftMS: out.ttftMS,
				badToolCalls: out.badToolCalls, badToolDeltas: out.badToolDeltas, route: route,
				streamBreak: streamBreak, streamBreakCause: breakCause, lastErrorClass: breakClass,
				keyIdx: keyIdx,
			}
		case outcomeRetryable:
			s.stats.recordAttempt(cand.provider, false)
			s.stats.recordKeyAttempt(cand.provider, keyIdx, false)
			class := retryableFailureClass(out.err)
			logAttemptFailure(logger, requestID, aliasName, cand, attempts, out.status, class, attemptDurationMS, out.retryAfter, 0, out.err)
			if keyIdx >= 0 && (out.status == http.StatusTooManyRequests || out.status == http.StatusUnauthorized || out.status == http.StatusForbidden) {
				s.coolKey(cand.provider, keyIdx, maxCooldown)
			} else if class != failureClassCanceled {
				s.noteCandidateFailureClass(alias, cand, out.status, out.retryAfter, class)
			}
			last = upstreamFailure{status: out.status, retryAfter: out.retryAfter, err: out.err}
			lastErrorClass = class
			lastUpstreamStatus = out.status
			if out.status == http.StatusTooManyRequests {
				saw429 = true
			}
			if class != failureClassCanceled {
				s.noteProvider429(cand.provider)
				pending = otherProvidersFirst(pending, cand.provider)
			}
			continue
		case outcomeUpstreamError:
			s.stats.recordAttempt(cand.provider, false)
			s.stats.recordKeyAttempt(cand.provider, keyIdx, false)
			retry, skipProvider, quota, resetDelay := classifyFailure(out.status, out.body, out.retryAfter, alias.FallbackPolicy.RetryOnStatus, s.now())
			class := failureClassForStatus(out.status, quota, out.body)
			logAttemptFailure(logger, requestID, aliasName, cand, attempts, out.status, class, attemptDurationMS, out.retryAfter, resetDelay, nil)
			lastErrorClass = class
			lastUpstreamStatus = out.status
			if out.status == http.StatusTooManyRequests {
				saw429 = true
			}
			keyRetryable := len(keys) > 1 && keyIdx >= 0 &&
				(out.status == http.StatusTooManyRequests || out.status == http.StatusUnauthorized || out.status == http.StatusForbidden)
			if quota {
				sawQuota = true
				s.noteProvider429(cand.provider)
				billing := isBillingError(out.body)
				if alias.Type == "pool" && !billing {
					s.stats.recordQuotaExhausted(cand.provider)
				}
				if billing {
					if h := s.getHealth(); h != nil {
						h.failBilling(cand, out.status, resetDelay)
						s.markStateDirty()
					}
				} else if alias.Type == "pool" {
					if h := s.getHealth(); h != nil {
						h.failQuota(cand, out.status, resetDelay)
						s.markStateDirty()
					}
				}
				skipProvider = true
			} else if isCooldownStatus(out.status) || (retry && isModelCapabilityStatus(out.status)) || out.status == http.StatusUnauthorized || out.status == http.StatusForbidden {
				// Key-level 429/401/403 is handled below without cooling the model.
				if !keyRetryable {
					s.noteCandidateFailureClass(alias, cand, out.status, out.retryAfter, class)
				}
			}
			if (out.status == http.StatusUnauthorized || out.status == http.StatusForbidden) && !keyRetryable && alias.Type == "pool" {
				if h := s.getHealth(); h != nil {
					h.failProvider(cand.provider, out.status, maxCooldown, keyInvalidReason)
					s.markStateDirty()
				}
				skipProvider = true
			}
			if isCooldownStatus(out.status) || out.status == http.StatusUnauthorized || out.status == http.StatusForbidden {
				s.noteProvider429(cand.provider)
			}

			// Multi-key providers: cool only the failing key and retry another
			// healthy key of the same provider before switching providers.
			if keyRetryable && !quota {
				delay := resetDelay
				if delay <= 0 {
					delay = baseCooldown
				}
				if out.status == http.StatusUnauthorized || out.status == http.StatusForbidden {
					delay = maxCooldown
				}
				s.coolKey(cand.provider, keyIdx, delay)
				if s.healthyKeyCount(cand.provider, len(keys)) > 0 {
					// Key rotation retries the same candidate with another key and
					// consumes one extra attempt beyond the candidate count.
					maxAttempts++
					pending = append([]candidate{cand}, pending...)
					last = upstreamFailure{status: out.status, retryAfter: out.retryAfter}
					continue
				}
			}

			last = upstreamFailure{status: out.status, retryAfter: out.retryAfter}
			if skipProvider {
				skipProviders[cand.provider] = true
			}
			// On 429, 401/403, quota or 5xx, try other providers first so one
			// failing provider with many models does not consume the deadline.
			if isCooldownStatus(out.status) || out.status == http.StatusUnauthorized || out.status == http.StatusForbidden || quota {
				pending = otherProvidersFirst(pending, cand.provider)
			}
			if retry && len(pending) > 0 && attempts < maxAttempts {
				continue
			}
			setLibrewrapHeaders(w, cand, attempts, reserved)
			if retry {
				res := exhaustedResult(aliasName, saw429, last, attempts)
				if writeErrors {
					writeExhaustedResult(w, res, aliasName, saw429, last)
				}
				res.quota = sawQuota
				res.route = route
				res.lastErrorClass = lastErrorClass
				res.lastUpstreamStatus = lastUpstreamStatus
				return res
			}
			secrets := append([]string{key}, keys...)
			writeUpstreamError(w, out.status, redactErrorBody(out.body, secrets...), out.contentType)
			return attemptResult{
				status: out.status, chosen: cand, attempts: attempts,
				errorCode: "upstream_error", quota: sawQuota, route: route,
				lastErrorClass: lastErrorClass, lastUpstreamStatus: lastUpstreamStatus,
				written: true,
			}
		}
	}
	setLibrewrapHeaders(w, candidate{}, attempts, reserved)
	res := exhaustedResult(aliasName, saw429, last, attempts)
	if writeErrors {
		writeExhaustedResult(w, res, aliasName, saw429, last)
	}
	res.quota = sawQuota
	res.route = routeLabel(st.cfg.ProxyFor(providerOf(st, lastCand.provider)))
	res.lastErrorClass = lastErrorClass
	res.lastUpstreamStatus = lastUpstreamStatus
	return res
}

// otherProvidersFirst stable-partitions pending candidates so providers other
// than failedProvider are tried before its remaining candidates.
func otherProvidersFirst(pending []candidate, failedProvider string) []candidate {
	if len(pending) < 2 {
		return pending
	}
	other := make([]candidate, 0, len(pending))
	same := make([]candidate, 0, len(pending))
	for _, c := range pending {
		if c.provider == failedProvider {
			same = append(same, c)
		} else {
			other = append(other, c)
		}
	}
	return append(other, same...)
}

// maxTTFTFor resolves the per-candidate or per-alias first-token deadline.
// Pool entries override the alias setting; zero keeps server defaults.
func maxTTFTFor(alias *config.Alias, cand candidate) time.Duration {
	if alias == nil {
		return 0
	}
	sec := alias.MaxTTFTSec
	for _, e := range alias.Pool {
		if e.Provider == cand.provider && e.Model == cand.model {
			if e.MaxTTFTSec > 0 {
				sec = e.MaxTTFTSec
			}
			break
		}
	}
	if sec <= 0 {
		return 0
	}
	return time.Duration(sec) * time.Second
}

// classifyStreamBreakCause splits mid-stream errors into client-initiated stops
// and upstream failures. Only non-client causes count as real stream breaks.
func classifyStreamBreakCause(err error, clientAbort bool, ctxErr error) string {
	if clientAbort || ctxErr != nil || errors.Is(err, context.Canceled) {
		return "client_cancel"
	}
	if err == nil {
		return ""
	}
	msg := strings.ToLower(err.Error())
	switch {
	case errors.Is(err, io.ErrUnexpectedEOF) || strings.Contains(msg, "unexpected eof"):
		return "upstream_eof"
	case strings.Contains(msg, "idle timeout"):
		return "idle_timeout"
	case strings.Contains(msg, "connection was forcibly closed"), strings.Contains(msg, "wsarecv"),
		strings.Contains(msg, "reset by peer"), strings.Contains(msg, "econnreset"):
		return "upstream_reset"
	case strings.Contains(msg, "write"), strings.Contains(msg, "broken pipe"):
		return "write_error"
	default:
		return "other"
	}
}

func providerOf(st *serverState, name string) *config.Provider {
	if name == "" {
		return nil
	}
	return st.cfg.Providers[name]
}

func isModelCapabilityStatus(status int) bool {
	return status == http.StatusBadRequest || status == http.StatusNotFound ||
		status == http.StatusRequestEntityTooLarge || status == http.StatusUnprocessableEntity
}

// noteCandidateFailureClass records a candidate failure/cooldown with an
// explicit failure class so /stats and logs expose why it was cooled down.
func (s *Server) noteCandidateFailureClass(alias *config.Alias, cand candidate, status int, retryAfter, class string) {
	if alias.Type != "pool" {
		return
	}
	if h := s.getHealth(); h != nil {
		h.failWithClass(cand, status, retryAfter, class)
		s.markStateDirty()
	}
}

// logAttemptFailure emits one structured event per failed upstream attempt.
// It never includes request bodies, API keys or response bodies.
func logAttemptFailure(logger *slog.Logger, requestID, aliasName string, cand candidate, attempt, status int, class string, durationMS int64, retryAfter string, resetDelay time.Duration, err error) {
	attrs := []any{
		"request_id", requestID, "alias", aliasName,
		"provider", cand.provider, "model", cand.model,
		"attempt", attempt, "status", status, "class", class,
		"duration_ms", durationMS,
	}
	if retryAfter != "" {
		attrs = append(attrs, "retry_after", retryAfter)
	}
	if resetDelay > 0 {
		attrs = append(attrs, "reset_delay_sec", int(math.Ceil(resetDelay.Seconds())))
	}
	if err != nil {
		attrs = append(attrs, "error", err.Error())
	}
	logger.Warn("attempt failed", attrs...)
}

func (s *Server) noteCandidateSuccess(alias *config.Alias, cand candidate) {
	if alias.Type != "pool" {
		return
	}
	if h := s.getHealth(); h != nil {
		h.succeed(cand)
		s.markStateDirty()
	}
}

func exhaustedResult(aliasName string, saw429 bool, last upstreamFailure, attempts int) attemptResult {
	res := attemptResult{status: http.StatusBadGateway, errorCode: "upstream_unavailable", attempts: attempts, retryAfter: last.retryAfter}
	if saw429 || last.status == http.StatusTooManyRequests {
		res.status = http.StatusTooManyRequests
		res.errorCode = "free_pool_exhausted"
		res.retryAfter = last.retryAfter
	}
	return res
}

func writeExhaustedResult(w http.ResponseWriter, res attemptResult, aliasName string, saw429 bool, last upstreamFailure) {
	message := fmt.Sprintf("all upstream candidates failed for %q", aliasName)
	errType := "upstream_error"
	if res.status == http.StatusTooManyRequests {
		errType = "rate_limit_exceeded"
		message = fmt.Sprintf("all candidates for %q are rate-limited or exhausted; retry after Retry-After or explicitly switch to a paid profile (no automatic fallback)", aliasName)
		if last.retryAfter != "" {
			w.Header().Set("Retry-After", last.retryAfter)
			if sec, err := strconv.Atoi(last.retryAfter); err == nil && sec > 0 {
				setNextResetHeader(w, sec)
			}
		}
	}
	if last.err != nil && last.status == 0 {
		message += ": " + string(redactErrorBody([]byte(last.err.Error())))
	}
	writeAPIError(w, res.status, errType, res.errorCode, message)
}

func writeExhausted(w http.ResponseWriter, aliasName string, saw429 bool, last upstreamFailure, attempts int) attemptResult {
	res := exhaustedResult(aliasName, saw429, last, attempts)
	writeExhaustedResult(w, res, aliasName, saw429, last)
	return res
}

func applyParamDialect(req map[string]any, mdl *config.Model) {
	if mdl == nil || len(mdl.ParamDialect) == 0 {
		return
	}
	for from, to := range mdl.ParamDialect {
		v, ok := req[from]
		if !ok {
			continue
		}
		if _, exists := req[to]; !exists {
			req[to] = v
		}
		delete(req, from)
	}
}

func (s *Server) markFirstByte(meta responseMeta) {
	if meta.budget == "" || meta.requestID == "" {
		return
	}
	if err := s.guard.MarkFirstByte(meta.budget, meta.requestID); err != nil {
		s.log.Warn("budget mark first byte failed", "budget", meta.budget, "request_id", meta.requestID, "err", err)
	}
}

func cloneRequest(req map[string]any) map[string]any {
	out := make(map[string]any, len(req)+1)
	for k, v := range req {
		out[k] = v
	}
	if opts, ok := req["stream_options"].(map[string]any); ok {
		copied := make(map[string]any, len(opts)+1)
		for k, v := range opts {
			copied[k] = v
		}
		out["stream_options"] = copied
	}
	return out
}

func (s *Server) runCandidate(st *serverState, ctx context.Context, w http.ResponseWriter, prov *config.Provider, key string, mdl *config.Model, req map[string]any, stream bool, meta responseMeta, remaining time.Duration) candidateOutcome {
	attemptDeadline := time.Time{}
	if remaining > 0 {
		attemptDeadline = time.Now().Add(remaining)
	}
	if sem := st.provSem[meta.chosen.provider]; sem != nil {
		waitStart := time.Now()
		timer := time.NewTimer(remaining)
		select {
		case sem <- struct{}{}:
			timer.Stop()
			if waited := time.Since(waitStart).Milliseconds(); waited > 0 {
				s.log.Info("provider queue wait", "provider", meta.chosen.provider, "queued_wait_ms", waited)
			}
			defer func() { <-sem }()
		case <-timer.C:
			return candidateOutcome{kind: outcomeRetryable, err: fmt.Errorf("provider %s queue wait exceeded failover deadline", meta.chosen.provider)}
		case <-ctx.Done():
			timer.Stop()
			return candidateOutcome{kind: outcomeRetryable, err: ctx.Err()}
		}
	}
	if !attemptDeadline.IsZero() {
		remaining = time.Until(attemptDeadline)
		if remaining <= 0 {
			return candidateOutcome{kind: outcomeRetryable, err: fmt.Errorf("provider %s queue wait exceeded failover deadline", meta.chosen.provider)}
		}
	}
	resp, cancel, err := s.doUpstream(st, ctx, prov, key, mdl, req, stream, remaining)
	if err != nil {
		return candidateOutcome{kind: outcomeRetryable, err: err}
	}
	defer cancel()
	defer closeBody(resp.Body)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		out := readUpstreamError(resp)
		out.ttftMS = time.Since(meta.startedAt).Milliseconds()
		return out
	}
	if stream {
		if !attemptDeadline.IsZero() {
			remaining = time.Until(attemptDeadline)
		}
		firstTimeout := time.Duration(st.cfg.Server.FirstTokenTimeoutSec) * time.Second
		if meta.maxTTFT > 0 {
			firstTimeout = meta.maxTTFT
		} else {
			if !attemptDeadline.IsZero() && remaining <= 0 {
				return candidateOutcome{kind: outcomeRetryable, err: fmt.Errorf("provider %s first token wait exceeded failover deadline", meta.chosen.provider)}
			}
			if remaining > 0 && remaining < firstTimeout {
				firstTimeout = remaining
			}
		}
		idleTimeout := time.Duration(st.cfg.Server.StreamIdleTimeoutSec) * time.Second
		if mdl.StreamIdleTimeoutSec > 0 {
			idleTimeout = time.Duration(mdl.StreamIdleTimeoutSec) * time.Second
		}
		if idleTimeout <= 0 {
			idleTimeout = defaultStreamIdleWait
		}
		so := s.relayStream(ctx, w, resp, meta, firstTimeout, idleTimeout)
		if so.beforeFirstByte && !so.wrote {
			return candidateOutcome{kind: outcomeRetryable, err: so.err}
		}
		return candidateOutcome{
			kind: outcomeSuccess, status: http.StatusOK, usage: so.usage,
			relayedBytes: so.relayedBytes, outputChars: so.outputChars, err: so.err,
			ttftMS: so.ttftMS, badToolCalls: so.badToolCalls, badToolDeltas: so.badToolDeltas, clientAbort: so.clientAbort,
			rateRemaining: resp.Header.Get("X-RateLimit-Remaining"),
			rateReset:     resp.Header.Get("X-RateLimit-Reset"),
		}
	}
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return candidateOutcome{kind: outcomeRetryable, err: err}
	}
	s.markFirstByte(meta)
	out := writeNonStream(w, resp, data, meta)
	out.rateRemaining = resp.Header.Get("X-RateLimit-Remaining")
	out.rateReset = resp.Header.Get("X-RateLimit-Reset")
	return out
}

func (s *Server) doUpstream(st *serverState, ctx context.Context, prov *config.Provider, key string, mdl *config.Model, req map[string]any, stream bool, remaining time.Duration) (*http.Response, context.CancelFunc, error) {
	cloned := cloneRequest(req)
	applyParamDialect(cloned, mdl)
	body, err := prepareUpstreamBody(cloned, mdl.UpstreamName, stream, st.cfg.UsageFallback.InjectStreamUsage() && mdl.StreamOptionsSupported())
	if err != nil {
		return nil, nil, fmt.Errorf("encode upstream request: %w", err)
	}
	callCtx := ctx
	cancel := func() {}
	var headerTimer *time.Timer
	var cancelHeader context.CancelFunc
	if !stream {
		timeout := time.Duration(prov.TimeoutSec) * time.Second
		if remaining > 0 && remaining < timeout {
			timeout = remaining
		}
		var cancelTimeout context.CancelFunc
		callCtx, cancelTimeout = context.WithTimeout(ctx, timeout)
		cancel = cancelTimeout
	} else if remaining > 0 {
		// Streams must not wait past the shared failover deadline for response
		// headers; cancel only that wait, then leave the body stream open.
		callCtx, cancelHeader = context.WithCancel(ctx)
		headerTimer = time.AfterFunc(remaining, cancelHeader)
		cancel = func() {
			headerTimer.Stop()
			cancelHeader()
		}
	}
	httpReq, err := http.NewRequestWithContext(callCtx, http.MethodPost, prov.BaseURL+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		cancel()
		return nil, nil, fmt.Errorf("build upstream request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if key != "" {
		httpReq.Header.Set("Authorization", "Bearer "+key)
	}
	if stream {
		httpReq.Header.Set("Accept", "text/event-stream")
	} else {
		httpReq.Header.Set("Accept", "application/json")
	}
	resp, err := s.clientFor(prov).Do(httpReq)
	if headerTimer != nil {
		stopped := headerTimer.Stop()
		if !stopped && ctx.Err() == nil {
			cancel()
			if resp != nil {
				closeBody(resp.Body)
			}
			return nil, nil, fmt.Errorf("upstream request: %w (header wait exceeded failover deadline)", context.DeadlineExceeded)
		}
	}
	if err != nil {
		cancel()
		if cancelHeader != nil && ctx.Err() == nil && callCtx.Err() != nil {
			return nil, nil, fmt.Errorf("upstream request: %w (header wait exceeded failover deadline)", context.DeadlineExceeded)
		}
		return nil, nil, fmt.Errorf("upstream request: %w", err)
	}
	return resp, cancel, nil
}

func readUpstreamError(resp *http.Response) candidateOutcome {
	// NOERR: a truncated error body still helps diagnostics; status/headers stay authoritative.
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxUpstreamErrorBytes))
	return candidateOutcome{
		kind:        outcomeUpstreamError,
		status:      resp.StatusCode,
		body:        body,
		contentType: resp.Header.Get("Content-Type"),
		retryAfter:  resp.Header.Get("Retry-After"),
	}
}

func writeNonStream(w http.ResponseWriter, resp *http.Response, data []byte, meta responseMeta) candidateOutcome {
	ct := resp.Header.Get("Content-Type")
	if ct == "" {
		ct = "application/json"
	}
	setLibrewrapHeaders(w, meta.chosen, meta.attempts, meta.cost)
	w.Header().Set("Content-Type", ct)
	if ttft := time.Since(meta.startedAt).Milliseconds(); ttft > 0 {
		w.Header().Set("X-Librewrap-TTFT-Ms", strconv.FormatInt(ttft, 10))
	}
	w.WriteHeader(http.StatusOK)
	n, err := w.Write(data)
	return candidateOutcome{
		kind: outcomeSuccess, status: http.StatusOK, usage: parseUsageFromJSON(data),
		relayedBytes: n, err: err, ttftMS: time.Since(meta.startedAt).Milliseconds(),
		badToolCalls: badToolCallsInJSON(data), clientAbort: err != nil,
	}
}

func writeUpstreamError(w http.ResponseWriter, status int, body []byte, contentType string) {
	if len(body) == 0 {
		writeAPIError(w, status, "upstream_error", "upstream_error", "upstream returned an error")
		return
	}
	if contentType == "" {
		contentType = "application/json"
	}
	w.Header().Set("Content-Type", contentType)
	w.WriteHeader(status)
	// NOERR: headers are already sent; the client connection carries any failure.
	_, _ = w.Write(body)
}

func closeBody(body io.Closer) {
	// NOERR: body close errors are not actionable; read errors are handled by the caller.
	_ = body.Close()
}

type streamOutcome struct {
	beforeFirstByte bool
	wrote           bool
	usage           *usageInfo
	relayedBytes    int
	outputChars     int
	ttftMS          int64
	badToolCalls    int
	badToolDeltas   int
	clientAbort     bool
	err             error
}

func (p *ssePump) finish() streamOutcome {
	p.out.badToolCalls = p.tools.invalidCount()
	p.out.badToolDeltas = p.tools.missingIDNameCount()
	return p.out
}

type firstLineRead struct {
	pre  []byte
	line []byte
	err  error
}

type ssePump struct {
	w       http.ResponseWriter
	flusher http.Flusher
	out     streamOutcome
	tools   *toolAccumulator
}

func newSSEPump(w http.ResponseWriter) *ssePump {
	flusher, _ := w.(http.Flusher)
	return &ssePump{w: w, flusher: flusher, tools: &toolAccumulator{}}
}

func (p *ssePump) writeHeader() {
	h := p.w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no")
	p.w.WriteHeader(http.StatusOK)
	p.out.wrote = true
	if p.flusher != nil {
		p.flusher.Flush()
	}
}

func (p *ssePump) writeLine(line []byte) bool {
	if len(line) == 0 {
		return true
	}
	p.tools.observe(line)
	if _, err := p.w.Write(line); err != nil {
		p.out.err = err
		p.out.clientAbort = true
		return false
	}
	p.out.relayedBytes += len(line)
	p.out.outputChars += sseOutputChars(line)
	if u := parseUsageFromSSELine(line); u != nil {
		p.out.usage = u
	}
	if p.flusher != nil {
		p.flusher.Flush()
	}
	return true
}

type sseLineResult struct {
	line []byte
	err  error
}

func (s *Server) relayStream(ctx context.Context, w http.ResponseWriter, resp *http.Response, meta responseMeta, firstTimeout, idleTimeout time.Duration) streamOutcome {
	br := bufio.NewReaderSize(resp.Body, sseReadBufferBytes)
	fr, err := waitForFirstSSE(ctx, resp, br, firstTimeout)
	if err != nil {
		return streamOutcome{beforeFirstByte: true, err: err}
	}
	s.markFirstByte(meta)
	pump := newSSEPump(w)
	setLibrewrapHeaders(w, meta.chosen, meta.attempts, meta.cost)
	pump.out.ttftMS = time.Since(meta.startedAt).Milliseconds()
	if pump.out.ttftMS > 0 {
		w.Header().Set("X-Librewrap-TTFT-Ms", strconv.FormatInt(pump.out.ttftMS, 10))
	}
	pump.writeHeader()
	if !pump.writeLine(fr.pre) || !pump.writeLine(fr.line) {
		return pump.finish()
	}
	// Read subsequent SSE lines in a goroutine so each chunk can be guarded by
	// the stream idle timeout without imposing a total stream deadline.
	lines := make(chan sseLineResult, 1) // buffered: reader never blocks after return
	done := make(chan struct{})
	defer close(done)
	// Lifecycle: exits after one terminal send to lines or when done is closed.
	go func() {
		for {
			line, rerr := br.ReadBytes('\n')
			select {
			case lines <- sseLineResult{line: line, err: rerr}:
			case <-done:
				return
			}
			if rerr != nil {
				return
			}
		}
	}()
	idle := time.NewTimer(idleTimeout)
	defer idle.Stop()
	for {
		select {
		case <-ctx.Done():
			pump.out.err = ctx.Err()
			pump.out.clientAbort = true
			closeBody(resp.Body)
			return pump.finish()
		case <-idle.C:
			pump.out.err = fmt.Errorf("upstream stream idle timeout after %s", idleTimeout)
			closeBody(resp.Body)
			return pump.finish()
		case lr := <-lines:
			if !idle.Stop() {
				select {
				case <-idle.C:
				default:
				}
			}
			if len(lr.line) > 0 && !pump.writeLine(lr.line) {
				return pump.finish()
			}
			if lr.err != nil {
				if lr.err != io.EOF {
					pump.out.err = lr.err
				}
				return pump.finish()
			}
			idle.Reset(idleTimeout)
		}
	}
}

type sseLineKind int

const (
	sseLineIgnore sseLineKind = iota
	sseLineReasoning
	sseLineFirstToken
)

// classifySSELine separates reasoning-only deltas from the first substantive
// token (content, refusal or tool-call data). Reasoning chunks are heartbeats
// that keep a thinking model alive without completing the first-token wait.
func classifySSELine(line []byte) sseLineKind {
	if !isMeaningfulSSELine(line) {
		return sseLineIgnore
	}
	t := bytes.TrimSpace(line)
	payload := bytes.TrimSpace(t[len("data:"):])
	var chunk sseOutputChunk
	if err := json.Unmarshal(payload, &chunk); err != nil {
		return sseLineFirstToken
	}
	reasoning := false
	for _, choice := range chunk.Choices {
		d := choice.Delta
		if d.Content != "" || d.Refusal != "" {
			return sseLineFirstToken
		}
		for _, tc := range d.ToolCalls {
			if tc.ID != "" || tc.Function.Name != "" || tc.Function.Arguments != "" {
				return sseLineFirstToken
			}
		}
		if d.ReasoningContent != "" {
			reasoning = true
		}
	}
	if reasoning {
		return sseLineReasoning
	}
	return sseLineFirstToken
}

func waitForFirstSSE(ctx context.Context, resp *http.Response, br *bufio.Reader, timeout time.Duration) (firstLineRead, error) {
	if timeout <= 0 {
		timeout = defaultFirstTokenWait
	}
	heartbeat := make(chan struct{})
	resultCh := make(chan firstLineRead, 1)
	done := make(chan struct{})
	defer close(done)
	// Lifecycle: exits after sending one result (first substantive line or read error)
	// or when done is closed after the wait returns. It never prefetches past the
	// first substantive line, so the relay reader sees the remaining bytes.
	go func() {
		var pre []byte
		for {
			line, err := br.ReadBytes('\n')
			if len(line) > 0 {
				switch classifySSELine(line) {
				case sseLineReasoning:
					pre = append(pre, line...)
					if err == nil {
						select {
						case heartbeat <- struct{}{}:
						case <-done:
							return
						}
						continue
					}
				case sseLineIgnore:
					pre = append(pre, line...)
					if err == nil {
						continue
					}
				case sseLineFirstToken:
					select {
					case resultCh <- firstLineRead{pre: pre, line: line}:
					case <-done:
					}
					return
				}
			}
			if err != nil {
				if err == io.EOF && len(line) == 0 {
					err = io.ErrUnexpectedEOF
				}
				select {
				case resultCh <- firstLineRead{pre: pre, err: err}:
				case <-done:
				}
				return
			}
		}
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	resetTimer := func() {
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(timeout)
	}
	for {
		select {
		case <-ctx.Done():
			closeBody(resp.Body)
			return firstLineRead{}, ctx.Err()
		case <-timer.C:
			// Closing the body unblocks the reader goroutine.
			closeBody(resp.Body)
			return firstLineRead{}, fmt.Errorf("upstream first token timeout after %s", timeout)
		case <-heartbeat:
			resetTimer()
		case fr := <-resultCh:
			if len(fr.line) == 0 {
				if fr.err == nil {
					fr.err = io.ErrUnexpectedEOF
				}
				return firstLineRead{}, fmt.Errorf("upstream stream ended before first data chunk: %w", fr.err)
			}
			return fr, nil
		}
	}
}

func isMeaningfulSSELine(line []byte) bool {
	t := bytes.TrimSpace(line)
	if len(t) == 0 || t[0] == ':' {
		return false
	}
	if !bytes.HasPrefix(t, []byte("data:")) {
		return false
	}
	payload := bytes.TrimSpace(t[len("data:"):])
	if len(payload) == 0 || bytes.Equal(payload, []byte("[DONE]")) {
		return false
	}
	return true
}
