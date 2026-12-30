package probe

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/hzcht/librewrap/internal/config"
)

func testProvider(baseURL, key string, models map[string]*config.Model) *config.Provider {
	return &config.Provider{
		BaseURL: baseURL, APIKey: key, Currency: "RUB", TimeoutSec: 2, Models: models,
	}
}

func TestRunProbesZeroCostAndSkipsPaid(t *testing.T) {
	var paidCalls atomic.Int32
	var sawBody atomic.Value
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/chat/completions" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer key-a" {
			t.Errorf("Authorization = %q", got)
		}
		raw, _ := io.ReadAll(r.Body)
		var req map[string]any
		if err := json.Unmarshal(raw, &req); err != nil {
			t.Errorf("probe body is not JSON: %v", err)
		}
		sawBody.Store(req)
		model, _ := req["model"].(string)
		switch model {
		case "upstream-ok":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choices":[]}`))
		case "upstream-429":
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"message":"limit"}}`))
		default:
			paidCalls.Add(1)
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer upstream.Close()

	cfg := &config.Config{
		Providers: map[string]*config.Provider{
			"a": testProvider(upstream.URL, "key-a", map[string]*config.Model{
				"m-rate": {UpstreamName: "upstream-429"},
				"m-ok":   {UpstreamName: "upstream-ok"},
			}),
			"b": testProvider(upstream.URL, "key-b", map[string]*config.Model{
				"paid": {UpstreamName: "upstream-paid", CostPer1MInput: 1},
			}),
		},
	}
	results := Run(context.Background(), cfg, nil)
	if len(results) != 3 {
		t.Fatalf("results = %+v", results)
	}
	if results[0].Provider != "a" || results[0].Model != "m-ok" || results[0].Status != StatusOK || results[0].HTTPStatus != 200 {
		t.Fatalf("first result = %+v", results[0])
	}
	if results[1].Provider != "a" || results[1].Model != "m-rate" || results[1].Status != StatusError || results[1].HTTPStatus != 429 {
		t.Fatalf("second result = %+v", results[1])
	}
	if !strings.Contains(results[1].Error, "429") {
		t.Fatalf("rate error = %q", results[1].Error)
	}
	if results[2].Provider != "b" || results[2].Model != "paid" || results[2].Status != StatusSkipped {
		t.Fatalf("paid result = %+v", results[2])
	}
	if paidCalls.Load() != 0 {
		t.Fatalf("paid model was called %d times", paidCalls.Load())
	}
	req, _ := sawBody.Load().(map[string]any)
	if req["stream"] != false || req["max_tokens"] != float64(1) || req["messages"] == nil {
		t.Fatalf("probe request = %#v", req)
	}
	if got := req["model"]; got != "upstream-ok" && got != "upstream-429" {
		t.Fatalf("probe model = %v", got)
	}
}

func TestRunNilConfigAndNilEntries(t *testing.T) {
	if got := Run(context.Background(), nil, nil); len(got) != 0 {
		t.Fatalf("nil config results = %+v", got)
	}
	cfg := &config.Config{
		Providers: map[string]*config.Provider{
			"nil": nil,
			"p":   testProvider("http://127.0.0.1:1", "k", map[string]*config.Model{"nil": nil}),
		},
	}
	if got := Run(context.Background(), cfg, nil); len(got) != 0 {
		t.Fatalf("nil entries results = %+v", got)
	}
}

func TestProbeOneTransportFailure(t *testing.T) {
	closed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	url := closed.URL
	closed.Close()
	cfg := &config.Config{Providers: map[string]*config.Provider{
		"p": testProvider(url, "k", map[string]*config.Model{"m": {UpstreamName: "up"}}),
	}}
	results := Run(context.Background(), cfg, nil)
	if len(results) != 1 || results[0].Status != StatusError || results[0].HTTPStatus != 0 || results[0].Error == "" {
		t.Fatalf("transport failure result = %+v", results)
	}

	bad := &config.Config{Providers: map[string]*config.Provider{
		"p": {BaseURL: "http://bad host", APIKey: "k", TimeoutSec: 1, Models: map[string]*config.Model{"m": {UpstreamName: "up"}}},
	}}
	results = Run(context.Background(), bad, nil)
	if len(results) != 1 || results[0].Status != StatusError || !strings.Contains(results[0].Error, "probe request") {
		t.Fatalf("bad URL result = %+v", results)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("boom") }

type errorWriter struct{}

func (errorWriter) Write([]byte) (int, error) { return 0, errors.New("write failed") }

func TestRunUsesConfiguredProxy(t *testing.T) {
	var calls atomic.Int32
	fakeProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Host != "upstream.invalid" || r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[]}`))
	}))
	defer fakeProxy.Close()

	cfg := &config.Config{
		Proxy: config.ProxyConfig{URL: fakeProxy.URL},
		Providers: map[string]*config.Provider{
			"p": testProvider("http://upstream.invalid/v1", "k", map[string]*config.Model{
				"m": {UpstreamName: "up"},
			}),
		},
	}
	results := Run(context.Background(), cfg, nil)
	if len(results) != 1 || results[0].Status != StatusOK {
		t.Fatalf("probe via proxy results = %+v", results)
	}
	if calls.Load() != 1 {
		t.Fatalf("proxy calls = %d, want 1", calls.Load())
	}
}

