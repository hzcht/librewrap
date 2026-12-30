package probe

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"text/tabwriter"
	"time"

	"github.com/hzcht/librewrap/internal/config"
	"github.com/hzcht/librewrap/internal/netx"
)

const (
	// StatusOK means the probe received a 2xx response.
	StatusOK = "ok"
	// StatusError means the request failed or returned a non-2xx status.
	StatusError = "error"
	// StatusSkipped means the model was not probed (paid models are skipped).
	StatusSkipped = "skipped"

	maxConcurrentProbes = 4
	maxResponseDrain    = 256 << 10
	maxStreamBytes      = 1 << 20
	defaultProbeTimeout = 60 * time.Second
)

// Options toggles the extended probe modes. The zero value runs the legacy
// minimal "ping" check.
type Options struct {
	// Tools sends realistic tool definitions and requires a valid tool call
	// with JSON-parseable arguments.
	Tools bool
	// Stream requests SSE with stream_options.include_usage and requires at
	// least one meaningful data chunk; TTFT is recorded.
	Stream bool
}

// Result is the outcome of probing one configured provider/model pair.
type Result struct {
	Provider     string `json:"provider"`
	Model        string `json:"model"`
	UpstreamName string `json:"upstream_name"`
	Status       string `json:"status"`
	HTTPStatus   int    `json:"http_status,omitempty"`
	LatencyMS    int64  `json:"latency_ms"`
	TTFTMS       int64  `json:"ttft_ms,omitempty"`
	Error        string `json:"error,omitempty"`
}

type target struct {
	provider string
	model    string
	cfg      *config.Provider
	mdl      *config.Model
}

// probeToolSchemas are small realistic tool definitions used by the tools
// probe mode to check that a model emits parseable tool calls.
var probeToolSchemas = []map[string]any{
	{
		"type": "function",
		"function": map[string]any{
			"name":        "read_file",
			"description": "Read a UTF-8 text file from the workspace.",
			"parameters": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path": map[string]any{"type": "string", "description": "Workspace-relative file path."},
				},
				"required":             []string{"path"},
				"additionalProperties": false,
			},
		},
	},
	{
		"type": "function",
		"function": map[string]any{
			"name":        "bash",
			"description": "Run a shell command in the workspace.",
			"parameters": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"command": map[string]any{"type": "string", "description": "Command to execute."},
				},
				"required":             []string{"command"},
				"additionalProperties": false,
			},
		},
	},
	{
		"type": "function",
		"function": map[string]any{
			"name":        "edit",
			"description": "Replace one exact string in a file.",
			"parameters": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path":       map[string]any{"type": "string"},
					"old_string": map[string]any{"type": "string"},
					"new_string": map[string]any{"type": "string"},
				},
				"required":             []string{"path", "old_string", "new_string"},
				"additionalProperties": false,
			},
		},
	},
}

// Run probes every configured zero-cost model using bounded concurrency and
// returns results in deterministic provider/model order. Paid models yield a
// skipped result. A nil client uses a default HTTP client per provider route.
func Run(ctx context.Context, cfg *config.Config, client *http.Client) []Result {
	return RunWithOptions(ctx, cfg, client, Options{})
}

