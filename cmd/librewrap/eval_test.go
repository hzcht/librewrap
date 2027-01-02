package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/hzcht/librewrap/internal/config"
)

func TestRunEvalReplaysPromptsAcrossAliases(t *testing.T) {
	var mu sync.Mutex
	seenModels := map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		model, _ := req["model"].(string)
		mu.Lock()
		seenModels[model]++
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Librewrap-TTFT-Ms", "25")
		w.Header().Set("X-Librewrap-Cost", "0.01")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}],"usage":{"prompt_tokens":100,"completion_tokens":10,"prompt_tokens_details":{"cached_tokens":80}}}`))
	}))
	defer srv.Close()

	dir := t.TempDir()
	prompts := filepath.Join(dir, "prompts.jsonl")
	if err := os.WriteFile(prompts, []byte("hello agent\n"+`{"messages":[{"role":"user","content":"json prompt"}]}`+"\n// comment\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	outPath := filepath.Join(dir, "report.json")
	var stdout bytes.Buffer
	opts := cliOptions{
		command:     "eval",
		evalFile:    prompts,
		evalAliases: "a/one, b/two",
		evalBaseURL: srv.URL,
		evalOut:     outPath,
	}
	if err := runEval(&stdout, &config.Config{}, opts); err != nil {
		t.Fatalf("runEval: %v", err)
	}
	if !strings.Contains(stdout.String(), "2 prompts × 2 aliases") || !strings.Contains(stdout.String(), "a/one") || !strings.Contains(stdout.String(), "b/two") {
		t.Fatalf("stdout = %s", stdout.String())
	}
	if seenModels["a/one"] != 2 || seenModels["b/two"] != 2 {
		t.Fatalf("seen models = %+v", seenModels)
	}
	raw, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	var report evalReport
	if err := json.Unmarshal(raw, &report); err != nil {
		t.Fatalf("report JSON: %v", err)
	}
	if report.Prompts != 2 || len(report.Aliases) != 2 {
		t.Fatalf("report = %+v", report)
	}
	for _, a := range report.Aliases {
		if a.Requests != 2 || a.OK != 2 || a.PromptTokens != 200 || a.CompletionTokens != 20 ||
			a.CachedPromptTokens != 160 || a.FreshPromptTokens != 40 || a.TTFTP50MS != 25 {
			t.Fatalf("alias summary = %+v", a)
		}
		if fmt.Sprintf("%.2f", a.Cost) != "0.02" {
			t.Fatalf("alias cost = %v", a.Cost)
		}
	}
	if err := runEval(&stdout, &config.Config{}, cliOptions{}); err == nil {
		t.Fatal("missing --file must fail")
	}
}
