package bench

import (
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hzcht/librewrap/internal/budget"
	"github.com/hzcht/librewrap/internal/config"
	"github.com/hzcht/librewrap/internal/proxy"
)

const chatBody = `{"model":"a/one","messages":[{"role":"user","content":"hello"}]}`

func newBenchProxy(tb testing.TB, upstreamURL string) *proxy.Server {
	tb.Helper()
	tb.Setenv("BENCH_KEY", "bench-key")
	storage := filepath.Join(tb.TempDir(), "usage.json")
	yml := fmt.Sprintf(`
version: "1"
server:
  first_token_timeout_sec: 1
pool_health:
  enabled: false
budget_guard:
  currency: RUB
  storage_path: %q
providers:
  p:
    base_url: %q
    api_key: "${BENCH_KEY}"
    timeout_sec: 5
    models:
      m: {upstream_name: m}
aliases:
  a/one:
    type: pool
    strategy: priority
    sticky: {enabled: false}
    pool: [{provider: p, model: m, priority: 1}]
`, storage, upstreamURL)
	cfg, err := config.Parse([]byte(yml))
	if err != nil {
		tb.Fatalf("parse bench config: %v", err)
	}
	guard, err := budget.New(budget.Options{
		StoragePath:  cfg.BudgetGuard.StoragePath,
		Currency:     cfg.BudgetGuard.Currency,
		DailyLimit:   cfg.BudgetGuard.Limits.Daily,
		MonthlyLimit: cfg.BudgetGuard.Limits.Monthly,
		Budgets:      cfg.BudgetGuard.BudgetConfigs(),
	})
	if err != nil {
		tb.Fatalf("bench budget: %v", err)
	}
	return proxy.New(cfg, guard, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func healthyUpstream() *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"ok"}}],"usage":{"prompt_tokens":18,"completion_tokens":1}}`)
	}))
}

func benchClient() *http.Client {
	return &http.Client{Transport: &http.Transport{
		MaxIdleConns:        256,
		MaxIdleConnsPerHost: 256,
	}}
}

func runBenchChat(b *testing.B, url string) {
	b.Helper()
	client := benchClient()
	defer client.CloseIdleConnections()
	for i := 0; i < 10; i++ {
		resp, err := client.Post(url, "application/json", strings.NewReader(chatBody))
		if err != nil {
			b.Fatalf("warmup post: %v", err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		resp, err := client.Post(url, "application/json", strings.NewReader(chatBody))
		if err != nil {
			b.Fatalf("post: %v", err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			b.Fatalf("status = %d", resp.StatusCode)
		}
	}
}

func BenchmarkDirectUpstream(b *testing.B) {
	upstream := healthyUpstream()
	defer upstream.Close()
	runBenchChat(b, upstream.URL)
}

func BenchmarkProxyOverhead(b *testing.B) {
	upstream := healthyUpstream()
	defer upstream.Close()
	srv := newBenchProxy(b, upstream.URL)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	runBenchChat(b, ts.URL+"/v1/chat/completions")
}