// RunWithOptions is Run with explicit probe mode options.
func RunWithOptions(ctx context.Context, cfg *config.Config, client *http.Client, opts Options) []Result {
	if cfg == nil {
		return []Result{}
	}
	clients := map[*config.Provider]*http.Client{}
	if client == nil {
		for _, p := range cfg.Providers {
			if p == nil {
				continue
			}
			clients[p] = &http.Client{Transport: netx.Transport(cfg.ProxyFor(p), 0)}
		}
	}
	targets := collectTargets(cfg)
	results := make([]Result, len(targets))
	sem := make(chan struct{}, maxConcurrentProbes)
	var wg sync.WaitGroup
	for i, t := range targets {
		if t.mdl.Paid() {
			results[i] = Result{
				Provider: t.provider, Model: t.model, UpstreamName: t.mdl.UpstreamName,
				Status: StatusSkipped, Error: "paid model skipped (zero-cost probe only)",
			}
			continue
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(idx int, tg target) {
			defer wg.Done()
			defer func() { <-sem }()
			c := client
			if c == nil {
				c = clients[tg.cfg]
			}
			if c == nil {
				c = http.DefaultClient
			}
			results[idx] = probeOne(ctx, c, tg, opts)
		}(i, t)
	}
	wg.Wait()
	return results
}

func collectTargets(cfg *config.Config) []target {
	targets := make([]target, 0)
	for _, pname := range slices.Sorted(maps.Keys(cfg.Providers)) {
		p := cfg.Providers[pname]
		if p == nil {
			continue
		}
		for _, mname := range slices.Sorted(maps.Keys(p.Models)) {
			m := p.Models[mname]
			if m == nil {
				continue
			}
			targets = append(targets, target{provider: pname, model: mname, cfg: p, mdl: m})
		}
	}
	return targets
}

func probePayload(t target, opts Options) map[string]any {
	payload := map[string]any{
		"model":  t.mdl.UpstreamName,
		"stream": opts.Stream,
	}
	switch {
	case opts.Tools:
		payload["messages"] = []map[string]string{{
			"role":    "user",
			"content": `Call the read_file tool with path "README.md" now. Do not answer in plain text.`,
		}}
		payload["tools"] = probeToolSchemas
		payload["tool_choice"] = "auto"
		payload["max_tokens"] = 256
	case opts.Stream:
		payload["messages"] = []map[string]string{{"role": "user", "content": "ping"}}
		payload["max_tokens"] = 16
	default:
		payload["messages"] = []map[string]string{{"role": "user", "content": "ping"}}
		payload["max_tokens"] = 1
	}
	if opts.Stream {
		payload["stream_options"] = map[string]any{"include_usage": true}
	}
	return payload
}

func probeOne(ctx context.Context, client *http.Client, t target, opts Options) Result {
	res := Result{Provider: t.provider, Model: t.model, UpstreamName: t.mdl.UpstreamName, Status: StatusError}
	timeout := time.Duration(t.cfg.TimeoutSec) * time.Second
	if timeout <= 0 {
		timeout = defaultProbeTimeout
	}
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	payload, err := json.Marshal(probePayload(t, opts))
	if err != nil {
		res.Error = fmt.Sprintf("encode probe request: %v", err)
		return res
	}
	req, err := http.NewRequestWithContext(callCtx, http.MethodPost, t.cfg.BaseURL+"/chat/completions", bytes.NewReader(payload))
	if err != nil {
		res.Error = fmt.Sprintf("build probe request: %v", err)
		return res
	}
	req.Header.Set("Content-Type", "application/json")
	if opts.Stream {
		req.Header.Set("Accept", "text/event-stream")
	} else {
		req.Header.Set("Accept", "application/json")
	}
	key := t.cfg.APIKey
	if keys := t.cfg.EffectiveAPIKeys(); len(keys) > 0 {
		key = keys[0]
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		res.LatencyMS = time.Since(start).Milliseconds()
		res.Error = err.Error()
		return res
	}
	defer func() {
		// NOERR: body close errors are not actionable after the probe result is known.
		_ = resp.Body.Close()
	}()
	res.HTTPStatus = resp.StatusCode
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		// NOERR: drain errors are irrelevant for a non-2xx status probe.
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxResponseDrain))
		res.LatencyMS = time.Since(start).Milliseconds()
		res.Error = httpStatusError(resp.StatusCode)
		return res
	}
	if opts.Stream {
		probeStream(resp.Body, &res, start, opts)
		return res
	}
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxResponseDrain))
	res.LatencyMS = time.Since(start).Milliseconds()
	if readErr != nil {
		res.Error = fmt.Sprintf("read probe response: %v", readErr)
		return res
	}
	if opts.Tools {
		if err := validateToolCallsBody(body); err != nil {
			res.Error = err.Error()
			return res
		}
	}
	res.Status = StatusOK
	return res
}

