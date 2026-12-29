package proxy

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestRedactErrorBodyPatterns(t *testing.T) {
	secret := "arbitrary-secret-value-123456"
	body := []byte(`{"error":{"message":"bad auth Authorization: Bearer abc.def-123 and sk-testkey12345 and ` + secret + `","api_key":"plain-secret","authorization":"Bearer another-secret","count":42}}`)
	got := string(redactErrorBody(body, secret))
	for _, leak := range []string{"abc.def-123", "sk-testkey12345", secret, "plain-secret", "another-secret"} {
		if strings.Contains(got, leak) {
			t.Fatalf("redaction leaked %q: %s", leak, got)
		}
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(got), &parsed); err != nil {
		t.Fatalf("redacted JSON invalid: %v\n%s", err, got)
	}
	if !strings.Contains(got, `"count":42`) {
		t.Fatalf("non-secret JSON field changed: %s", got)
	}
	if plain := []byte("all good"); string(redactErrorBody(plain)) != "all good" {
		t.Fatal("body without secrets changed")
	}
	if empty := redactErrorBody(nil); empty != nil {
		t.Fatalf("empty body = %v", empty)
	}
}

func TestUpstreamErrorBodyRedactionOnlyOnError(t *testing.T) {
	var upstreamBody atomic.Value
	upstreamBody.Store("success")
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if upstreamBody.Load().(string) == "error" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = fmt.Fprintf(w, `{"error":{"message":"invalid key %s; Authorization: Bearer %s","api_key":"%s"}}`,
				r.Header.Get("Authorization"), strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), "flow-key")
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"Bearer flow-key is plain content"}}]}`))
	}))
	defer upstream.Close()
	yaml := fmt.Sprintf(`
version: "1"
budget_guard:
  currency: RUB
  limits: {daily: 10, monthly: 100}
providers:
  p:
    base_url: %q
    api_key: "${FLOW_KEY}"
    models:
      m: {upstream_name: "m"}
aliases:
  a/one:
    type: pool
    sticky: {enabled: false}
    pool: [{provider: p, model: m}]
`, upstream.URL)
	srv, _, _ := newFlowProxy(t, yaml)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	upstreamBody.Store("error")
	resp, body := doChat(t, ts.URL, `{"model":"a/one","messages":[{"role":"user","content":"hi"}]}`, nil)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status=%d body=%s", resp.StatusCode, body)
	}
	text := string(body)
	for _, leak := range []string{"flow-key", "Bearer flow-key"} {
		if strings.Contains(text, leak) {
			t.Fatalf("upstream error leaked %q: %s", leak, text)
		}
	}
	if !strings.Contains(text, "[REDACTED]") {
		t.Fatalf("error body missing redaction marker: %s", text)
	}
	if !json.Valid(body) {
		t.Fatalf("redacted error body is not valid JSON: %s", text)
	}

	upstreamBody.Store("success")
	resp, body = doChat(t, ts.URL, `{"model":"a/one","messages":[{"role":"user","content":"hi"}]}`, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("success status=%d body=%s", resp.StatusCode, body)
	}
	if !strings.Contains(string(body), "Bearer flow-key is plain content") {
		t.Fatalf("success body was modified: %s", body)
	}
}
