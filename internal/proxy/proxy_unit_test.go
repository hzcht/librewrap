package proxy

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hzcht/librewrap/internal/config"
)

func TestWriteJSONMarshalError(t *testing.T) {
	rec := httptest.NewRecorder()
	writeJSON(rec, http.StatusOK, make(chan int))
	if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), "internal_error") {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestPinExpiryAndLookupBranches(t *testing.T) {
	paid := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer paid.Close()
	srv, _ := newTestProxy(t, paid.URL, paid.URL, paid.URL, "priority", false, 10)

	srv.pinWithLineage("a", "s1", "p", "m", -time.Second, nil)
	if got := srv.pinnedRefFor("a", "s1", nil); got != "" {
		t.Fatalf("expired pin returned %q", got)
	}
	srv.pinWithLineage("a", "s2", "p", "m", time.Minute, nil)
	srv.pinWithLineage("a", "", "p", "m", time.Minute, nil)
	if got := srv.pinnedRefFor("a", "s2", nil); got != "p\x00m" {
		t.Fatalf("valid pin = %q", got)
	}
	if got := srv.pinnedRefFor("a", "missing", nil); got != "" {
		t.Fatalf("missing pin = %q", got)
	}
	if got := srv.pinnedRefFor("a", "", nil); got != "" {
		t.Fatalf("empty session pin = %q", got)
	}
	if srv.log == nil {
		t.Fatal("default logger not set")
	}
	if New(srv.cfg, srv.guard, nil).log == nil {
		t.Fatal("nil logger fallback failed")
	}
}

func TestLimitAttemptsBranches(t *testing.T) {
	cands := []candidate{{provider: "p1", model: "m1"}, {provider: "p2", model: "m2"}, {provider: "p3", model: "m3"}}
	if got := limitAttempts(cands, config.FallbackPolicy{}); len(got) != 3 {
		t.Fatalf("default attempts = %d", len(got))
	}
	off := false
	if got := limitAttempts(cands, config.FallbackPolicy{Enabled: &off}); len(got) != 1 {
		t.Fatalf("disabled fallback attempts = %d", len(got))
	}
	zero, neg, many := 0, -1, 5
	for _, tc := range []struct {
		retries int
		want    int
	}{{zero, 1}, {neg, 1}, {many, 3}} {
		got := limitAttempts(cands, config.FallbackPolicy{MaxRetries: &tc.retries})
		if len(got) != tc.want {
			t.Fatalf("retries=%d attempts=%d want %d", tc.retries, len(got), tc.want)
		}
	}
}

func TestPrepareUpstreamBodyBranches(t *testing.T) {
	req := map[string]any{"stream_options": map[string]any{"foo": "bar"}}
	body, err := prepareUpstreamBody(req, "up", true, true)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatal(err)
	}
	so := decoded["stream_options"].(map[string]any)
	if so["include_usage"] != true || so["foo"] != "bar" || decoded["model"] != "up" {
		t.Fatalf("decoded = %#v", decoded)
	}
	absent := map[string]any{}
	body, _ = prepareUpstreamBody(absent, "up", true, true)
	if !strings.Contains(string(body), `"include_usage":true`) {
		t.Fatalf("stream_options not injected: %s", body)
	}
	weird := map[string]any{"stream_options": "weird"}
	body, _ = prepareUpstreamBody(weird, "up", true, true)
	if !strings.Contains(string(body), `"stream_options":"weird"`) {
		t.Fatalf("non-map stream_options must be preserved: %s", body)
	}
	plain := map[string]any{}
	body, _ = prepareUpstreamBody(plain, "up", false, true)
	if strings.Contains(string(body), "stream_options") {
		t.Fatalf("non-stream must not inject stream_options: %s", body)
	}
	if _, err := prepareUpstreamBody(map[string]any{"bad": make(chan int)}, "up", false, false); err == nil {
		t.Fatal("marshal error expected for channel value")
	}
}

func TestRequestMaxOutputTokensBranches(t *testing.T) {
	cases := []struct {
		name string
		req  map[string]any
		want int
	}{
		{"number", map[string]any{"max_tokens": json.Number("12")}, 12},
		{"bad number", map[string]any{"max_tokens": json.Number("bad")}, 99},
		{"float", map[string]any{"max_tokens": float64(500)}, 500},
		{"completion wins", map[string]any{"max_completion_tokens": json.Number("7"), "max_tokens": json.Number("9")}, 7},
		{"zero ignored", map[string]any{"max_tokens": json.Number("0")}, 99},
		{"string ignored", map[string]any{"max_tokens": "42"}, 99},
		{"absent", map[string]any{}, 99},
	}
	for _, tc := range cases {
		if got := requestMaxOutputTokens(tc.req, 99); got != tc.want {
			t.Fatalf("%s: got %d want %d", tc.name, got, tc.want)
		}
	}
}

func TestConversationFingerprintEdgeCases(t *testing.T) {
	if got := conversationFingerprint(map[string]any{}); got != "" {
		t.Fatalf("empty request fingerprint = %q", got)
	}
	noUser := map[string]any{"messages": []any{
		map[string]any{"role": "system", "content": "s"},
		"not-a-map",
		map[string]any{"role": "assistant", "content": "a"},
	}}
	if got := conversationFingerprint(noUser); got != "" {
		t.Fatalf("no-user fingerprint = %q", got)
	}
	badContent := map[string]any{"messages": []any{
		map[string]any{"role": "user", "content": make(chan int)},
	}}
	if got := conversationFingerprint(badContent); got != "" {
		t.Fatalf("unmarshalable content fingerprint = %q", got)
	}
}

func TestSSEAndUsageHelpers(t *testing.T) {
	if isMeaningfulSSELine([]byte("\n")) || isMeaningfulSSELine([]byte(": ping\n")) || isMeaningfulSSELine([]byte("event: x\n")) {
		t.Fatal("non-data lines must not be meaningful")
	}
	if isMeaningfulSSELine([]byte("data:\n")) || isMeaningfulSSELine([]byte("data: [DONE]\n")) {
		t.Fatal("empty/[DONE] data must not be meaningful")
	}
	if !isMeaningfulSSELine([]byte("data: {\"x\":1}\r\n")) {
		t.Fatal("data chunk must be meaningful")
	}
	if parseUsageFromSSELine([]byte("event: x\n")) != nil ||
		parseUsageFromSSELine([]byte("data:\n")) != nil ||
		parseUsageFromSSELine([]byte("data: [DONE]\n")) != nil ||
		parseUsageFromSSELine([]byte("data: {bad\n")) != nil ||
		parseUsageFromSSELine([]byte(`data: {"choices":[]}`+"\n")) != nil ||
		parseUsageFromSSELine([]byte(`data: {"usage":{"prompt_tokens":0,"completion_tokens":0}}`+"\n")) != nil {
		t.Fatal("invalid SSE lines must yield nil usage")
	}
	u := parseUsageFromSSELine([]byte(`data: {"usage":{"prompt_tokens":3,"completion_tokens":4}}` + "\n"))
	if u == nil || u.PromptTokens != 3 || u.CompletionTokens != 4 {
		t.Fatalf("usage = %+v", u)
	}
	if parseUsageFromJSON([]byte("{bad")) != nil || parseUsageFromJSON([]byte(`{"choices":[]}`)) != nil {
		t.Fatal("invalid/usage-less JSON must yield nil usage")
	}
}