func validateToolCallsBody(body []byte) error {
	var parsed struct {
		Choices []struct {
			Message struct {
				ToolCalls []struct {
					Function struct {
						Name      string `json:"name"`
						Arguments string `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return fmt.Errorf("invalid JSON response: %w", err)
	}
	total := 0
	for _, ch := range parsed.Choices {
		for _, tc := range ch.Message.ToolCalls {
			total++
			if !json.Valid([]byte(tc.Function.Arguments)) {
				return fmt.Errorf("invalid tool call arguments for %q", tc.Function.Name)
			}
		}
	}
	if total == 0 {
		return fmt.Errorf("no tool calls returned")
	}
	return nil
}

type streamToolCall struct {
	id   strings.Builder
	name strings.Builder
	args strings.Builder
}

func probeStream(body io.Reader, res *Result, start time.Time, opts Options) {
	br := bufio.NewReaderSize(body, 32<<10)
	seenData := false
	var readErr error
	var calls []*streamToolCall
	var totalBytes int
	for {
		line, err := br.ReadBytes('\n')
		totalBytes += len(line)
		if trimmed := strings.TrimSpace(string(line)); strings.HasPrefix(trimmed, "data:") {
			payload := strings.TrimSpace(strings.TrimPrefix(trimmed, "data:"))
			if payload != "" && payload != "[DONE]" {
				if !seenData {
					seenData = true
					res.TTFTMS = time.Since(start).Milliseconds()
				}
				if perr := accumulateStreamChunk([]byte(payload), &calls); perr != nil && readErr == nil {
					readErr = perr
				}
			}
			if payload == "[DONE]" {
				break
			}
		}
		if err != nil {
			if err != io.EOF && readErr == nil {
				readErr = err
			}
			break
		}
		if totalBytes > maxStreamBytes {
			if readErr == nil {
				readErr = fmt.Errorf("probe stream exceeded %d bytes", maxStreamBytes)
			}
			break
		}
	}
	res.LatencyMS = time.Since(start).Milliseconds()
	if readErr != nil {
		res.Error = fmt.Sprintf("read probe stream: %v", readErr)
		return
	}
	if !seenData {
		res.Error = "no SSE data chunk received"
		return
	}
	if opts.Tools {
		if len(calls) == 0 {
			res.Error = "no tool calls returned"
			return
		}
		for _, tc := range calls {
			if !json.Valid([]byte(tc.args.String())) {
				res.Error = fmt.Sprintf("invalid tool call arguments for %q", tc.name.String())
				return
			}
		}
	}
	res.Status = StatusOK
}

func accumulateStreamChunk(payload []byte, calls *[]*streamToolCall) error {
	var chunk struct {
		Choices []struct {
			Delta struct {
				ToolCalls []struct {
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
	if err := json.Unmarshal(payload, &chunk); err != nil {
		return fmt.Errorf("invalid SSE chunk JSON: %w", err)
	}
	for _, ch := range chunk.Choices {
		for pos, delta := range ch.Delta.ToolCalls {
			idx := pos
			if delta.Index != nil && *delta.Index >= 0 {
				idx = *delta.Index
			}
			for len(*calls) <= idx {
				*calls = append(*calls, &streamToolCall{})
			}
			tc := (*calls)[idx]
			tc.id.WriteString(delta.ID)
			tc.name.WriteString(delta.Function.Name)
			tc.args.WriteString(delta.Function.Arguments)
		}
	}
	return nil
}

func httpStatusError(status int) string {
	text := strings.TrimSpace(http.StatusText(status))
	if text == "" {
		return fmt.Sprintf("HTTP %d", status)
	}
	return fmt.Sprintf("HTTP %d %s", status, text)
}

// WriteJSON encodes results as indented JSON.
func WriteJSON(w io.Writer, results []Result) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	if err := enc.Encode(results); err != nil {
		return fmt.Errorf("encode probe results: %w", err)
	}
	return nil
}

// WriteTable writes results as an aligned text table with a summary line.
func WriteTable(w io.Writer, results []Result) error {
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	write := func(format string, args ...any) error {
		if _, err := fmt.Fprintf(tw, format, args...); err != nil {
			return fmt.Errorf("write probe table: %w", err)
		}
		return nil
	}
	if err := write("PROVIDER\tMODEL\tSTATUS\tHTTP\tLATENCY\tTTFT\tERROR\n"); err != nil {
		return err
	}
	okCount, errCount, skipped := 0, 0, 0
	for _, r := range results {
		httpStatus := "-"
		if r.HTTPStatus > 0 {
			httpStatus = fmt.Sprintf("%d", r.HTTPStatus)
		}
		ttft := "-"
		if r.TTFTMS > 0 {
			ttft = fmt.Sprintf("%dms", r.TTFTMS)
		}
		errText := r.Error
		if errText == "" {
			errText = "-"
		}
		if err := write("%s\t%s\t%s\t%s\t%dms\t%s\t%s\n", r.Provider, r.Model, r.Status, httpStatus, r.LatencyMS, ttft, errText); err != nil {
			return err
		}
		switch r.Status {
		case StatusOK:
			okCount++
		case StatusSkipped:
			skipped++
		default:
			errCount++
		}
	}
	if err := write("summary: ok=%d error=%d skipped=%d\n", okCount, errCount, skipped); err != nil {
		return err
	}
	if err := tw.Flush(); err != nil {
		return fmt.Errorf("flush probe table: %w", err)
	}
	return nil
}