func TestProbeOneBodyReadError(t *testing.T) {
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{},
			Body:       io.NopCloser(failingReader{}),
		}, nil
	})}
	cfg := &config.Config{Providers: map[string]*config.Provider{
		"p": testProvider("http://example.invalid", "k", map[string]*config.Model{"m": {UpstreamName: "up"}}),
	}}
	results := Run(context.Background(), cfg, client)
	if len(results) != 1 || results[0].Status != StatusError || !strings.Contains(results[0].Error, "read probe response") {
		t.Fatalf("body read error result = %+v", results)
	}
}

func TestProbeStatusWithoutText(t *testing.T) {
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: 599,
			Header:     http.Header{},
			Body:       io.NopCloser(strings.NewReader("")),
		}, nil
	})}
	cfg := &config.Config{Providers: map[string]*config.Provider{
		"p": testProvider("http://example.invalid", "k", map[string]*config.Model{"m": {UpstreamName: "up"}}),
	}}
	results := Run(context.Background(), cfg, client)
	if len(results) != 1 || results[0].Status != StatusError || results[0].Error != "HTTP 599" {
		t.Fatalf("status without text result = %+v", results)
	}
}

func TestWriteJSONAndTable(t *testing.T) {
	results := []Result{
		{Provider: "p", Model: "ok", UpstreamName: "up-ok", Status: StatusOK, HTTPStatus: 200, LatencyMS: 12},
		{Provider: "p", Model: "bad", UpstreamName: "up-bad", Status: StatusError, HTTPStatus: 429, LatencyMS: 3, Error: "HTTP 429 Too Many Requests"},
		{Provider: "p", Model: "paid", UpstreamName: "up-paid", Status: StatusSkipped, Error: "paid model skipped"},
	}
	var jsonBuf bytes.Buffer
	if err := WriteJSON(&jsonBuf, results); err != nil {
		t.Fatalf("WriteJSON: %v", err)
	}
	var decoded []Result
	if err := json.Unmarshal(jsonBuf.Bytes(), &decoded); err != nil || len(decoded) != 3 {
		t.Fatalf("JSON output = %s (err %v)", jsonBuf.String(), err)
	}
	var table bytes.Buffer
	if err := WriteTable(&table, results); err != nil {
		t.Fatalf("WriteTable: %v", err)
	}
	out := table.String()
	for _, want := range []string{"PROVIDER", "ok", "429", "skipped", "-", "paid model skipped", "summary: ok=1 error=1 skipped=1"} {
		if !strings.Contains(out, want) {
			t.Fatalf("table output missing %q:\n%s", want, out)
		}
	}
	if err := WriteJSON(errorWriter{}, results); err == nil {
		t.Fatal("WriteJSON must propagate writer error")
	}
	if err := WriteTable(errorWriter{}, results); err == nil {
		t.Fatal("WriteTable must propagate writer error")
	}
}
