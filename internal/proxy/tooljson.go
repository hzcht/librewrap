package proxy

import (
	"encoding/json"
	"strings"
)

const maxToolAccumulatorBytes = 1 << 20

type toolCallMessage struct {
	Choices []struct {
		Message struct {
			ToolCalls []struct {
				Function struct {
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"message"`
	} `json:"choices"`
}

// badToolCallsInJSON counts tool_calls whose function.arguments is not valid JSON
// in a non-streaming completion. Responses are never modified.
func badToolCallsInJSON(data []byte) int {
	var msg toolCallMessage
	if err := json.Unmarshal(data, &msg); err != nil {
		return 0
	}
	invalid := 0
	for _, ch := range msg.Choices {
		for _, tc := range ch.Message.ToolCalls {
			if !json.Valid([]byte(tc.Function.Arguments)) {
				invalid++
			}
		}
	}
	return invalid
}

// toolAccumulator assembles streamed tool_call argument deltas in memory to
// detect malformed JSON after the stream ends, without delaying any chunk.
type toolAccumulator struct {
	parts         map[int]*strings.Builder
	totalBytes    int
	truncated     bool
	seenIndex     map[int]bool
	missingIDName int
}

func (a *toolAccumulator) observe(line []byte) {
	if a.truncated {
		return
	}
	trimmed := strings.TrimSpace(string(line))
	if !strings.HasPrefix(trimmed, "data:") {
		return
	}
	payload := strings.TrimSpace(strings.TrimPrefix(trimmed, "data:"))
	if payload == "" || payload == "[DONE]" {
		return
	}
	var chunk sseOutputChunk
	if err := json.Unmarshal([]byte(payload), &chunk); err != nil {
		return
	}
	for _, choice := range chunk.Choices {
		for i, tc := range choice.Delta.ToolCalls {
			idx := i
			if tc.Index != nil {
				idx = *tc.Index
			}
			if a.seenIndex == nil {
				a.seenIndex = map[int]bool{}
			}
			if !a.seenIndex[idx] {
				a.seenIndex[idx] = true
				if tc.ID == "" || tc.Function.Name == "" {
					a.missingIDName++
				}
			}
			if tc.Function.Arguments == "" {
				continue
			}
			if a.parts == nil {
				a.parts = map[int]*strings.Builder{}
			}
			b := a.parts[idx]
			if b == nil {
				b = &strings.Builder{}
				a.parts[idx] = b
			}
			a.totalBytes += len(tc.Function.Arguments)
			if a.totalBytes > maxToolAccumulatorBytes {
				a.truncated = true
				a.parts = nil
				return
			}
			_, _ = b.WriteString(tc.Function.Arguments)
		}
	}
}

// missingIDNameCount counts tool call indexes whose first streamed delta
// lacked an id or function name, which breaks strict OpenAI clients.
func (a *toolAccumulator) missingIDNameCount() int {
	return a.missingIDName
}

// invalidCount returns 0 if accumulation was capped, to avoid false positives.
func (a *toolAccumulator) invalidCount() int {
	if a.truncated {
		return 0
	}
	invalid := 0
	for _, b := range a.parts {
		if !json.Valid([]byte(b.String())) {
			invalid++
		}
	}
	return invalid
}
