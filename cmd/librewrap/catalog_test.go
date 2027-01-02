package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunCatalogEnrich(t *testing.T) {
	dir := t.TempDir()
	feedPath := filepath.Join(dir, "providers.json")
	outPath := filepath.Join(dir, "out.json")
	fromPath := filepath.Join(dir, "modelsdev.json")
	if err := os.WriteFile(feedPath, []byte(`{"schema":"librewrap.providers.v1","providers":[{"id":"p","base_url":"https://api.example.invalid/v1","models":["m"]}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fromPath, []byte(`{"p":{"id":"p","api":"https://api.example.invalid/v1","models":{"m":{"id":"m","name":"Model","limit":{"context":1000,"output":100}}}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	opts := cliOptions{command: "catalog", catalogFrom: fromPath, catalogFeed: feedPath, catalogOut: outPath}
	if err := runCatalog(&buf, opts); err != nil {
		t.Fatalf("runCatalog: %v", err)
	}
	if !strings.Contains(buf.String(), "enriched 1/1 models") {
		t.Fatalf("summary = %q", buf.String())
	}
	out, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), `"schema": "librewrap.providers.v2"`) || !strings.Contains(string(out), `"name": "Model"`) {
		t.Fatalf("enriched output = %s", out)
	}
	// stdout mode without --out
	buf.Reset()
	opts.catalogOut = ""
	if err := runCatalog(&buf, opts); err != nil || !strings.Contains(buf.String(), `"librewrap.providers.v2"`) {
		t.Fatalf("stdout mode err=%v out=%s", err, buf.String())
	}
	if err := runCatalog(&buf, cliOptions{}); err == nil {
		t.Fatal("missing --from must fail")
	}
}
