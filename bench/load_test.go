package bench

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// processMemoryMB returns RSS from /proc/self/statm on Linux and falls back to
// Go runtime Sys memory on platforms without that proc file.
func processMemoryMB() float64 {
	if data, err := os.ReadFile("/proc/self/statm"); err == nil {
		fields := strings.Fields(string(data))
		if len(fields) >= 2 {
			if pages, err := strconv.ParseInt(fields[1], 10, 64); err == nil {
				return float64(pages*int64(os.Getpagesize())) / (1024 * 1024)
			}
		}
	}
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return float64(m.Sys) / (1024 * 1024)
}

type loadScenario struct {
	name        string
	body        string
	requests    int
	upstreamURL string
}

func loadScenarios(t *testing.T) []loadScenario {
	t.Helper()
	healthy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"ok"}}],"usage":{"prompt_tokens":18,"completion_tokens":1}}`)
	}))
	rateLimited := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, `{"error":{"message":"rate limited"}}`)
	}))
	stalled := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(2 * time.Second):
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"late"}}]}`)
		case <-r.Context().Done():
		}
	}))
	midBreak := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"x\"}}]}\n\n")
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	}))
	t.Cleanup(func() {
		healthy.Close()
		rateLimited.Close()
		stalled.Close()
		midBreak.Close()
	})
	streamBody := `{"model":"a/one","stream":true,"messages":[{"role":"user","content":"hello"}]}`
	return []loadScenario{
		{name: "healthy", body: chatBody, requests: 200, upstreamURL: healthy.URL},
		{name: "429", body: chatBody, requests: 120, upstreamURL: rateLimited.URL},
		{name: "stall", body: chatBody, requests: 4, upstreamURL: stalled.URL},
		{name: "mid-break", body: streamBody, requests: 80, upstreamURL: midBreak.URL},
	}
}

func percentile(sorted []time.Duration, p float64) time.Duration {
	if len(sorted) == 0 {
		return 0
	}
	idx := int(float64(len(sorted)-1) * p)
	if idx < 0 {
		idx = 0
	}
	if idx >= len(sorted) {
		idx = len(sorted) - 1
	}
	return sorted[idx]
}

func runLoadCell(t *testing.T, client *http.Client, proxyURL, body string, vus, total int) (rps, p50MS, p99MS float64) {
	t.Helper()
	jobs := make(chan struct{}, total)
	for i := 0; i < total; i++ {
		jobs <- struct{}{}
	}
	close(jobs)
	var mu sync.Mutex
	latencies := make([]time.Duration, 0, total)
	var wg sync.WaitGroup
	start := time.Now()
	for i := 0; i < vus; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range jobs {
				reqStart := time.Now()
				resp, err := client.Post(proxyURL+"/v1/chat/completions", "application/json", strings.NewReader(body))
				if err == nil {
					_, _ = io.Copy(io.Discard, resp.Body)
					_ = resp.Body.Close()
				}
				d := time.Since(reqStart)
				mu.Lock()
				latencies = append(latencies, d)
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	elapsed := time.Since(start)
	sort.Slice(latencies, func(i, j int) bool { return latencies[i] < latencies[j] })
	return float64(total) / elapsed.Seconds(),
		float64(percentile(latencies, 0.50)) / float64(time.Millisecond),
		float64(percentile(latencies, 0.99)) / float64(time.Millisecond)
}

// TestLoadMatrix measures VU -> RPS, p50/p99 and memory for healthy,
// rate-limited, stalled and mid-stream-break scenarios. It is skipped unless
// BENCH_LOAD=1 so the default test suite stays fast.
func TestLoadMatrix(t *testing.T) {
	if os.Getenv("BENCH_LOAD") == "" {
		t.Skip("set BENCH_LOAD=1 to run the load matrix")
	}
	client := benchClient()
	defer client.CloseIdleConnections()
	vusList := []int{1, 4, 16}
	for _, sc := range loadScenarios(t) {
		srv := newBenchProxy(t, sc.upstreamURL)
		ts := httptest.NewServer(srv.Handler())
		for _, vus := range vusList {
			rps, p50, p99 := runLoadCell(t, client, ts.URL, sc.body, vus, sc.requests)
			t.Logf("%-10s vu=%-2d rps=%7.1f p50=%6.2fms p99=%6.2fms mem=%5.1fMB",
				sc.name, vus, rps, p50, p99, processMemoryMB())
		}
		ts.Close()
	}
}
